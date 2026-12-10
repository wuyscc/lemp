package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"meow/internal/core/buildinfo"
	"meow/internal/core/hostdb"
	"meow/internal/core/stack"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
)

func TestDashboardRequiresTerminal(t *testing.T) {
	code, _, stderr := runWith(testHost(t.TempDir(), nil, false, &fakeRunner{}), "tui")
	if code == 0 || !strings.Contains(stderr, "meow status") {
		t.Fatalf("tui without terminal: exit=%d stderr=%q", code, stderr)
	}
}

func TestDashboardLoadRefreshAndQuit(t *testing.T) {
	load := func() tea.Msg {
		return dashboardStatus{report: &stack.StatusReport{
			Nginx:       stack.ServiceStatus{Name: "nginx", Version: "1.28", Active: true},
			PanelDomain: "admin.example.com",
			PanelActive: true,
		}}
	}
	m := newDashboard(load)
	if got := m.View().Content; !strings.Contains(got, "Loading server status") {
		t.Fatalf("missing loading state: %q", got)
	}
	m.Update(m.Init()())
	for _, want := range []string{"meow " + buildinfo.Version + " · Server status", "nginx 1.28 — running", "Panel · admin.example.com — running"} {
		if got := m.View().Content; !strings.Contains(got, want) {
			t.Errorf("dashboard missing %q: %q", want, got)
		}
	}

	m.Update(dashboardStatus{err: errors.New("permission denied")})
	if got := m.View().Content; !strings.Contains(got, "Press r to retry") {
		t.Fatalf("missing retry: %q", got)
	}
	_, refresh := m.Update(tea.KeyPressMsg(tea.Key{Code: 'r', Text: "r"}))
	if refresh == nil || !m.loading {
		t.Fatal("refresh did not start loading")
	}
	_, repeated := m.Update(tea.KeyPressMsg(tea.Key{Code: 'r', Text: "r"}))
	if repeated != nil {
		t.Fatal("started a second load while the first was in flight")
	}
	m.Update(refresh())
	m.Update(dashboardStatus{})
	if got := m.View().Content; !strings.Contains(got, "Run sudo meow install") {
		t.Fatalf("missing empty-state guidance: %q", got)
	}
	_, quit := m.Update(tea.KeyPressMsg(tea.Key{Code: 'q', Text: "q"}))
	if quit == nil {
		t.Fatal("q did not quit")
	}
	if _, ok := quit().(tea.QuitMsg); !ok {
		t.Fatal("q did not request termination")
	}
}

func TestReadDashboardOnUnconfiguredHost(t *testing.T) {
	runner := &fakeRunner{}
	result := readDashboard(context.Background(), testHost(t.TempDir(), nil, false, runner).withDefaults())
	if result.err != nil || result.report != nil || len(runner.calls) != 0 {
		t.Fatalf("unexpected work on unconfigured host: %+v, commands=%v", result, runner.calls)
	}
}

func TestReadDashboardCollectsConfiguredServices(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	runner := &fakeRunner{fn: func(cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemctl":
			return sys.Result{Stdout: []byte("active\n")}, nil
		case "nginx":
			return sys.Result{Stderr: []byte("nginx version: nginx/1.28.0\n")}, nil
		default:
			return sys.Result{}, nil
		}
	}}
	got := readDashboard(context.Background(), testHost(root, nil, false, runner).withDefaults())
	if got.err != nil || got.report == nil {
		t.Fatalf("read status: %+v", got)
	}
	services := got.report.Services()
	if got.report.OS.ID != "ubuntu" || len(services) != 3 ||
		services[0].Version != "1.28.0" || !services[0].Active ||
		services[1].Name != "mariadb" || services[2].Unit != "php8.3-fpm" {
		t.Fatalf("unexpected report: %+v", got.report)
	}
}

func TestStatusReadsWithoutDatabaseOwnership(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	if err := hostdb.Initialize(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	conn, err := hostdb.Open(filepath.Join(root, hostdb.Path), false)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("DROP TABLE owned_resources"); err != nil {
		t.Fatal(err)
	}

	host := testHost(root, nil, false, &fakeRunner{}).withDefaults()
	got := readDashboard(context.Background(), host)
	if got.err != nil || got.report == nil || got.report.DB == nil {
		t.Errorf("dashboard status: %+v", got)
	}
	for _, args := range [][]string{{"status"}, {"status", "--json"}} {
		if code, out, stderr := runWith(host, args...); code != 0 || !strings.Contains(out, "mariadb") {
			t.Errorf("%v: exit=%d output=%q stderr=%q", args, code, out, stderr)
		}
	}
	var count int
	if err := conn.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'owned_resources'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("status changed ownership schema: count=%d err=%v", count, err)
	}
}

func TestStatusReportsCorruptConfiguration(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	if err := os.WriteFile(filepath.Join(root, "etc/lemp/env.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	host := testHost(root, nil, false, &fakeRunner{}).withDefaults()
	got := readDashboard(context.Background(), host)
	if got.err == nil || !strings.Contains(got.err.Error(), "parse") || got.report != nil {
		t.Fatalf("dashboard status: %+v", got)
	}
	if code, out, stderr := runWith(host, "status", "--json"); code == 0 || out != "" || !strings.Contains(stderr, got.err.Error()) {
		t.Fatalf("status --json: exit=%d output=%q stderr=%q", code, out, stderr)
	}
}

func TestDashboardLeavesEntryMigrationToStatusCommand(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	layout := nginx.At(root)
	if err := os.MkdirAll(layout.VhostDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(layout.Vhost("admin.example.com"), []byte("# meow-lemp: type=panel php=-\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &fakeRunner{fn: func(cmd sys.Cmd) (sys.Result, error) {
		if cmd.Name == "systemctl" && strings.Join(cmd.Args, " ") == "is-active meow-panel" {
			return sys.Result{Stdout: []byte("active\n")}, nil
		}
		return sys.Result{}, nil
	}}
	host := testHost(root, nil, false, runner).withDefaults()
	got := readDashboard(context.Background(), host)
	if got.err != nil || got.report == nil || got.report.PanelDomain != "admin.example.com" || !got.report.PanelActive {
		t.Fatalf("dashboard status: %+v", got)
	}
	if _, err := os.Stat(layout.DefaultVhost()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dashboard migrated fallback vhost: %v", err)
	}

	code, out, stderr := runWith(host, "status")
	if code != 0 || !strings.Contains(out, "panel: admin.example.com") {
		t.Fatalf("status: exit=%d output=%q stderr=%q", code, out, stderr)
	}
	if _, err := os.Stat(layout.DefaultVhost()); err != nil {
		t.Fatalf("status did not run the usual entry migration: %v", err)
	}
}
