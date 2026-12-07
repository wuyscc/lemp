package stack

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/secrets"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestPreflightDB(t *testing.T) {
	tmp := t.TempDir()

	t.Run("none skips check", func(t *testing.T) {
		stk := New(Options{Root: tmp, Runner: sys.NewFake()})
		if err := stk.PreflightDB(context.Background(), "none"); err != nil {
			t.Fatalf("PreflightDB(none): %v", err)
		}
	})

	t.Run("rejects conflicting active DB", func(t *testing.T) {
		fake := sys.NewFake()
		fake.On("systemctl is-active --quiet mariadb", sys.Result{}, errors.New("inactive"))
		fake.On("systemctl is-active --quiet mysql", sys.Result{}, nil)
		fake.On("systemctl show -p Id --value mysql", sys.Result{Stdout: []byte("mysql.service\n")}, nil)

		info, d := newTestDistro(t, tmp, fake)
		stk := New(Options{Root: tmp, Runner: fake})
		stk.Info = info
		stk.Distro = d

		err := stk.PreflightDB(context.Background(), "mariadb")
		if err == nil || !strings.Contains(err.Error(), "a different database server is already running (mysql)") {
			t.Fatalf("PreflightDB(mariadb) = %v, want conflicting mysql error", err)
		}
	})

	t.Run("allows same active DB", func(t *testing.T) {
		fake := sys.NewFake()
		fake.On("systemctl is-active --quiet mariadb", sys.Result{}, nil)
		fake.On("systemctl show -p Id --value mariadb", sys.Result{Stdout: []byte("mariadb.service\n")}, nil)
		fake.On("systemctl is-active --quiet mysql", sys.Result{}, errors.New("inactive"))
		fake.On("systemctl is-active --quiet mysqld", sys.Result{}, errors.New("inactive"))

		info, d := newTestDistro(t, tmp, fake)
		stk := New(Options{Root: tmp, Runner: fake})
		stk.Info = info
		stk.Distro = d

		if err := stk.PreflightDB(context.Background(), "mariadb"); err != nil {
			t.Fatalf("PreflightDB(mariadb): %v", err)
		}
	})
}

