package stack

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/distro"
	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/tune"
	"meow/internal/core/ui"
)

func newTestDistro(t *testing.T, root string, runner sys.Runner) (sys.OSInfo, distro.Distro) {
	t.Helper()
	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Root: root, Runner: runner})
	if err != nil {
		t.Fatalf("distro.New: %v", err)
	}
	return info, d
}

func TestStackStatus(t *testing.T) {
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "etc", "nginx", "conf.d")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "site.example.conf"), []byte("# meow-lemp: type=php php=8.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := isolation.RegistryAt(tmp).Put(isolation.Entry{Domain: "site.example", User: "s_site_example", ID: "s1", UID: 1000, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}

	fake := sys.NewFake()
	fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)
	fake.On("systemctl is-active nginx", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active mariadb", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active php8.3-fpm", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 11.8.2-MariaDB, client 15.2\n")}, nil)

	info, d := newTestDistro(t, tmp, fake)

	var out bytes.Buffer
	stk := New(Options{
		Root:   tmp,
		Runner: fake,
		UI:     ui.New(ui.Options{Out: &out, Err: &out, Runner: fake}),
		LookPath: func(name string) (string, error) {
			if name == "certbot" {
				return "/usr/bin/certbot", nil
			}
			return "", errors.New("not found")
		},
	})
	stk.Info = info
	stk.Distro = d
	stk.Env = &state.Env{
		DB:  state.DB{Engine: "mariadb", Service: "mariadb"},
		PHP: []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm"}},
	}

	if err := stk.Status(context.Background()); err != nil {
		t.Fatalf("Status: %v", err)
	}
	got := out.String()
	for _, want := range []string{
		"OS: debian 12 (debian, x86_64)",
		"nginx: 1.26.2 [active]",
		"mariadb: 11.8.2 [active]",
		"PHP 8.3 [active]",
		"site.example",
		"certbot: yes",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Status output missing %q:\n%s", want, got)
		}
	}
}

func TestStackTunePlan(t *testing.T) {
	tmp := t.TempDir()
	procDir := filepath.Join(tmp, "proc")
	if err := os.MkdirAll(procDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "meminfo"), []byte("MemTotal:        4194304 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Run("defaults with DB and PHP", func(t *testing.T) {
		stk := New(Options{Root: tmp})
		stk.Env = &state.Env{
			DB:  state.DB{Engine: "mariadb"},
			PHP: []state.PHP{{Ver: "8.3"}},
		}
		in, plan := stk.TunePlan(TuneOptions{
			NumCPU: func() int { return 4 },
		})
		if in.RAMMB != 4096 || in.CPUs != 4 {
			t.Fatalf("got RAM=%d CPUs=%d, want 4096/4", in.RAMMB, in.CPUs)
		}
		if in.Role != "shared" {
			t.Errorf("Role = %q, want %q", in.Role, "shared")
		}
		if in.AvgMB != 64 {
			t.Errorf("AvgMB = %d, want 64", in.AvgMB)
		}
		if !in.HaveDB || !in.HavePHP || in.Engine != "mariadb" {
			t.Errorf("unexpected env flags: %+v", in)
		}
		if want := tune.Calc(in); plan != want {
			t.Errorf("plan = %+v, want %+v", plan, want)
		}
	})

	t.Run("defaults without DB and explicit overrides", func(t *testing.T) {
		stk := New(Options{Root: tmp})
		stk.Env = &state.Env{
			PHP: []state.PHP{{Ver: "8.3"}},
		}
		in, plan := stk.TunePlan(TuneOptions{
			RAMMB: 2048,
			CPUs:  2,
			AvgMB: 128,
		})
		if in.Role != "web" {
			t.Errorf("Role = %q, want %q", in.Role, "web")
		}
		if in.HaveDB || !in.HavePHP || in.Engine != "" {
			t.Errorf("unexpected env flags: %+v", in)
		}
		if in.RAMMB != 2048 || in.CPUs != 2 || in.AvgMB != 128 {
			t.Errorf("unexpected overrides: %+v", in)
		}
		if want := tune.Calc(in); plan != want {
			t.Errorf("plan = %+v, want %+v", plan, want)
		}
	})
}

func TestStackPHPShow(t *testing.T) {
	tmp := t.TempDir()
	fake := sys.NewFake()
	_, d := newTestDistro(t, tmp, fake)

	stk := New(Options{Root: tmp, Runner: fake})
	stk.Distro = d

	if _, err := stk.PHPShow(""); err == nil || err.Error() != "no PHP version installed" {
		t.Fatalf("PHPShow(\"\") with no PHP = %v, want %q", err, "no PHP version installed")
	}

	iniDir := filepath.Join(tmp, d.PHPIniDir("8.3"))
	if err := os.MkdirAll(iniDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(iniDir, "99-meow-user.ini"), []byte("memory_limit = 512M\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	stk.Env = &state.Env{PHP: []state.PHP{{Ver: "8.3"}}}
	rows, err := stk.PHPShow("")
	if err != nil {
		t.Fatalf("PHPShow(\"\"): %v", err)
	}
	if len(rows) != len(php.CfgKeys) {
		t.Fatalf("len(rows) = %d, want %d", len(rows), len(php.CfgKeys))
	}
	found := false
	for _, r := range rows {
		if r.Key == "memory_limit" {
			found = true
			if r.Value != "512M" {
				t.Errorf("memory_limit = %q, want %q", r.Value, "512M")
			}
		}
	}
	if !found {
		t.Error("memory_limit missing from PHPShow output")
	}
}

// Site and isolation share one host setup, labelled by the distro.
func TestStackIsolationWiring(t *testing.T) {
	tmp := t.TempDir()
	fake := sys.NewFake()
	info, d := newTestDistro(t, tmp, fake)
	stk := New(Options{Root: tmp, Runner: fake, UI: ui.New(ui.Options{Out: &bytes.Buffer{}, Runner: fake})})
	stk.Info, stk.Distro = info, d
	stk.Env = &state.Env{PHP: []state.PHP{{Ver: "8.3"}}}

	host := stk.Isolation()
	if host.Labels != d {
		t.Errorf("Labels = %v, want the distro", host.Labels)
	}
	if host.Root != tmp || len(host.PHP) != 1 {
		t.Errorf("host = %+v", host)
	}
	if m := stk.Site(); m.Isolation == nil || m.Isolation.Labels != d {
		t.Errorf("site manager isolation = %+v", m.Isolation)
	}
}

func TestStackTxnTakesTheConfigLock(t *testing.T) {
	root := t.TempDir()
	stk := New(Options{Root: root})
	if !stk.Txn().Locking() || !stk.PHPCfg().Txn.Locking() {
		t.Fatal("stack transactions do not take the config lock")
	}
	_, release, err := hostlock.Acquire(hostlock.WithOp(context.Background(), "meow update"), hostlock.Config(root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := stk.Txn().Begin(ctx); !errors.Is(err, hostlock.ErrBusy) || !strings.Contains(err.Error(), `"meow update"`) {
		t.Fatalf("Begin while the config lock is held = %v, want busy naming the holder", err)
	}
}

func TestStackDryRunTxnTakesNoConfigLock(t *testing.T) {
	root := t.TempDir()
	stk := New(Options{Root: root, DryRun: true})
	_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	tx := stk.Txn()
	if err := tx.Begin(context.Background()); err != nil {
		t.Fatalf("dry-run Begin while the config lock is held = %v, want no lock taken", err)
	}
	_ = tx.Rollback()
}
