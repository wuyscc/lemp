package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func seedSupportedPHPVersions(t *testing.T, root string) {
	t.Helper()
	cache := filepath.Join(root, "var/cache/meow-lemp/php.ubuntu24.rows")
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	rows := "8.4|false|2028-12-31|2024-11-21|y\n8.3|false|2027-12-31|2023-11-23|y\n"
	if err := os.WriteFile(cache, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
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
		seedSupportedPHPVersions(t, tmp)

		fake := sys.NewFake()
		fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)

		var out bytes.Buffer
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		seedEmptyAdvisories(t, tmp)
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			UI:       ui.New(ui.Options{Out: &out, Err: &out, DryRun: true, Runner: fake}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
			DryRun:   true,
			NumCPU:   func() int { return 2 },
		})

		for _, service := range freshWebServices {
			fake.On("systemctl is-active --quiet "+service, sys.Result{}, errors.New("inactive"))
			fake.On("systemctl is-enabled --quiet "+service, sys.Result{}, errors.New("disabled"))
		}

		var progress []InstallProgress
		res, err := stk.InstallFreshWithProgress(context.Background(), InstallPlan{
			UpgradePackages: true,
			DBEngine:        "none",
			PHPVersions:     []string{"8.3"},
			TuneRole:        "web",
		}, func(event InstallProgress) { progress = append(progress, event) })
		if err != nil {
			t.Fatalf("Install dry-run: %v", err)
		}
		want := []string{"check", "system", "nginx", "database", "php", "checkpoint", "tune", "isolation", "fail2ban", "finalize"}
		var ids []string
		var upgrade, version, skippedDB, nextPHP bool
		for _, event := range progress {
			if event.State == InstallRunning && event.Detail == "" {
				ids = append(ids, event.ID)
			}
			upgrade = upgrade || event.ID == "system" && event.Detail == "Upgrading installed OS packages"
			version = version || event.ID == "php" && event.Detail == "PHP 8.3 (1 of 1)"
			skippedDB = skippedDB || event.ID == "database" && event.State == InstallSkipped
			nextPHP = nextPHP || event.ID == "nginx" && event.State == InstallRunning && event.Next == "Install PHP"
		}
		if !slices.Equal(ids, want) || !upgrade || !version || !skippedDB || !nextPHP {
			t.Fatalf("incorrect install progress: %+v", progress)
		}
		if !strings.Contains(out.String(), "apt-get -o DPkg::Lock::Timeout=300 upgrade -y --no-remove") {
			t.Fatalf("dry-run omitted upgrade from preview: %s", &out)
		}
		for _, cmd := range fake.Lines() {
			if strings.Contains(cmd, "apt-get -o DPkg::Lock::Timeout=300 upgrade") {
				t.Fatalf("dry-run executed %q", cmd)
			}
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
		if _, err := stk.ResumeInstall(context.Background()); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("dry-run should not create a checkpoint: %v", err)
		}
	})

	t.Run("failed upgrade stops before base packages", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)
		seedSupportedPHPVersions(t, tmp)
		fake := sys.NewFake()
		fake.On("env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 upgrade -y --no-remove -o Dpkg::Options::=--force-confold", sys.Result{}, errors.New("upgrade failed"))
		stk := New(Options{
			Root: tmp, Runner: fake, State: state.Store{Root: tmp},
			UI: ui.New(ui.Options{Runner: fake, Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}),
		})
		_, err := stk.Install(context.Background(), InstallPlan{UpgradePackages: true, PHPVersions: []string{"8.3"}})
		if err == nil || !strings.Contains(err.Error(), "upgrading installed OS packages") {
			t.Fatalf("expected upgrade failure, got %v", err)
		}
		want := []string{
			"uname -m",
			"systemctl --version",
			"apt-get -o DPkg::Lock::Timeout=300 -o APT::Update::Error-Mode=any update -qq",
			"env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 upgrade -y --no-remove -o Dpkg::Options::=--force-confold",
		}
		if got := fake.Lines(); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("commands = %q, want %q", got, want)
		}
	})

	t.Run("real install with mariadb writes env.json and state", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)
		seedSupportedPHPVersions(t, tmp)

		// Pre-create nginx.conf and php pool so nginx/php/tune steps find them in temp root
		for rel, body := range map[string]string{
			"etc/nginx/nginx.conf":                   "user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
			"etc/php/8.3/fpm/pool.d/www.conf":        "[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n",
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
		fake.On(netQuery, sys.Result{Stdout: []byte("127.0.0.1\t3306\t0\n")}, nil)
		fake.On("apt-cache policy php8.3-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)
		fake.On("systemctl is-active firewalld.service", sys.Result{}, errors.New("inactive"))
		fake.On("systemctl is-active nftables.service", sys.Result{}, errors.New("inactive"))
		fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)

		var out bytes.Buffer
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		seedEmptyAdvisories(t, tmp)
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
			DBEngine:    "mariadb",
			DBVersion:   "11.8",
			PHPVersions: []string{"8.3"},
			TuneRole:    "shared",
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
		if !strings.Contains(strings.Join(fake.Lines(), "\n"), "apt-get -o DPkg::Lock::Timeout=300 install -y -qq jq") {
			t.Errorf("expected jq to be installed when missing from PATH; lines:\n%s", strings.Join(fake.Lines(), "\n"))
		}
		if _, err := os.Stat(filepath.Join(tmp, "etc/meow-lemp/security/nftables.nft")); err != nil {
			t.Errorf("expected native nftables.nft to be written during fresh install: %v", err)
		}
		if body, err := os.ReadFile(filepath.Join(tmp, "etc/fail2ban/jail.d/99-meow-nftables.local")); err != nil || !strings.Contains(string(body), "nftables-multiport") {
			t.Errorf("expected nftables-multiport banaction in 99-meow-nftables.local, got %q (%v)", string(body), err)
		}
	})

	t.Run("reports the phase when final state cannot be written", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)
		conf := filepath.Join(tmp, "etc/nginx/nginx.conf")
		if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(conf, []byte("user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		if err := os.MkdirAll(st.File(), 0o755); err != nil {
			t.Fatal(err)
		}
		fake := sys.NewFake()
		fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			UI:       ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: fake}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
			NumCPU:   func() int { return 2 },
		})
		_, err := stk.Install(context.Background(), InstallPlan{DBEngine: "none", TuneRole: "web"})
		if _, loadErr := st.LoadEnv(); loadErr != nil {
			t.Fatalf("environment must have been persisted: %v (install error: %v)", loadErr, err)
		}
		var pathErr *os.LinkError
		if err == nil || !strings.Contains(err.Error(), "marking the stack installed") || !errors.As(err, &pathErr) {
			t.Fatalf("expected installation phase and wrapped rename error, got %v", err)
		}
		if err := os.Remove(st.File()); err != nil {
			t.Fatal(err)
		}
		retryRunner := sys.NewFake()
		retryRunner.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)
		retry := New(Options{
			Root: tmp, State: st, Runner: retryRunner,
			UI:       ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: retryRunner}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
		})
		var interrupted *InstallInterruptedError
		if err := retry.CheckInstallFresh(context.Background()); !errors.As(err, &interrupted) {
			t.Fatalf("Checkpoint should make the fresh check resumable: %v", err)
		}
		readOnlyCalls := len(retryRunner.Lines())
		saved, err := os.ReadFile(st.EnvFile())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(st.EnvFile(), append(append([]byte{}, saved...), '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := retry.ResumeInstall(context.Background()); err == nil {
			t.Fatal("resume accepted an environment changed after the checkpoint")
		}
		if lines := retryRunner.Lines()[readOnlyCalls:]; len(lines) != 0 {
			t.Fatalf("resume ran commands with a changed environment: %v", lines)
		}
		if err := os.WriteFile(st.EnvFile(), saved, 0o644); err != nil {
			t.Fatal(err)
		}

		previewRunner := sys.NewFake()
		preview := New(Options{
			Root: tmp, State: st, Runner: previewRunner, DryRun: true,
			UI:       ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: previewRunner, DryRun: true}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
		})
		if _, err := preview.ResumeInstall(context.Background()); err != nil {
			t.Fatalf("ResumeInstall dry-run: %v", err)
		}
		if st.Get("installed") != "" {
			t.Fatal("preview marked the stack installed")
		}

		lockedCtx, unlock, err := st.LockInstall(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_, err = retry.ResumeInstall(context.Background())
		if err == nil || !strings.Contains(err.Error(), "another stack installation is in progress") {
			unlock()
			t.Fatalf("ResumeInstall while locked = %v", err)
		}

		// A resume whose ctx already holds the install lock re-enters it.
		_, err = retry.ResumeInstall(lockedCtx)
		unlock()
		if err != nil {
			t.Fatalf("ResumeInstall holding the lock: %v", err)
		}
		for _, line := range retryRunner.Lines() {
			if strings.HasPrefix(line, "apt-get") && !strings.HasSuffix(line, "update") || strings.Contains(line, "enable --now nginx") {
				t.Errorf("resume ran a pre-environment command: %s", line)
			}
		}
		if st.Get("installed") == "" {
			t.Fatal("resume did not mark the stack installed")
		}
		if _, err := retry.ResumeInstall(context.Background()); err == nil {
			t.Fatal("resume accepted an already installed stack")
		}

	})

	t.Run("mainline nginx and multiple PHP versions", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)
		seedSupportedPHPVersions(t, tmp)

		for rel, body := range map[string]string{
			"etc/nginx/nginx.conf":            "user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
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
		fake.On("systemctl is-active firewalld.service", sys.Result{}, errors.New("inactive"))
		fake.On("systemctl is-active nftables.service", sys.Result{}, errors.New("inactive"))
		fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)
		fake.On("apt-cache policy php8.4-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)

		var out bytes.Buffer
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		seedEmptyAdvisories(t, tmp)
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
			PHPVersions: []string{"", "8.4", "8.3", "8.4"},
			TuneRole:    "web",
		})
		if err != nil {
			t.Fatalf("Install multi-PHP: %v", err)
		}
		if res.PHPVersion != stk.DefaultPHP() || res.PHPVersion != "8.4" || len(res.PHPVersions) != 2 || res.PHPVersions[0] != "8.4" || res.PHPVersions[1] != "8.3" {
			t.Errorf("unexpected InstallResult: %+v", res)
		}
		if stk.Env == nil || len(stk.Env.PHP) != 2 || stk.Env.PHP[0].Ver != "8.4" || stk.Env.PHP[1].Ver != "8.3" {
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

func TestStackInstallRejectsInvalidPlanBeforeHostChanges(t *testing.T) {
	for _, tc := range []struct {
		name     string
		stackDry bool
		versions []string
		want     string
	}{
		{name: "dry stack with live UI", stackDry: true, versions: []string{"8.3"}, want: "dry-run UI"},
		{name: "invalid PHP version", versions: []string{"8.3", "invalid"}, want: "invalid PHP version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			osRelease := filepath.Join(root, "etc/os-release")
			if err := os.MkdirAll(filepath.Dir(osRelease), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(osRelease, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fake := sys.NewFake()
			st := state.Store{Root: root}
			stk := New(Options{
				Root: root, State: st, Runner: fake, DryRun: tc.stackDry,
				UI: ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: fake}),
			})
			_, err := stk.Install(context.Background(), InstallPlan{PHPVersions: tc.versions})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("expected %q error, got %v", tc.want, err)
			}
			if lines := fake.Lines(); len(lines) != 0 {
				t.Errorf("runner invoked before plan validation: %v", lines)
			}
			if _, err := os.Stat(st.EnvFile()); !os.IsNotExist(err) {
				t.Errorf("unexpected env file: %v", err)
			}
		})
	}
}

