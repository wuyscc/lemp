package cli

import (
	"context"
	"encoding/json"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"meow/internal/core/advisories"
	"meow/internal/core/hostlock"
	"meow/internal/core/packages"
	"meow/internal/core/stack"
	"meow/internal/core/state"
	"meow/internal/core/sys"
)

const cliUpgradable = `Listing...
nginx/stable 1.28.1 amd64 [upgradable from: 1.28.0]
bash/stable 5.2 amd64 [upgradable from: 5.1]
`

func packagesHost(t *testing.T, env map[string]string) (Host, *sys.Fake) {
	t.Helper()
	h, runner, _ := packagesHostRoot(t, env)
	return h, runner
}

func seedEmptyAdvisories(t *testing.T, root string) {
	t.Helper()
	p := filepath.Join(root, "var/cache/meow-lemp/advisories.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"schema_version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func packagesHostRoot(t *testing.T, env map[string]string) (Host, *sys.Fake, string) {
	t.Helper()
	root := t.TempDir()
	setupInstalledRoot(t, root)
	seedEmptyAdvisories(t, root)
	runner := sys.NewFake()
	runner.On("apt list --upgradable", sys.Result{Stdout: []byte(cliUpgradable)}, nil)
	return testHost(root, env, false, runner), runner, root
}

func TestPackagesListSystemShowsEveryUpgradablePackage(t *testing.T) {
	h, _ := packagesHost(t, nil)
	code, out, errs := runWith(h, "packages", "list", "--system")
	if code != 0 || !strings.Contains(out, "bash") || !strings.Contains(out, "nginx") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	code, out, errs = runWith(h, "packages", "list")
	if code != 0 || strings.Contains(out, "bash") || !strings.Contains(out, "nginx") {
		t.Fatalf("LEMP list: code=%d out=%q err=%q", code, out, errs)
	}
}

func TestPackagesUpgradeDryRunRunsNothing(t *testing.T) {
	h, runner := packagesHost(t, nil)
	code, _, errs := runWith(h, "packages", "upgrade", "--dry-run", "--yes")
	if code != 0 {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	for _, line := range runner.Lines() {
		if strings.Contains(line, "apt") || strings.HasPrefix(line, "env ") || strings.HasPrefix(line, "systemctl reload") || strings.HasPrefix(line, "systemctl restart") {
			t.Fatalf("dry run ran %s", line)
		}
	}
}

func TestPackagesUpgradeYesUpgradesLEMPAndReloadsNginx(t *testing.T) {
	h, runner := packagesHost(t, nil)
	code, out, errs := runWith(h, "packages", "upgrade", "--yes")
	if code != 0 {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	lines := runner.Lines()
	upgrade := slices.Index(lines, "env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install --only-upgrade -y --no-remove -o Dpkg::Options::=--force-confold nginx")
	reload := slices.Index(lines, "systemctl reload nginx")
	if upgrade < 0 || reload < upgrade {
		t.Fatalf("upgrade at %d, reload at %d in:\n%s", upgrade, reload, strings.Join(lines, "\n"))
	}
}

func TestPackagesUpgradeWithoutConfirmationChangesNothing(t *testing.T) {
	h, runner := packagesHost(t, map[string]string{"MEOW_PACKAGES_UPGRADE": "n"})
	code, out, errs := runWith(h, "packages", "upgrade", "--system")
	if code != 0 || !strings.Contains(out, "Nothing was upgraded") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	for _, line := range runner.Lines() {
		if strings.HasPrefix(line, "env ") {
			t.Fatalf("unconfirmed upgrade ran %s", line)
		}
	}
}

func TestPackagesUpgradeExitsBusyWhileInstallLockHeld(t *testing.T) {
	h, runner, root := packagesHostRoot(t, nil)
	_, release, err := (state.Store{Root: root}).LockInstallResume(hostlock.WithOp(context.Background(), "meow install"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	code, _, errs := runWith(h, "packages", "upgrade", "--yes")
	if code != stack.ExitInstallBusy || !strings.Contains(errs, `"meow install"`) {
		t.Fatalf("code=%d err=%q, want %d naming the holder", code, errs, stack.ExitInstallBusy)
	}
	for _, line := range runner.Lines() {
		if strings.HasPrefix(line, "env ") {
			t.Fatalf("ran %s while the install lock was busy", line)
		}
	}
}

// closedPipe fails every write with EPIPE once broken is set.
type closedPipe struct{ broken *atomic.Bool }

func (w closedPipe) Write(p []byte) (int, error) {
	if w.broken.Load() {
		return 0, syscall.EPIPE
	}
	return len(p), nil
}

func TestPackagesUpgradeSurvivesAClosedOutputPipe(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	seedEmptyAdvisories(t, root)
	fake := sys.NewFake()
	fake.On("apt list --upgradable", sys.Result{Stdout: []byte(cliUpgradable)}, nil)
	var broken atomic.Bool
	runner := sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		if c.Name == "env" {
			broken.Store(true) // the helper stops following while apt runs
		}
		return fake.Run(ctx, c)
	})
	out := closedPipe{&broken}
	code := RunWith([]string{"packages", "upgrade", "--yes"}, out, out, testHost(root, nil, false, runner))
	if code != 0 || !broken.Load() {
		t.Fatalf("code=%d, upgrade ran=%v", code, broken.Load())
	}
	if !signal.Ignored(syscall.SIGPIPE) {
		t.Fatal("meow packages upgrade does not ignore SIGPIPE: a closed pipe would kill it after apt")
	}
	lines := fake.Lines()
	upgrade := slices.Index(lines, "env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install --only-upgrade -y --no-remove -o Dpkg::Options::=--force-confold nginx")
	reload := slices.Index(lines, "systemctl reload nginx")
	refresh := slices.Index(lines[max(reload, 0):], "apt-get -o DPkg::Lock::Timeout=300 -o APT::Update::Error-Mode=any -qq update")
	if upgrade < 0 || reload < upgrade || refresh < 0 {
		t.Fatalf("upgrade %d, reload %d, refresh after reload %d in:\n%s", upgrade, reload, refresh, strings.Join(lines, "\n"))
	}
}

func TestPackagesListPrintsAdvisoriesKEVAndEOL(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)

	// Override env.json to have PHP 8.1 so EOL branch matches.
	envFile := filepath.Join(root, "etc/lemp/env.json")
	envJSON, err := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"web_user":       "nginx",
		"php": []map[string]any{{
			"ver":         "8.1",
			"fpm_service": "php8.1-fpm",
			"ini_dir":     filepath.Join(root, "etc/php/8.1/fpm/conf.d"),
		}},
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	// Write a fresh cached advisory feed so Store.Sync uses it with zero network calls.
	now := time.Now().UTC()
	feed := advisories.Feed{
		SchemaVersion: advisories.SchemaVersion,
		GeneratedAt:   now,
		Upstream: map[string][]advisories.Advisory{
			"nginx": {{
				ID:       "CVE-2025-1001",
				Severity: "CRITICAL",
				KEV:      true,
				Ranges:   []advisories.Range{{Introduced: "1.26.0", Fixed: "1.26.4"}},
			}},
			"redis": {{
				ID:       "CVE-2025-2002",
				Severity: "HIGH",
				Ranges:   []advisories.Range{{Introduced: "7.0.0"}},
			}},
			"php": {{
				ID:       "CVE-2025-3003",
				Severity: "HIGH",
				Ranges:   []advisories.Range{{Introduced: "8.1.0"}},
			}},
		},
		EOL: map[string]map[string]string{
			"php": {"8.1": "2025-12-31"},
		},
	}
	feedBytes, err := json.Marshal(feed)
	if err != nil {
		t.Fatal(err)
	}
	advCache := filepath.Join(root, "var/cache/meow-lemp/advisories.json")
	if err := os.MkdirAll(filepath.Dir(advCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(advCache, feedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	runner := sys.NewFake()
	runner.On("apt list --upgradable", sys.Result{Stdout: []byte("Listing...\nnginx/stable 1.26.4 amd64 [upgradable from: 1.26.3-1]\n")}, nil)
	runner.On("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n", sys.Result{Stdout: []byte(
		"installed\tnginx\t1.26.3-1\n" +
			"installed\tredis-server\t5:7.0.15-1\n" +
			"installed\tphp8.1-fpm\t8.1.31-1\n",
	)}, nil)

	h := testHost(root, nil, false, runner)
	code, out, errs := runWith(h, "packages", "list")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}

	for _, want := range []string{
		"Security advisories:",
		"COMPONENT",
		"CVE",
		"SEVERITY",
		"STATUS",
		"FIXED",
		"nginx",
		"CVE-2025-1001",
		"CRITICAL (KEV)",
		"fix available",
		"1.26.4",
		"redis",
		"CVE-2025-2002",
		"HIGH",
		"no fix yet",
		"php",
		"CVE-2025-3003",
		"EOL branch",
		"PHP 8.1 reached end-of-life on 2025-12-31",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in output:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Advisory feed check failed:") {
		t.Errorf("unexpected feed error warning in output:\n%s", out)
	}
}

func TestPackagesListPrintsAdvisoryFeedErrorNonFatally(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)

	// Write a cached packages.json with no updates and an advisory feed error.
	now := time.Now().UTC()
	snap := struct {
		packages.Status
		Catalogs map[string][]packages.Package `json:"catalogs"`
		System   []packages.Update             `json:"system"`
	}{
		Status: packages.Status{
			CheckedAt: now,
			Updates:   []packages.Update{},
			Advisories: &advisories.Report{
				CheckedAt: now,
				Stale:     true,
				Error:     "feed unreachable",
				Findings: []advisories.Finding{{
					Component: "nginx",
					Package:   "nginx",
					ID:        "CVE-2025-9999",
					Severity:  "HIGH",
					Status:    advisories.StatusNoFixYet,
				}},
				EOL: []advisories.EOLNotice{{
					Component: "php",
					Branch:    "8.1",
					EOLDate:   "2025-12-31",
				}},
			},
		},
		Catalogs: map[string][]packages.Package{"8.3": {}},
		System:   []packages.Update{},
	}
	b, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	pkgCache := filepath.Join(root, "var/cache/meow-lemp/packages.json")
	if err := os.MkdirAll(filepath.Dir(pkgCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pkgCache, b, 0o600); err != nil {
		t.Fatal(err)
	}

	h := testHost(root, nil, false, sys.NewFake())
	code, out, errs := runWith(h, "packages", "list")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	for _, want := range []string{
		"No LEMP package updates available.",
		"Security advisories:",
		"CVE-2025-9999",
		"Warning: PHP 8.1 reached end-of-life on 2025-12-31",
		"Advisory feed check failed: feed unreachable",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in output:\n%s", want, out)
		}
	}
}

func TestUpdateCheckPackagesPrintsAdvisories(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)

	envFile := filepath.Join(root, "etc/lemp/env.json")
	envJSON, err := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"web_user":       "nginx",
		"php": []map[string]any{{
			"ver":         "8.1",
			"fpm_service": "php8.1-fpm",
			"ini_dir":     filepath.Join(root, "etc/php/8.1/fpm/conf.d"),
		}},
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	feed := advisories.Feed{
		SchemaVersion: advisories.SchemaVersion,
		GeneratedAt:   now,
		Upstream: map[string][]advisories.Advisory{
			"nginx": {{
				ID:       "CVE-2025-1001",
				Severity: "CRITICAL",
				KEV:      true,
				Ranges:   []advisories.Range{{Introduced: "1.26.0", Fixed: "1.26.4"}},
			}},
		},
		EOL: map[string]map[string]string{
			"php": {"8.1": "2025-12-31"},
		},
	}
	feedBytes, err := json.Marshal(feed)
	if err != nil {
		t.Fatal(err)
	}
	advCache := filepath.Join(root, "var/cache/meow-lemp/advisories.json")
	if err := os.MkdirAll(filepath.Dir(advCache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(advCache, feedBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	runner := sys.NewFake()
	runner.On("apt list --upgradable", sys.Result{Stdout: []byte("Listing...\nnginx/stable 1.26.4 amd64 [upgradable from: 1.26.3-1]\n")}, nil)
	runner.On("dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n", sys.Result{Stdout: []byte(
		"installed\tnginx\t1.26.3-1\n" +
			"installed\tphp8.1-fpm\t8.1.31-1\n",
	)}, nil)

	h := testHost(root, nil, false, runner)
	code, out, errs := runWith(h, "update", "--check-packages")
	if code != 0 || errs != "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	for _, want := range []string{
		"Checking LEMP package updates",
		"nginx",
		"1.26.3-1",
		"1.26.4",
		"Security advisories:",
		"CVE-2025-1001",
		"CRITICAL (KEV)",
		"fix available",
		"Warning: PHP 8.1 reached end-of-life on 2025-12-31",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in output:\n%s", want, out)
		}
	}
}
