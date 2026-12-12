package helper

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/sys"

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

func TestPackageUpgradeJobRunsTheCLIInAHostUnit(t *testing.T) {
	s, fx := newPackageUpgradeServer(t)
	wantCode(t, do(s, rpc.ActionPackageUpgrade, rpc.PackageUpgradeArgs{Scope: "everything"}), rpc.CodeInvalidArgs)
	for _, tc := range []struct{ scope, command string }{
		{"lemp", "/usr/local/bin/meow packages upgrade --yes"},
		{"system", "/usr/local/bin/meow packages upgrade --yes --system"},
	} {
		fx.calls = nil
		result := waitPackageJob(t, s, startPackageUpgrade(t, s, tc.scope))
		if result.State != rpc.ToolOK || result.Tool != rpc.ActionPackageUpgrade || result.Domain != tc.scope {
			t.Fatalf("job = %+v", result)
		}
		if len(fx.calls) != 1 {
			t.Fatalf("want one host command, got %v", fx.calls)
		}
		line := strings.Join(fx.calls[0], " ")
		if !strings.HasPrefix(line, "systemd-run --wait --pipe --collect --quiet --service-type=exec --unit=meow-pkg-upgrade-") ||
			strings.Contains(line, "RuntimeMaxSec") || !strings.HasSuffix(line, ".service "+tc.command) {
			t.Fatalf("unexpected host command: %s", line)
		}
	}
}

func TestPackageUpgradeJobIsBusyWhenTheCLIFindsTheInstallLockHeld(t *testing.T) {
	s, _ := newPackageUpgradeServer(t)
	s.cfg.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		_, _ = io.WriteString(cmd.Stderr, "meow: an install, update or package upgrade is in progress (\"meow update\" (pid 9, running 3s)); try again after it finishes\n")
		return sys.Result{}, &sys.ExitError{Cmd: cmd, Code: stack.ExitInstallBusy}
	})
	result := waitPackageJob(t, s, startPackageUpgrade(t, s, "system"))
	if result.State != rpc.ToolFailed || result.ErrorCode != rpc.CodeBusy || !strings.Contains(result.Output, `"meow update"`) {
		t.Fatalf("job = %+v", result)
	}
}

func TestPackageUpgradeJobLeavesTheUnitRunningWhenItStopsFollowing(t *testing.T) {
	s, _ := newPackageUpgradeServer(t)
	var unit string
	var stopped bool
	started := make(chan struct{})
	s.cfg.Runner = sys.RunnerFunc(func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemd-run":
			for _, a := range cmd.Args {
				if name, ok := strings.CutPrefix(a, "--unit="); ok {
					unit = name
				}
			}
			_, _ = io.WriteString(cmd.Stdout, "Upgrading 2 LEMP package(s)\n")
			close(started)
			<-ctx.Done()
			return sys.Result{}, ctx.Err()
		case "systemctl":
			stopped = true
		}
		return sys.Result{}, nil
	})
	job := startPackageUpgrade(t, s, "lemp")
	<-started
	wantCode(t, do(s, rpc.ActionPackageUpgrade, rpc.PackageUpgradeArgs{Scope: "system"}), rpc.CodeBusy) // single-flight
	s.tools.Close()
	st, err := s.tools.Status(job, 0)
	if err != nil || st.State != rpc.ToolFailed || stopped || unit == "" ||
		!strings.Contains(st.Output, "keeps running in "+unit) || !strings.Contains(st.Output, "Upgrading 2 LEMP package(s)") {
		t.Fatalf("status = %+v, stopped = %v, error = %v", st, stopped, err)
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