func TestInstallRejectsUnapprovedLegacyBeforeProvisioning(t *testing.T) {
	root := t.TempDir()
	fake := sys.NewFake()
	info, d := newTestDistro(t, root, fake)
	stk := New(Options{Root: root, Runner: fake})
	stk.Info, stk.Distro = info, d
	plan := InstallPlan{
		PHPVersions:         []string{"5.6"},
		AllowEOLPHPVersions: []string{"7.4"},
		UpgradePackages:     true,
	}
	_, err := stk.Install(context.Background(), plan)
	if err == nil || !strings.Contains(err.Error(), "opt-in") {
		t.Fatalf("expected legacy opt-in error, got %v", err)
	}
	for _, command := range fake.Lines() {
		if strings.Contains(command, "apt-get") {
			t.Fatalf("legacy admission happened after package command %q", command)
		}
	}
}

func TestResumeInstallRejectsEnvironmentWithoutCheckpoint(t *testing.T) {
	root := t.TempDir()
	st := state.Store{Root: root}
	if err := st.WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "nginx",
	}); err != nil {
		t.Fatal(err)
	}
	fake := sys.NewFake()
	stk := New(Options{Root: root, Runner: fake, State: st})
	if _, err := stk.ResumeInstall(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ResumeInstall = %v, want missing checkpoint", err)
	}
	if lines := fake.Lines(); len(lines) != 0 {
		t.Fatalf("resume ran host commands without a checkpoint: %v", lines)
	}
	if _, err := os.Stat(filepath.Dir(st.File())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resume created the state directory: %v", err)
	}
}