func TestStackInstallDryAndReal(t *testing.T) {
	seedOS := func(t *testing.T, root string) {
		t.Helper()
		for rel, body := range map[string]string{
			"etc/os-release": "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
			"proc/meminfo":   "MemTotal:        2097152 kB\n",
		} {
			p := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	t.Run("dry-run populates in-memory Env without writing state", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)

		fake := sys.NewFake()
		fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)

		var out bytes.Buffer
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			UI:       ui.New(ui.Options{Out: &out, Err: &out, DryRun: true, Runner: fake}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
			DryRun:   true,
			NumCPU:   func() int { return 2 },
		})

		res, err := stk.Install(context.Background(), InstallPlan{
			DBEngine:   "none",
			PHPVersion: "8.3",
			TuneRole:   "web",
			Dry:        true,
		})
		if err != nil {
			t.Fatalf("Install dry-run: %v", err)
		}
		if res.NginxVersion != "1.26.2" || res.PHPVersion != "8.3" || res.DBEngine != "" {
			t.Errorf("unexpected InstallResult: %+v", res)
		}
		if stk.Env == nil || len(stk.Env.PHP) != 1 {
			t.Fatalf("expected in-memory stk.Env.PHP, got %+v", stk.Env)
		}
		if !strings.HasSuffix(stk.Env.PHP[0].PoolDir, "pool.d") || !strings.HasSuffix(stk.Env.PHP[0].SockDir, "/run/php") {
			t.Errorf("PoolDir/SockDir should be dirs: %+v", stk.Env.PHP[0])
		}
		if _, err := os.Stat(st.EnvFile()); !os.IsNotExist(err) {
			t.Errorf("dry-run should not write %s", st.EnvFile())
		}
		if _, err := os.Stat(st.File()); !os.IsNotExist(err) {
			t.Errorf("dry-run should not write %s", st.File())
		}
	})

	t.Run("real install with mariadb writes env.json and state", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)

		// Pre-create nginx.conf and php pool so nginx/php/tune steps find them in temp root
		for rel, body := range map[string]string{
			"etc/nginx/nginx.conf":              "worker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
			"etc/php/8.3/fpm/pool.d/www.conf":   "[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n",
			"etc/mysql/mariadb.conf.d/50-server.cnf": "[mysqld]\n",
		} {
			p := filepath.Join(tmp, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		fake := sys.NewFake()
		fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)
		fake.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 11.8.2-MariaDB, client 15.2\n")}, nil)
		fake.On("mariadb -N -e SELECT @@innodb_buffer_pool_size/1048576", sys.Result{Stdout: []byte("704.0000\n")}, nil)
		fake.On("apt-cache policy php8.3-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)

		var out bytes.Buffer
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		creds := &secrets.Store{Path: filepath.Join(tmp, "etc/meow-lemp/creds")}
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			Creds:    creds,
			UI:       ui.New(ui.Options{Out: &out, Err: &out, Runner: fake}),
			LookPath: func(string) (string, error) { return "", errors.New("not found") },
			NumCPU:   func() int { return 2 },
		})

		res, err := stk.Install(context.Background(), InstallPlan{
			DBEngine:   "mariadb",
			DBVersion:  "11.8",
			PHPVersion: "8.3",
			TuneRole:   "shared",
			Dry:        false,
		})
		if err != nil {
			t.Fatalf("Install real: %v", err)
		}
		if res.DBEngine != "mariadb" || res.DBService != "mariadb" || res.PHPVersion != "8.3" {
			t.Errorf("unexpected InstallResult: %+v", res)
		}
		if stk.DB == nil || stk.DB.Engine != "mariadb" {
			t.Errorf("expected stk.DB to be initialized, got %+v", stk.DB)
		}
		if stk.Env == nil || stk.Env.DB.Engine != "mariadb" || len(stk.Env.PHP) != 1 {
			t.Errorf("unexpected stk.Env: %+v", stk.Env)
		}
		if _, err := os.Stat(st.EnvFile()); err != nil {
			t.Errorf("expected env.json at %s: %v", st.EnvFile(), err)
		}
		if _, err := os.Stat(st.File()); err != nil {
			t.Errorf("expected state file at %s: %v", st.File(), err)
		}
		if !strings.Contains(strings.Join(fake.Lines(), "\n"), "apt-get install -y -qq jq") {
			t.Errorf("expected jq to be installed when missing from PATH; lines:\n%s", strings.Join(fake.Lines(), "\n"))
		}
	})

	t.Run("mainline nginx and multiple PHP versions", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)

		for rel, body := range map[string]string{
			"etc/nginx/nginx.conf":            "worker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
			"etc/php/8.3/fpm/pool.d/www.conf": "[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n",
			"etc/php/8.4/fpm/pool.d/www.conf": "[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n",
		} {
			p := filepath.Join(tmp, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		fake := sys.NewFake()
		fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.27.4\n")}, nil)
		fake.On("apt-cache policy php8.3-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)
		fake.On("apt-cache policy php8.4-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)

		var out bytes.Buffer
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			UI:       ui.New(ui.Options{Out: &out, Err: &out, Runner: fake}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
			NumCPU:   func() int { return 2 },
		})

		res, err := stk.Install(context.Background(), InstallPlan{
			NginxTrack:  "mainline",
			DBEngine:    "none",
			PHPVersion:  "8.3",
			PHPVersions: []string{"8.3", "8.4"},
			TuneRole:    "web",
		})
		if err != nil {
			t.Fatalf("Install multi-PHP: %v", err)
		}
		if res.PHPVersion != "8.3" || len(res.PHPVersions) != 2 || res.PHPVersions[0] != "8.3" || res.PHPVersions[1] != "8.4" {
			t.Errorf("unexpected InstallResult: %+v", res)
		}
		if stk.Env == nil || len(stk.Env.PHP) != 2 || stk.Env.PHP[0].Ver != "8.3" || stk.Env.PHP[1].Ver != "8.4" {
			t.Fatalf("expected 2 PHP entries in Env, got %+v", stk.Env)
		}
		nginxList, err := os.ReadFile(filepath.Join(tmp, "etc/apt/sources.list.d/nginx.list"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(nginxList), "https://nginx.org/packages/mainline/ubuntu") {
			t.Errorf("expected mainline nginx.list, got %q", string(nginxList))
		}
		lines := strings.Join(fake.Lines(), "\n")
		if !strings.Contains(lines, "systemctl restart php8.3-fpm") || !strings.Contains(lines, "systemctl restart php8.4-fpm") {
			t.Errorf("expected both PHP-FPM services to be restarted during tuning; lines:\n%s", lines)
		}
	})
}
