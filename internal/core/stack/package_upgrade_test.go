package stack

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"meow/internal/core/hostlock"
	"meow/internal/core/packages"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const (
	aptMetadata    = "apt-get -o DPkg::Lock::Timeout=300 -o APT::Update::Error-Mode=any -qq update"
	aptUpgradable  = "apt list --upgradable"
	aptLEMPUpgrade = "env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install --only-upgrade -y --no-remove -o Dpkg::Options::=--force-confold mariadb-server nginx php8.4-fpm"
	aptSysUpgrade  = "env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 upgrade -y --no-remove -o Dpkg::Options::=--force-confold"
)

const upgradableList = `Listing...
mariadb-server/stable 11.8.2 amd64 [upgradable from: 11.8.1]
nginx/stable 1.28.1 amd64 [upgradable from: 1.28.0]
php8.4-fpm/stable 8.4.16 amd64 [upgradable from: 8.4.15]
bash/stable 5.2 amd64 [upgradable from: 5.1]
`

// upgradeFake hides the commands that loading the distro ran.
type upgradeFake struct {
	*sys.Fake
	base int
}

func (f upgradeFake) Lines() []string { return f.Fake.Lines()[f.base:] }

func upgradeStack(t *testing.T, dry bool) (*Stack, upgradeFake, string) {
	t.Helper()
	return upgradeStackWith(t, dry, nil)
}

// upgradeStackWith lets wrap observe each command before the fake answers it.
func upgradeStackWith(t *testing.T, dry bool, wrap func(context.Context, sys.Cmd)) (*Stack, upgradeFake, string) {
	t.Helper()
	root := t.TempDir()
	seedEmptyAdvisories(t, root)
	for _, dir := range []string{"etc/meow-lemp"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=debian\nVERSION_ID=12\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := sys.NewFake()
	var runner sys.Runner = fake
	if wrap != nil {
		runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
			wrap(ctx, c)
			return fake.Run(ctx, c)
		})
	}
	stk := New(Options{
		Root: root, Runner: runner, DryRun: dry,
		UI: ui.New(ui.Options{Out: io.Discard, Err: io.Discard, Runner: runner, DryRun: dry}),
	})
	if _, err := stk.EnsureDistro(); err != nil {
		t.Fatal(err)
	}
	stk.Env = &state.Env{Family: "debian", DB: state.DB{Engine: "mariadb", Service: "mariadb"}, PHP: []state.PHP{{Ver: "8.4"}}}
	fake.On(aptUpgradable, sys.Result{Stdout: []byte(upgradableList)}, nil)
	return stk, upgradeFake{fake, len(fake.Lines())}, root
}

func indexOf(t *testing.T, lines []string, want string, from int) int {
	t.Helper()
	for i := from; i < len(lines); i++ {
		if lines[i] == want {
			return i
		}
	}
	t.Fatalf("%q not run after line %d in:\n%s", want, from, strings.Join(lines, "\n"))
	return -1
}

func TestUpgradeLEMPPackagesThenRestartsThenRefreshesCheck(t *testing.T) {
	stk, runner, root := upgradeStack(t, false)
	upgraded, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeLEMP})
	if err != nil {
		t.Fatal(err)
	}
	if len(upgraded) != 3 || slices.ContainsFunc(upgraded, func(u packages.Update) bool { return u.Name == "bash" }) {
		t.Fatalf("upgraded = %+v, want only the LEMP packages", upgraded)
	}
	lines := runner.Lines()
	meta := indexOf(t, lines, aptMetadata, 0)
	apt := indexOf(t, lines, aptLEMPUpgrade, meta)
	nginx := indexOf(t, lines, "systemctl reload nginx", apt)
	fpm := indexOf(t, lines, "systemctl reload php8.4-fpm", nginx)
	indexOf(t, lines, aptMetadata, fpm) // the package check is refreshed last
	for i, line := range lines {
		if strings.HasPrefix(line, "systemctl") && i < apt {
			t.Fatalf("%s ran before apt finished", line)
		}
		if strings.Contains(line, " upgrade -y") {
			t.Fatalf("LEMP scope ran a full upgrade: %s", line)
		}
		if line == "systemctl restart mariadb" {
			t.Fatal("restarted the database that its Debian maintainer scripts restart")
		}
	}
	status, err := (packages.Manager{Root: root}).Status()
	if err != nil || status.CheckedAt.IsZero() {
		t.Fatalf("package check not refreshed: %+v, %v", status, err)
	}
	if _, err := os.Stat(hostlock.Path(root, "config")); err != nil {
		t.Fatalf("reloads did not take the config lock: %v", err)
	}
}