func TestInstallRecoveryRequiresPublishedEnvironment(t *testing.T) {
	root := t.TempDir()
	store := state.Store{Root: root}
	osRelease := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(osRelease), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(osRelease, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// An existing directory prevents the atomic env rename after the
	// checkpoint has already been written.
	if err := os.MkdirAll(store.EnvFile(), 0o755); err != nil {
		t.Fatal(err)
	}
	env := state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: filepath.Join(root, "etc/nginx"), WebUser: "nginx",
	}
	if err := store.WriteInstallEnv(env, []byte(`{"DBEngine":"none","TuneRole":"web"}`)); err == nil {
		t.Fatal("expected the environment rename to fail")
	}
	runner := sys.NewFake()
	runner.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)
	stk := New(Options{Root: root, State: store, Runner: runner})
	var interrupted *InstallInterruptedError
	if err := stk.CheckInstallFresh(context.Background()); err == nil || errors.As(err, &interrupted) {
		t.Fatalf("checkpoint without a published environment must block fresh setup without recovery: %v", err)
	}
	if _, err := stk.ResumeInstall(context.Background()); err == nil {
		t.Fatal("resumed before the environment was published")
	}

	if err := os.Remove(store.EnvFile()); err != nil {
		t.Fatal(err)
	}
	if err := store.WriteEnv(env); err != nil {
		t.Fatal(err)
	}
	if err := stk.CheckInstallFresh(context.Background()); !errors.As(err, &interrupted) {
		t.Fatalf("fresh setup should report the verified recovery path: %v", err)
	}
	if err := store.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	if err := stk.CheckInstallFresh(context.Background()); err == nil || errors.As(err, &interrupted) {
		t.Fatalf("installed marker takes precedence over the retained checkpoint: %v", err)
	}
}

