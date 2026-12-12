package helper

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/hostlock"

	"meow/internal/core/packages"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func TestPHPExtensionPackageCatalogUsesInstalledVersionAndRecipe(t *testing.T) {
	s, runner := newPHPExtServer(t)
	store := s.stateStore()
	if err := store.WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "www-data",
		PHP: []state.PHP{{Ver: "8.4", FPMService: "php8.4-fpm"}},
	}); err != nil {
		t.Fatal(err)
	}
	runner.out["apt list --all-versions php8.4-*"] = []byte("php8.4-redis/stable 6.0 amd64\n")
	runner.out["apt-cache policy php8.4-redis"] = []byte("php8.4-redis:\n  Candidate: 6.0\n")
	runner.out["dpkg-query -W -f=${db:Status-Status}\t${Package}\t${Version}\\n"] = []byte("installed\tphp8.4-mysql\t8.4.15\n")
	runner.out["dpkg-query -L -- php8.4-mysql"] = []byte("/usr/lib/php/20240924/pdo_mysql.so\n")

	wantCode(t, do(s, rpc.ActionPHPPackages, rpc.PHPVersionArgs{PHP: "8.3"}), rpc.CodeInvalidArgs)
	response := do(s, rpc.ActionPHPPackages, rpc.PHPVersionArgs{PHP: "8.4"})
	wantCode(t, response, "")
	var catalog packages.Catalog
	if err := json.Unmarshal(response.Data, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Available) != 1 || catalog.Available[0].Name != "php8.4-redis" ||
		len(catalog.Installed) != 1 || catalog.Installed[0].Name != "php8.4-mysql" || catalog.Installed[0].Removable {
		t.Fatalf("unexpected package catalog: %+v", catalog)
	}
}

const helperUpgradable = `Listing...
nginx/stable 1.28.1 amd64 [upgradable from: 1.28.0]
bash/stable 5.2 amd64 [upgradable from: 5.1]
`

func newPackageUpgradeServer(t *testing.T) (*Server, *fakeExec) {
	t.Helper()
	s, fx := newPHPExtServer(t)
	if err := os.MkdirAll(filepath.Dir(s.stateStore().File()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.stateStore().WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "www-data",
		PHP: []state.PHP{{Ver: "8.4", FPMService: "php8.4-fpm"}},
	}); err != nil {
		t.Fatal(err)
	}
	fx.out["apt list --upgradable"] = []byte(helperUpgradable)
	return s, fx
}

func waitPackageJob(t *testing.T, s *Server, job string) rpc.ToolStatusResult {
	t.Helper()
	s.tools.Wait()
	st, err := s.tools.Status(job, 0)
	if err != nil || st.State == rpc.ToolRunning {
		t.Fatalf("job = %+v, %v", st, err)
	}
	return st
}

func startPackageUpgrade(t *testing.T, s *Server, scope string) string {
	t.Helper()
	response := do(s, rpc.ActionPackageUpgrade, rpc.PackageUpgradeArgs{Scope: scope})
	wantCode(t, response, "")
	var job rpc.ToolRunResult
	if err := json.Unmarshal(response.Data, &job); err != nil || !rpc.ValidJobID(job.Job) {
		t.Fatalf("job = %+v, %v", job, err)
	}
	return job.Job
}

func TestPackageUpgradeJobUpgradesThenReloads(t *testing.T) {
	s, fx := newPackageUpgradeServer(t)
	wantCode(t, do(s, rpc.ActionPackageUpgrade, rpc.PackageUpgradeArgs{Scope: "everything"}), rpc.CodeInvalidArgs)
	result := waitPackageJob(t, s, startPackageUpgrade(t, s, "lemp"))
	if result.State != rpc.ToolOK || result.Tool != rpc.ActionPackageUpgrade || result.Domain != "lemp" {
		t.Fatalf("job = %+v", result)
	}
	upgrade, reload := -1, -1
	for i, c := range fx.calls {
		switch strings.Join(c, " ") {
		case "env DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=300 install --only-upgrade -y --no-remove -o Dpkg::Options::=--force-confold nginx":
			upgrade = i
		case "systemctl reload nginx":
			reload = i
		}
	}
	if upgrade < 0 || reload < upgrade {
		t.Fatalf("upgrade at %d, reload at %d: %v", upgrade, reload, fx.calls)
	}
}

func TestPackageUpgradeJobIsBusyWhileInstallLockHeld(t *testing.T) {
	s, fx := newPackageUpgradeServer(t)
	_, release, err := s.stateStore().LockInstallResume(hostlock.WithOp(context.Background(), "meow update"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	result := waitPackageJob(t, s, startPackageUpgrade(t, s, "system"))
	if result.State != rpc.ToolFailed || result.ErrorCode != rpc.CodeBusy || !strings.Contains(result.Output, `"meow update"`) {
		t.Fatalf("job = %+v", result)
	}
	for _, c := range fx.calls {
		if c[0] == "env" || c[0] == "apt" || c[0] == "apt-get" {
			t.Fatalf("ran %v while the install lock was busy", c)
		}
	}
}

func TestPackageUpgradeJobIsSingleFlight(t *testing.T) {
	s, fx := newPackageUpgradeServer(t)
	started, unblock := make(chan struct{}), make(chan struct{})
	fx.on = func(c call) ([]byte, error, bool) {
		if c[0] == "env" {
			close(started)
			<-unblock
		}
		return nil, nil, false
	}
	job := startPackageUpgrade(t, s, "lemp")
	<-started
	wantCode(t, do(s, rpc.ActionPackageUpgrade, rpc.PackageUpgradeArgs{Scope: "system"}), rpc.CodeBusy)
	close(unblock)
	if result := waitPackageJob(t, s, job); result.State != rpc.ToolOK {
		t.Fatalf("job = %+v", result)
	}
}

func TestPackageSystemReportsEveryUpgradablePackage(t *testing.T) {
	s, _ := newPackageUpgradeServer(t)
	var cached packages.Status
	response := do(s, rpc.ActionPackageSystem, struct{}{})
	wantCode(t, response, "")
	if err := json.Unmarshal(response.Data, &cached); err != nil || !cached.Stale || len(cached.Updates) != 0 {
		t.Fatalf("cached = %+v, %v", cached, err)
	}
	response = do(s, rpc.ActionPackageSystemCheck, struct{}{})
	wantCode(t, response, "")
	var checked packages.Status
	if err := json.Unmarshal(response.Data, &checked); err != nil || checked.Stale || len(checked.Updates) != 2 {
		t.Fatalf("checked = %+v, %v", checked, err)
	}
	response = do(s, rpc.ActionPackageSystem, struct{}{})
	if err := json.Unmarshal(response.Data, &cached); err != nil || cached.Stale || len(cached.Updates) != 2 || cached.Updates[1].Name != "bash" {
		t.Fatalf("cached after check = %+v, %v", cached, err)
	}
}
