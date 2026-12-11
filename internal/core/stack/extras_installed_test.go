package stack

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
)

func TestExtraInstalled(t *testing.T) {
	type fixture func(t *testing.T, s *Stack, root string)
	writeFile := func(t *testing.T, path string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x"), mode); err != nil {
			t.Fatal(err)
		}
	}
	pmaOn := func(domain string) fixture {
		return func(t *testing.T, s *Stack, root string) {
			writeFile(t, filepath.Join(root, "usr/share/phpmyadmin/index.php"), 0o644)
			if err := s.opts.State.Set(pma.StateKey, domain); err != nil {
				t.Fatal(err)
			}
		}
	}
	vhost := func(domain, typ string) fixture {
		return func(t *testing.T, s *Stack, root string) {
			if err := site.In(s.Layout).Write(domain, typ, "8.3", "", "server {}\n"); err != nil {
				t.Fatal(err)
			}
		}
	}
	registered := func(domain, state string) fixture {
		return func(t *testing.T, s *Stack, root string) {
			e := isolation.Entry{Domain: domain, ID: "0123abcd", User: "site-0123abcd", State: state}
			if state == isolation.StateActive {
				e.UID, e.GID = 2001, 2001
			}
			if err := isolation.RegistryAt(root).Put(e); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name, app, domain string
		lookPath          func(string) (string, error)
		setup             []fixture
		want              bool
	}{
		{name: "pma missing", app: "pma", domain: "db.example.com"},
		{name: "pma on domain", app: "pma", domain: "db.example.com", setup: []fixture{pmaOn("db.example.com")}, want: true},
		{name: "pma on another domain", app: "pma", domain: "db.example.com", setup: []fixture{pmaOn("old.example.com")}},
		{name: "composer missing", app: "composer"},
		{name: "composer not executable", app: "composer", setup: []fixture{func(t *testing.T, _ *Stack, root string) {
			writeFile(t, filepath.Join(root, "usr/local/bin/composer"), 0o644)
		}}},
		{name: "composer installed", app: "composer", setup: []fixture{func(t *testing.T, _ *Stack, root string) {
			writeFile(t, filepath.Join(root, "usr/local/bin/composer"), 0o755)
		}}, want: true},
		{name: "certbot missing", app: "certbot"},
		{name: "certbot installed", app: "certbot", lookPath: func(name string) (string, error) {
			if name == "certbot" {
				return "/usr/bin/certbot", nil
			}
			return "", errors.New("not found")
		}, want: true},
		{name: "panel missing", app: "panel", domain: "panel.example.com"},
		{name: "panel on domain", app: "panel", domain: "panel.example.com", setup: []fixture{vhost("panel.example.com", "panel")}, want: true},
		{name: "panel on another domain", app: "panel", domain: "panel.example.com", setup: []fixture{vhost("other.example.com", "panel")}},
		{name: "wp missing", app: "wp", domain: "blog.example.com"},
		{name: "wp active", app: "wp", domain: "blog.example.com", setup: []fixture{registered("blog.example.com", isolation.StateActive), vhost("blog.example.com", "wordpress")}, want: true},
		{name: "wp provisioning", app: "wp", domain: "blog.example.com", setup: []fixture{registered("blog.example.com", isolation.StateProvisioning), vhost("blog.example.com", "wordpress")}},
		{name: "wp on a php site", app: "wp", domain: "blog.example.com", setup: []fixture{registered("blog.example.com", isolation.StateActive), vhost("blog.example.com", "php")}},
		{name: "wp without vhost", app: "wp", domain: "blog.example.com", setup: []fixture{registered("blog.example.com", isolation.StateActive)}},
		{name: "laravel active", app: "laravel", domain: "app.example.com", setup: []fixture{registered("app.example.com", isolation.StateActive), vhost("app.example.com", "laravel")}, want: true},
		{name: "laravel on a wordpress site", app: "laravel", domain: "app.example.com", setup: []fixture{registered("app.example.com", isolation.StateActive), vhost("app.example.com", "wordpress")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			lookPath := tc.lookPath
			if lookPath == nil {
				lookPath = func(string) (string, error) { return "", errors.New("not found") }
			}
			s := New(Options{Root: root, LookPath: lookPath})
			for _, setup := range tc.setup {
				setup(t, s, root)
			}
			got, err := s.ExtraInstalled(tc.app, tc.domain)
			if err != nil || got != tc.want {
				t.Fatalf("ExtraInstalled(%q, %q) = %v, %v; want %v", tc.app, tc.domain, got, err, tc.want)
			}
		})
	}
	if _, err := New(Options{Root: t.TempDir()}).ExtraInstalled("nope", ""); err == nil {
		t.Fatal("an unknown app was accepted")
	}
}
