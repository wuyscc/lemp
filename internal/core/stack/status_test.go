package stack

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/distro"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type stubSites struct {
	entries []site.Entry
	err     error
}

func (s stubSites) List() ([]site.Entry, error) { return s.entries, s.err }

func TestShowOracleParity(t *testing.T) {
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "etc", "nginx", "conf.d")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	vhost := "# meow-lemp: type=php php=8.3\n"
	if err := os.WriteFile(filepath.Join(confDir, "a.example.com.conf"), []byte(vhost), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := sys.NewFake()
	fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)
	fake.On("systemctl is-active nginx", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active mariadb", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active php8.3-fpm", sys.Result{Stdout: []byte("inactive\n"), ExitCode: 3}, &sys.ExitError{Code: 3})
	fake.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 11.8.2-MariaDB, client 15.2\n")}, nil)

	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Runner: fake})
	if err != nil {
		t.Fatal(err)
	}

	layout := nginx.At(tmp)
	siteMgr := &site.Manager{
		Layout: layout,
		Env:    state.Env{SitesRoot: "/var/www"},
	}
	pmaMgr := &pma.Manager{Root: tmp, Layout: layout}
	panelMgr := &panel.Manager{Vhosts: site.In(layout)}

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out})
	err = ShowStatus(context.Background(), StatusDeps{
		UI:               u,
		Runner:           fake,
		Info:             info,
		Env:              state.Env{Family: "debian", OS: "debian 12", PHP: []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm"}}, DB: state.DB{Engine: "mariadb", Service: "mariadb"}},
		Distro:           d,
		Sites:            siteMgr,
		PMAInstalled:     pmaMgr.Installed,
		PanelDomain:      panelMgr.Domain,
		CertbotInstalled: func() bool { return false },
	})
	if err != nil {
		t.Fatalf("ShowStatus failed: %v", err)
	}

	got := out.String()
	wants := []string{
		"meow-lemp status",
		"OS: debian 12 (debian, x86_64)",
		"nginx: 1.26.2 [active]",
		"mariadb: 11.8.2 [active]",
		"PHP 8.3 [inactive]",
		"a.example.com",
		"certbot: no",
		"phpMyAdmin: no",
		"panel: no",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in output:\n%s", w, got)
		}
	}
}

func TestShowNoDBNoSitesAndExtrasInstalled(t *testing.T) {
	fake := sys.NewFake()
	fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)
	fake.On("systemctl is-active nginx", sys.Result{Stdout: []byte("active\n")}, nil)

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out})
	err := ShowStatus(context.Background(), StatusDeps{
		UI:               u,
		Runner:           fake,
		Info:             sys.OSInfo{ID: "rocky", Version: "9", Family: "rhel", Arch: "aarch64"},
		Env:              state.Env{Family: "rhel"},
		Sites:            stubSites{},
		PMAInstalled:     func() bool { return true },
		PanelDomain:      func() (string, error) { return "panel.example.com", nil },
		CertbotInstalled: func() bool { return true },
	})
	if err != nil {
		t.Fatalf("ShowStatus failed: %v", err)
	}

	got := out.String()
	wants := []string{
		"OS: rocky 9 (rhel, aarch64)",
		"database: none",
		"No sites yet. Add one: meow site add DOMAIN",
		"certbot: yes",
		"phpMyAdmin: yes",
		"panel: panel.example.com",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in output:\n%s", w, got)
		}
	}
}

func TestShowTTYTableStaticSiteAndUnknownDBVersion(t *testing.T) {
	fake := sys.NewFake()
	fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.27.0\n")}, nil)
	fake.On("systemctl is-active nginx", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active mysqld", sys.Result{Stdout: []byte("inactive\n")}, &sys.ExitError{Code: 3})
	fake.On("mysql --version", sys.Result{}, errors.New("missing"))
	fake.On("systemctl is-active php83-php-fpm", sys.Result{Stdout: []byte("active\n")}, nil)

	var out bytes.Buffer
	u := ui.New(ui.Options{Out: &out, Err: &out, TTY: true})
	err := ShowStatus(context.Background(), StatusDeps{
		UI:     u,
		Runner: fake,
		Info:   sys.OSInfo{ID: "almalinux", Version: "9", Family: "rhel", Arch: "x86_64"},
		Env: state.Env{
			Family: "rhel",
			DB:     state.DB{Engine: "mysql", Service: "mysqld"},
			PHP:    []state.PHP{{Ver: "8.3", FPMService: "php83-php-fpm"}},
		},
		Sites: stubSites{entries: []site.Entry{
			{Domain: "static.example.com", Type: "static", PHP: "", Root: "/var/www/static.example.com"},
		}},
		CertbotInstalled: func() bool { return false },
	})
	if err != nil {
		t.Fatalf("ShowStatus failed: %v", err)
	}

	got := out.String()
	wants := []string{
		"mysql: ? [inactive]",
		"PHP 8.3 [active]",
		"DOMAIN",
		"static.example.com",
		"php -",
	}
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in output:\n%s", w, got)
		}
	}
}

func TestShowPropagatesErrors(t *testing.T) {
	listErr := errors.New("read failed")
	if err := ShowStatus(context.Background(), StatusDeps{
		Sites:            stubSites{err: listErr},
		CertbotInstalled: func() bool { return false },
	}); !errors.Is(err, listErr) {
		t.Fatalf("expected Sites error, got %v", err)
	}

	panelErr := errors.New("panel failed")
	if err := ShowStatus(context.Background(), StatusDeps{
		PanelDomain:      func() (string, error) { return "", panelErr },
		CertbotInstalled: func() bool { return false },
	}); !errors.Is(err, panelErr) {
		t.Fatalf("expected PanelDomain error, got %v", err)
	}
}

