package cli

import (
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

const cliUpgradable = `Listing...
nginx/stable 1.28.1 amd64 [upgradable from: 1.28.0]
bash/stable 5.2 amd64 [upgradable from: 5.1]
`

func packagesHost(t *testing.T, env map[string]string) (Host, *sys.Fake) {
	t.Helper()
	root := t.TempDir()
	setupInstalledRoot(t, root)
	runner := sys.NewFake()
	runner.On("apt list --upgradable", sys.Result{Stdout: []byte(cliUpgradable)}, nil)
	return testHost(root, env, false, runner), runner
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