func TestInstallReportsVerifiedRecoveryAfterFinalizationFailure(t *testing.T) {
	root := t.TempDir()
	retentionPath := filepath.Join(root, "etc/tmpfiles.d/meow-lemp-logs.conf")
	if err := os.MkdirAll(retentionPath, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(root, "etc/nginx/nginx.conf")
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte("user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := sys.NewFake()
	runner.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)
	stk := New(Options{
		Root: root, Runner: runner,
		UI:       ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: runner}),
		LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
	})
	_, err := stk.Install(context.Background(), InstallPlan{DBEngine: "none", TuneRole: "web"})
	var interrupted *InstallInterruptedError
	if !errors.As(err, &interrupted) || !strings.Contains(err.Error(), "installing log retention") {
		t.Fatalf("expected the finalization failure with a verified recovery checkpoint, got %v", err)
	}
	if _, err := stk.ResumeInstall(context.Background()); !errors.As(err, &interrupted) || !strings.Contains(err.Error(), "installing log retention") {
		t.Fatalf("resume should report the verified checkpoint again after finalization fails: %v", err)
	}
	if err := os.Remove(retentionPath); err != nil {
		t.Fatal(err)
	}
	if _, err := stk.ResumeInstall(context.Background()); err != nil {
		t.Fatalf("resume after clearing the finalization error: %v", err)
	}
}