func TestCollectStatus(t *testing.T) {
	fake := sys.NewFake()
	fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.26.2\n")}, nil)
	fake.On("systemctl is-active nginx", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active mariadb", sys.Result{Stdout: []byte("active\n")}, nil)
	fake.On("systemctl is-active php8.3-fpm", sys.Result{Stdout: []byte("inactive\n"), ExitCode: 3}, &sys.ExitError{Code: 3})
	fake.On("mariadb --version", sys.Result{Stdout: []byte("mariadb from 11.8.2-MariaDB, client 15.2\n")}, nil)

	info := sys.OSInfo{ID: "debian", Version: "12", Family: "debian", Arch: "x86_64"}
	d, err := distro.New(distro.Options{Info: info, Runner: fake})
	if err != nil {
		t.Fatal(err)
	}

	rep, err := CollectStatus(context.Background(), StatusDeps{
		Runner: fake,
		Info:   info,
		Env: state.Env{
			Family: "debian",
			OS:     "debian 12",
			PHP:    []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm"}},
			DB:     state.DB{Engine: "mariadb", Service: "mariadb"},
		},
		Distro: d,
		Sites: stubSites{entries: []site.Entry{
			{Domain: "a.example.com", Type: "php", PHP: "8.3", Root: "/var/www/a.example.com"},
		}},
		PMAInstalled:     func() bool { return true },
		PanelDomain:      func() (string, error) { return "panel.example.com", nil },
		CertbotInstalled: func() bool { return true },
	})
	if err != nil {
		t.Fatalf("CollectStatus failed: %v", err)
	}

	if rep.OS != info {
		t.Errorf("OS = %+v, want %+v", rep.OS, info)
	}
	if rep.Nginx.Name != "nginx" || rep.Nginx.Unit != "nginx" || rep.Nginx.Version != "1.26.2" || rep.Nginx.State != "active" || !rep.Nginx.Active {
		t.Errorf("unexpected Nginx status: %+v", rep.Nginx)
	}
	if rep.DB == nil || rep.DB.Name != "mariadb" || rep.DB.Unit != "mariadb" || rep.DB.Version != "11.8.2" || rep.DB.State != "active" || !rep.DB.Active {
		t.Errorf("unexpected DB status: %+v", rep.DB)
	}
	if len(rep.PHP) != 1 || rep.PHP[0].Name != "php" || rep.PHP[0].Unit != "php8.3-fpm" || rep.PHP[0].Version != "8.3" || rep.PHP[0].State != "inactive" || rep.PHP[0].Active {
		t.Errorf("unexpected PHP status: %+v", rep.PHP)
	}
	if svcs := rep.Services(); len(svcs) != 3 {
		t.Errorf("Services() len = %d, want 3", len(svcs))
	}
	if len(rep.Sites) != 1 || rep.Sites[0].Domain != "a.example.com" {
		t.Errorf("unexpected Sites: %+v", rep.Sites)
	}
	if !rep.Certbot || !rep.PhpMyAdmin || rep.PanelDomain != "panel.example.com" {
		t.Errorf("unexpected extras: certbot=%v pma=%v panel=%q", rep.Certbot, rep.PhpMyAdmin, rep.PanelDomain)
	}
}

func TestCollectStatusNoDBAndUnitHelpers(t *testing.T) {
	fake := sys.NewFake()
	fake.On("nginx -v", sys.Result{Stderr: []byte("nginx version: nginx/1.27.0\n")}, nil)
	fake.On("systemctl is-active nginx", sys.Result{Stdout: []byte("active\n")}, nil)

	rep, err := CollectStatus(context.Background(), StatusDeps{
		Runner:           fake,
		Info:             sys.OSInfo{ID: "rocky", Version: "9", Family: "rhel", Arch: "aarch64"},
		Env:              state.Env{Family: "rhel"},
		Sites:            stubSites{},
		CertbotInstalled: func() bool { return false },
	})
	if err != nil {
		t.Fatalf("CollectStatus failed: %v", err)
	}
	if rep.DB != nil {
		t.Errorf("expected nil DB, got %+v", rep.DB)
	}
	if len(rep.Services()) != 1 {
		t.Errorf("Services() len = %d, want 1", len(rep.Services()))
	}

	if got := DBServiceUnit(nil); got != "" {
		t.Errorf("DBServiceUnit(nil) = %q, want empty", got)
	}
	if got := DBServiceUnit(&state.Env{DB: state.DB{Engine: "mariadb"}}); got != "mariadb" {
		t.Errorf("DBServiceUnit(engine fallback) = %q, want mariadb", got)
	}
	if got := DBServiceUnit(&state.Env{DB: state.DB{Engine: "mysql", Service: "mysqld"}}); got != "mysqld" {
		t.Errorf("DBServiceUnit(explicit service) = %q, want mysqld", got)
	}

	env := &state.Env{PHP: []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm"}, {Ver: ""}}}
	if units := PHPServiceUnits(env, nil); len(units) != 1 || units[0] != "php8.3-fpm" {
		t.Errorf("PHPServiceUnits(nil distro) = %v, want [php8.3-fpm]", units)
	}
	if units := PHPServiceUnits(nil, nil); units != nil {
		t.Errorf("PHPServiceUnits(nil env) = %v, want nil", units)
	}
}