func TestUpgradeSystemPackagesRestartsAffectedServices(t *testing.T) {
	stk, runner, _ := upgradeStack(t, false)
	runner.On(aptUpgradable, sys.Result{Stdout: []byte("Listing...\nnginx/stable 1.28.1 amd64 [upgradable from: 1.28.0]\nbash/stable 5.2 amd64 [upgradable from: 5.1]\n")}, nil)
	upgraded, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeSystem})
	if err != nil || len(upgraded) != 2 {
		t.Fatalf("upgraded = %+v, %v", upgraded, err)
	}
	lines := runner.Lines()
	apt := indexOf(t, lines, aptSysUpgrade, 0)
	indexOf(t, lines, "systemctl reload nginx", apt)
	for _, line := range lines {
		if strings.Contains(line, "mariadb") && strings.HasPrefix(line, "systemctl") || strings.Contains(line, "php8.4-fpm") {
			t.Fatalf("restarted an unaffected service: %s", line)
		}
	}
}

func TestUpgradePackagesFailsFastWhileInstallLockHeld(t *testing.T) {
	stk, runner, root := upgradeStack(t, false)
	holder := hostlock.WithOp(context.Background(), "meow install")
	_, release, err := (state.Store{Root: root}).LockInstallResume(holder)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, err = stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeLEMP})
	var busy UpgradeInProgressError
	if !errors.As(err, &busy) || !strings.Contains(err.Error(), `"meow install"`) {
		t.Fatalf("err = %v, want the install lock busy naming its holder", err)
	}
	if lines := runner.Lines(); len(lines) != 0 {
		t.Fatalf("ran commands while the install lock was busy: %v", lines)
	}
}

func TestUpgradePackagesDryRunRunsNothing(t *testing.T) {
	stk, runner, _ := upgradeStack(t, true)
	if _, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeLEMP}); err != nil {
		t.Fatal(err)
	}
	if lines := runner.Lines(); len(lines) != 0 {
		t.Fatalf("dry run ran %v", lines)
	}
}

func TestUpgradePackagesDeclinedChangesNothing(t *testing.T) {
	stk, runner, _ := upgradeStack(t, false)
	var offered []packages.Update
	_, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{
		Scope:   packages.ScopeLEMP,
		Confirm: func(p []packages.Update) (bool, error) { offered = p; return false, nil },
	})
	if !errors.Is(err, ErrUpgradeCancelled) || len(offered) != 3 {
		t.Fatalf("err = %v, offered %+v", err, offered)
	}
	for _, line := range runner.Lines() {
		if strings.HasPrefix(line, "env ") || strings.HasPrefix(line, "systemctl") {
			t.Fatalf("declined upgrade ran %s", line)
		}
	}
}

func TestUpgradePackagesReportsRestartFailureAfterUpgrade(t *testing.T) {
	stk, runner, root := upgradeStack(t, false)
	runner.On("systemctl reload nginx", sys.Result{}, errors.New("exit status 1"))
	upgraded, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeLEMP})
	if err == nil || len(upgraded) != 3 || !strings.Contains(err.Error(), "did not restart") {
		t.Fatalf("upgraded = %+v, err = %v", upgraded, err)
	}
	lines := runner.Lines()
	indexOf(t, lines, "systemctl reload php8.4-fpm", 0) // the other services still reload
	if status, _ := (packages.Manager{Root: root}).Status(); status.CheckedAt.IsZero() {
		t.Fatal("package check not refreshed after a restart failure")
	}
}