func TestInstallEnablesIsolationAndChecksHardlinks(t *testing.T) {
	seedOS := func(t *testing.T, root string) {
		t.Helper()
		os.MkdirAll(filepath.Join(root, "etc"), 0o755)
		os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644)
	}
	t.Run("full install enables isolation", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)
		seedSupportedPHPVersions(t, tmp)
		for rel, body := range map[string]string{
			"etc/nginx/nginx.conf":            "user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
			"etc/php/8.3/fpm/pool.d/www.conf": "[www]\nuser = www-data\ngroup = www-data\npm = dynamic\npm.max_children = 5\n",
		} {
			p := filepath.Join(tmp, rel)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(body), 0o644)
		}
		fake := sys.NewFake()
		fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)
		fake.On("apt-cache policy php8.3-fpm", sys.Result{Stdout: []byte("pkg:\n  Candidate: 1.0\n")}, nil)
		fake.On("systemctl is-active firewalld.service", sys.Result{}, errors.New("inactive"))
		fake.On("systemctl is-active nftables.service", sys.Result{}, errors.New("inactive"))
		fake.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)

		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			UI:       ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: fake}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
			NumCPU:   func() int { return 2 },
		})
		if _, err := stk.Install(context.Background(), InstallPlan{DBEngine: "none", PHPVersions: []string{"8.3"}, TuneRole: "web"}); err != nil {
			t.Fatalf("Install: %v", err)
		}
		if !stk.Isolation().Enabled() {
			t.Fatal("expected isolation to be enabled after Install")
		}
		if _, err := os.Stat(filepath.Join(tmp, "etc/php/8.3/fpm/conf.d/99-meow-isolation.ini")); err != nil {
			t.Fatalf("missing opcache drop-in: %v", err)
		}

		// Resuming after isolation is already enabled is idempotent.
		os.Remove(st.File())
		planData, _ := json.Marshal(InstallPlan{DBEngine: "none", PHPVersions: []string{"8.3"}, TuneRole: "web"})
		if err := st.WriteInstallEnv(state.EnvInput{
			Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
			NginxDir: filepath.Join(tmp, "etc/nginx"), WebUser: "nginx",
			PHP: []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/usr/sbin/php-fpm8.3", PoolDir: filepath.Join(tmp, "etc/php/8.3/fpm/pool.d"), IniDir: filepath.Join(tmp, "etc/php/8.3/fpm/conf.d"), SockDir: "/run/php"}},
		}, planData); err != nil {
			t.Fatal(err)
		}
		if _, err := stk.ResumeInstall(context.Background()); err != nil {
			t.Fatalf("ResumeInstall: %v", err)
		}
	})

	t.Run("protected_hardlinks=0 stops install", func(t *testing.T) {
		tmp := t.TempDir()
		seedOS(t, tmp)
		for rel, body := range map[string]string{
			"etc/nginx/nginx.conf":            "user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
			"proc/sys/fs/protected_hardlinks": "0\n",
		} {
			p := filepath.Join(tmp, rel)
			os.MkdirAll(filepath.Dir(p), 0o755)
			os.WriteFile(p, []byte(body), 0o644)
		}
		fake := sys.NewFake()
		st := state.Store{Root: tmp, Version: "0.0.0-test"}
		stk := New(Options{
			Root:     tmp,
			Runner:   fake,
			State:    st,
			UI:       ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: fake}),
			LookPath: func(string) (string, error) { return "/usr/bin/jq", nil },
			NumCPU:   func() int { return 2 },
		})
		_, err := stk.Install(context.Background(), InstallPlan{DBEngine: "none", TuneRole: "web"})
		if err == nil || !strings.Contains(err.Error(), "fs.protected_hardlinks") {
			t.Fatalf("expected hardlink error, got %v", err)
		}
	})
}
