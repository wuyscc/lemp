package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/templates"
)

var v = map[string]string{
	"DOMAIN":   "example.com",
	"NAMES":    "example.com www.example.com",
	"DOCROOT":  "/var/www/example.com/public",
	"SOCK":     "/run/php/php8.3-fpm.sock",
	"SNIPPETS": "/etc/nginx/conf.d/snippets",
	"PMA":      "",

	"ACCESSLOG": "/var/log/nginx/example.com.access.log",
	"ERRORLOG":  "/var/log/nginx/example.com.error.log",
	"CUSTOM":    "",
}

func with(base map[string]string, kv map[string]string) map[string]string {
	m := map[string]string{}
	for k, val := range base {
		m[k] = val
	}
	for k, val := range kv {
		m[k] = val
	}
	return m
}

func tpl(name string) string { return filepath.Join("..", "..", "..", "templates", name) }

func TestGolden(t *testing.T) {
	cases := []struct {
		golden, tpl string
		vars        map[string]string
	}{
		{"vhost-php.conf", "vhost-php.conf", v},
		{"vhost-static.conf", "vhost-static.conf", v},
		{"vhost-wordpress.conf", "vhost-wordpress.conf", v},
		{"vhost-laravel.conf", "vhost-laravel.conf", v},
		{"vhost-php-pma.conf", "vhost-php.conf", with(v, map[string]string{"PMA": "    include /etc/nginx/conf.d/snippets/pma.conf;"})},
		{"pma.conf", "pma.conf", map[string]string{"SOCK": "/var/opt/remi/php83/run/php-fpm/www.sock", "HTPASSWD": "/etc/nginx/.htpasswd-pma"}},
	}
	for _, c := range cases {
		t.Run(c.golden, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", c.golden))
			if err != nil {
				t.Fatal(err)
			}
			gotFile, err := File(tpl(c.tpl), c.vars)
			if err != nil {
				t.Fatal(err)
			}
			if gotFile != string(want) {
				t.Errorf("File mismatch for %s\n got: %q\nwant: %q", c.golden, gotFile, want)
			}
			gotFS, err := FS(templates.FS, c.tpl, c.vars)
			if err != nil {
				t.Fatal(err)
			}
			if gotFS != string(want) {
				t.Errorf("FS mismatch for %s\n got: %q\nwant: %q", c.golden, gotFS, want)
			}
		})
	}
}

func TestGoldenPanelFS(t *testing.T) {
	cases := []struct {
		golden, tpl string
		vars        map[string]string
	}{
		{
			"meow-panel.service",
			"panel/meow-panel.service",
			map[string]string{"BIN": "/opt/meow-lemp/panel/meow-panel"},
		},
		{
			"meow-helper.service",
			"panel/meow-helper.service",
			map[string]string{"BIN": "/opt/meow-lemp/panel/meow-panel"},
		},
		{
			"panel-vhost.conf",
			"panel/panel-vhost.conf",
			map[string]string{
				"DOMAIN":     "panel.example.com",
				"HSTS_BLOCK": `    add_header Strict-Transport-Security "max-age=31536000" always;`,
				"HTTP_GATE":  `        if ($scheme = http) { return 503; }`,
				"AUTH_BLOCK": "    auth_basic \"meow-lemp panel\";\n    auth_basic_user_file /etc/nginx/.htpasswd-panel;",
			},
		},
	}
	for _, c := range cases {
		t.Run(c.golden, func(t *testing.T) {
			got, err := FS(templates.FS, c.tpl, c.vars)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", c.golden))
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Errorf("mismatch for %s\n got: %q\nwant: %q", c.golden, got, want)
			}
		})
	}
}

func TestSpecialCharacters(t *testing.T) {
	got, err := File(tpl("pma.conf"), map[string]string{"SOCK": `/a&b\c`, "HTPASSWD": "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `unix:/a&b\c;`) {
		t.Errorf("special characters mangled: %q", got)
	}
}

func TestUnsetVariable(t *testing.T) {
	_, err := File(tpl("pma.conf"), nil)
	if err == nil || !strings.Contains(err.Error(), "template has an unset variable: @") {
		t.Fatalf("err = %v", err)
	}
	_, err = Render("a @FOO@ @BAR@", map[string]string{"BAR": "x"})
	if err == nil || err.Error() != "template has an unset variable: @FOO@" {
		t.Fatalf("err = %v", err)
	}
}

func TestRenderLiteralValues(t *testing.T) {
	got, err := Render("@A@-@A@", map[string]string{"A": "x"})
	if err != nil || got != "x-x" {
		t.Fatalf("got %q, %v", got, err)
	}
	// Values are never rescanned. Bash substitutes sequentially and would expand
	// @OTHER@ if OTHER came later; Go is stricter and deterministic: the
	// leftover check rejects it.
	if _, err := Render("@A@", map[string]string{"A": "@B@"}); err == nil {
		t.Fatal("value containing a placeholder was accepted")
	}
}