func TestUpgradeRestartsTheDatabaseOnEL(t *testing.T) {
	stk, runner, _ := upgradeStack(t, false)
	stk.Env.Family = "rhel"
	runner.On("rpm -qa --qf %{NAME}\t%{EVR}\\n", sys.Result{Stdout: []byte("mariadb-server\t11.8.1-1\nbash\t5.1-1\n")}, nil)
	runner.On("dnf -q -C repoquery --upgrades --latest-limit=1 --archlist=x86_64,noarch --qf %{name}\t%{evr}",
		sys.Result{Stdout: []byte("mariadb-server\t11.8.2-1\nbash\t5.2-1\n")}, nil)
	if _, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeLEMP}); err != nil {
		t.Fatal(err)
	}
	lines := runner.Lines()
	apt := indexOf(t, lines, "dnf upgrade -y --setopt=obsoletes=0 mariadb-server", 0)
	indexOf(t, lines, "systemctl restart mariadb", apt)
}

func TestUpgradeKeepsAptRunningWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var aptCtxErr error = errors.New("apt did not run")
	stk, _, _ := upgradeStackWith(t, false, func(c context.Context, cmd sys.Cmd) {
		switch {
		case cmd.Name == "apt": // listing pending upgrades: the operator presses Ctrl-C
			cancel()
		case cmd.Name == "env":
			aptCtxErr = c.Err()
		}
	})
	_, _ = stk.UpgradePackages(ctx, PackageUpgradeOptions{Scope: packages.ScopeLEMP})
	if aptCtxErr != nil {
		t.Fatalf("apt-get ran with a cancelled ctx (%v): a signal would SIGKILL it mid-dpkg", aptCtxErr)
	}
}

// brokenPipe fails every write with EPIPE once broken is set, like the
// helper's end of a systemd-run --pipe closing.
type brokenPipe struct{ broken *atomic.Bool }

func (w brokenPipe) Write(p []byte) (int, error) {
	if w.broken.Load() {
		return 0, syscall.EPIPE
	}
	return len(p), nil
}

func TestUpgradeFinishesItsStepsAfterTheOutputPipeCloses(t *testing.T) {
	for _, family := range []string{"debian", "rhel"} {
		t.Run(family, func(t *testing.T) {
			var broken atomic.Bool
			stk, runner, _ := upgradeStackWith(t, false, func(_ context.Context, cmd sys.Cmd) {
				if cmd.Name == "env" || cmd.Name == "dnf" && slices.Contains(cmd.Args, "upgrade") {
					broken.Store(true) // the helper stops following while apt runs
				}
			})
			out := brokenPipe{&broken}
			stk.opts.UI = ui.New(ui.Options{Out: out, Err: out, Runner: stk.opts.Runner})
			stk.Svc.UI = stk.opts.UI
			stk.Env.Family = family
			runner.On("rpm -qa --qf %{NAME}\t%{EVR}\\n", sys.Result{Stdout: []byte("mariadb-server\t11.8.1-1\nnginx\t1.28.0-1\nphp84-php-fpm\t8.4.15-1\n")}, nil)
			runner.On("dnf -q -C repoquery --upgrades --latest-limit=1 --archlist=x86_64,noarch --qf %{name}\t%{evr}",
				sys.Result{Stdout: []byte("mariadb-server\t11.8.2-1\nnginx\t1.28.1-1\nphp84-php-fpm\t8.4.16-1\n")}, nil)
			if _, err := stk.UpgradePackages(context.Background(), PackageUpgradeOptions{Scope: packages.ScopeLEMP}); err != nil {
				t.Fatal(err)
			}
			if !broken.Load() {
				t.Fatal("the upgrade command never ran")
			}
			lines := runner.Lines()
			upgrade, refresh := aptLEMPUpgrade, aptMetadata
			if family == "rhel" {
				upgrade = "dnf upgrade -y --setopt=obsoletes=0 mariadb-server nginx php84-php-fpm"
				refresh = "dnf -q --refresh --setopt=*.skip_if_unavailable=False makecache"
			}
			step := indexOf(t, lines, upgrade, 0)
			if family == "rhel" {
				step = indexOf(t, lines, "systemctl restart mariadb", step)
			}
			step = indexOf(t, lines, "systemctl reload nginx", step)
			step = indexOf(t, lines, "systemctl reload php8.4-fpm", step)
			indexOf(t, lines, refresh, step)
		})
	}
}
