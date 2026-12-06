package php

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
)

const (
	userIni = "etc/php/8.3/fpm/conf.d/99-meow-user.ini"
	snip    = "etc/nginx/conf.d/snippets/meow-php.conf"
	hdr     = "; managed by meow: 'meow php set' edits this file; it loads after the tuned ini\n"
)

func TestValid(t *testing.T) {
	cases := []struct {
		k, v string
		ok   bool
	}{
		{"memory_limit", "512M", true}, {"memory_limit", "512", false}, {"memory_limit", "5x", false}, {"memory_limit", "5m", false},
		{"upload_max_filesize", "64K", true}, {"post_max_size", "1G", true}, {"post_max_size", "M", false}, {"post_max_size", "72M\n", false},
		{"max_execution_time", "300", true}, {"max_execution_time", "abc", false}, {"max_input_time", "", false},
		{"max_input_vars", "5000", true}, {"max_file_uploads", "20", true}, {"session.gc_maxlifetime", "1440", true}, {"session.gc_maxlifetime", "-1", false},
		{"display_errors", "On", true}, {"display_errors", "Off", true}, {"display_errors", "yes", false}, {"opcache.enable", "on", false}, {"opcache.enable", "Off", true},
		{"date.timezone", "Europe/Berlin", true}, {"date.timezone", "UTC", true}, {"date.timezone", "America/Port-au-Prince", true}, {"date.timezone", "America/Port au", false}, {"date.timezone", "Etc/GMT+5", true},
		{"date.timezone", "x;y", false}, {"date.timezone", "Europe/", false}, {"date.timezone", "", false},
		{"error_reporting", "32767", true}, {"error_reporting", "E_ALL", true}, {"error_reporting", "E_ALL & ~E_DEPRECATED", true},
		{"error_reporting", "E_ALL|E_STRICT", true}, {"error_reporting", "E_ALL ^ ~E_NOTICE", true}, {"error_reporting", `E_ALL \ E_X`, false},
		{"error_reporting", "E_ALL &", false}, {"error_reporting", "e_all", false}, {"error_reporting", "E_ALL & ~", false},
		{"disable_functions", "exec", false}, {"", "1", false},
	}
	for _, c := range cases {
		if got := Valid(c.k, c.v); got != c.ok {
			t.Errorf("Valid(%q,%q)=%v want %v", c.k, c.v, got, c.ok)
		}
	}
	eq(t, "keys", len(CfgKeys), 12)
	eq(t, "first/last", CfgKeys[0]+" "+CfgKeys[11], "upload_max_filesize opcache.enable")
}

func setCfg(t *testing.T, e *env, ver string, kv map[string]string) error {
	t.Helper()
	return e.cfg.Set(context.Background(), ver, kv)
}

func TestSetRejectsBeforeTouching(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	for name, kv := range map[string]map[string]string{
		"unknown key":     {"disable_functions": "exec"},
		"size needs unit": {"memory_limit": "512"},
		"size junk":       {"memory_limit": "5x"},
		"int text":        {"max_execution_time": "abc"},
		"bool":            {"display_errors": "yes"},
		"one bad of two":  {"memory_limit": "512M", "max_input_time": "x"},
		"timezone":        {"date.timezone": "x;y"},
		"empty":           {},
	} {
		if err := setCfg(t, e, "8.3", kv); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if err := setCfg(t, e, "8.x", map[string]string{"memory_limit": "1G"}); err == nil || err.Error() != "Bad PHP version: 8.x (expected like 8.3)" {
		t.Errorf("bad version: %v", err)
	}
	eq(t, "no user file", e.exists(userIni), false)
	eq(t, "no snippet", e.exists(snip), false)
	eq(t, "no commands", e.f.Lines(), []string{})
	err := setCfg(t, e, "8.3", map[string]string{"memory_limit": "512M", "max_input_time": "x"})
	eq(t, "message", err.Error(), "Invalid value for max_input_time: 'x'")
	err = setCfg(t, e, "8.3", map[string]string{"nope": "1"})
	eq(t, "unknown msg", strings.HasPrefix(err.Error(), "Unsupported key: nope. Keys: upload_max_filesize post_max_size"), true)
}

func TestSetUnrelatedKeys(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	must(t, setCfg(t, e, "8.3", map[string]string{"memory_limit": "512M", "max_input_vars": "5000"}))
	eq(t, "user file", e.read(t, userIni), hdr+"max_input_vars = 5000\nmemory_limit = 512M\n")
	eq(t, "fpm reloaded only", e.f.Lines(), []string{"/usr/sbin/php-fpm8.3 -t", "/usr/sbin/php-fpm8.3 -t", "systemctl reload php8.3-fpm"})
	eq(t, "no snippet for unrelated keys", e.exists(snip), false)

	before := e.read(t, userIni)
	must(t, setCfg(t, e, "8.3", map[string]string{"memory_limit": "512M", "max_input_vars": "5000"}))
	eq(t, "idempotent", e.read(t, userIni), before)
	must(t, setCfg(t, e, "8.3", map[string]string{"memory_limit": "1G"}))
	eq(t, "replaced in place", e.read(t, userIni), hdr+"max_input_vars = 5000\nmemory_limit = 1G\n")

	must(t, setCfg(t, e, "8.3", map[string]string{"display_errors": "On", "date.timezone": "Europe/Berlin", "opcache.enable": "Off"}))
	eq(t, "timezone written", strings.Contains(e.read(t, userIni), "\ndate.timezone = Europe/Berlin\n"), true)
}

func TestSetNginxFollowsLimits(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	must(t, setCfg(t, e, "8.3", map[string]string{"post_max_size": "200M", "upload_max_filesize": "190M", "max_execution_time": "300"}))
	eq(t, "snippet bytes", e.read(t, snip), "# managed by meow: follows 'meow php set' (post_max_size, max_execution_time); included by the site vhosts\nclient_max_body_size 200M;\nfastcgi_read_timeout 300s;\n")
	eq(t, "lines", e.f.Lines(), []string{
		"/usr/sbin/php-fpm8.3 -t", "nginx -t", "/usr/sbin/php-fpm8.3 -t", "systemctl reload nginx", "systemctl reload php8.3-fpm"})
	eq(t, "user file", e.read(t, userIni), hdr+"upload_max_filesize = 190M\npost_max_size = 200M\nmax_execution_time = 300\n")
}

func TestSetSecondVersionOnly(t *testing.T) {
	e := newEnv(t, false)
	must(t, setCfg(t, e, "8.2", map[string]string{"memory_limit": "128M"}))
	eq(t, "reloaded 8.2 only", e.f.Lines(), []string{"/usr/sbin/php-fpm8.2 -t", "/usr/sbin/php-fpm8.2 -t", "systemctl reload php8.2-fpm"})
	eq(t, "own file", e.exists("etc/php/8.2/fpm/conf.d/99-meow-user.ini"), true)
	eq(t, "8.3 untouched", e.exists(userIni), false)
}

var errFpm = errors.New("exit 1")

func TestSetFpmFailureRollsBack(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	must(t, setCfg(t, e, "8.3", map[string]string{"post_max_size": "200M", "memory_limit": "1G"}))
	u0, s0 := e.read(t, userIni), e.read(t, snip)
	e.f.On("/usr/sbin/php-fpm8.3 -t", sys.Result{}, errFpm)
	n := len(e.f.Lines())
	err := setCfg(t, e, "8.3", map[string]string{"memory_limit": "2G", "post_max_size": "300M"})
	if err == nil || !errors.Is(err, errFpm) || !strings.Contains(err.Error(), "PHP-FPM 8.3 rejected the new configuration; the change was rolled back") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "user ini restored", e.read(t, userIni), u0)
	eq(t, "snippet restored", e.read(t, snip), s0)
	eq(t, "only the check ran", e.f.Lines()[n:], []string{"/usr/sbin/php-fpm8.3 -t"})
}

func TestSetFpmFailureOnFirstUseRemovesFiles(t *testing.T) {
	e := newEnv(t, false)
	e.f.On("/usr/sbin/php-fpm8.3 -t", sys.Result{}, errors.New("exit 1"))
	if err := setCfg(t, e, "8.3", map[string]string{"memory_limit": "2G"}); err == nil {
		t.Fatal("want error")
	}
	eq(t, "user file removed", e.exists(userIni), false)
}

func TestSetNginxFailureRollsBack(t *testing.T) {
	e := newEnv(t, false)
	must(t, setCfg(t, e, "8.3", map[string]string{"post_max_size": "200M", "memory_limit": "1G"}))
	u0, s0 := e.read(t, userIni), e.read(t, snip)
	e.f.On("nginx -t", sys.Result{}, errors.New("exit 1"))
	err := setCfg(t, e, "8.3", map[string]string{"post_max_size": "300M", "memory_limit": "2G"})
	if err == nil || !strings.Contains(err.Error(), "nginx rejected") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "snippet restored", e.read(t, snip), s0)
	eq(t, "user ini restored too", e.read(t, userIni), u0)
}

func TestSetNginxFailureFirstUseRemovesSnippet(t *testing.T) {
	e := newEnv(t, false)
	e.f.On("nginx -t", sys.Result{}, errors.New("exit 1"))
	if err := setCfg(t, e, "8.3", map[string]string{"post_max_size": "100M"}); err == nil {
		t.Fatal("want error")
	}
	eq(t, "snippet gone", e.exists(snip), false)
	eq(t, "user gone", e.exists(userIni), false)
}

func TestSetCancelled(t *testing.T) {
	e := newEnv(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.cfg.Set(ctx, "8.3", map[string]string{"memory_limit": "1G"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	eq(t, "nothing written", e.exists(userIni), false)
}

func TestShow(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	must(t, setCfg(t, e, "8.3", map[string]string{"memory_limit": "1G"}))
	kv := e.cfg.Show("8.3")
	eq(t, "all keys", len(kv), 12)
	eq(t, "first", kv[0], KV{"upload_max_filesize", "64M"})
	eq(t, "user value", kv[5], KV{"memory_limit", "1G"})
	eq(t, "install default", kv[3], KV{"max_input_time", "60"})
	eq(t, "unset", kv[4], KV{"max_input_vars", "(PHP default)"})
	eq(t, "last", kv[11], KV{"opcache.enable", "(PHP default)"})
}

func TestWriteSnippetDefaultsAndZeroLayout(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.cfg.WriteSnippet("8.3"))
	eq(t, "default snippet", strings.Contains(e.read(t, snip), "client_max_body_size 72M;\nfastcgi_read_timeout 60s;\n"), true)
	eq(t, "snippet follows Layout as given", e.cfg.Snippet(), e.path("etc/nginx/conf.d/snippets/meow-php.conf"))
	c := e.cfg
	c.Layout = nginx.Layout{}
	eq(t, "zero layout is /etc/nginx, no Root", c.Snippet(), "/etc/nginx/conf.d/snippets/meow-php.conf")
	st, _ := os.Stat(e.path(snip))
	eq(t, "mode", st.Mode().Perm(), os.FileMode(0o644))
}

func TestSetUnknownKeysDeterministic(t *testing.T) {
	e := newEnv(t, false)
	for i := 0; i < 20; i++ {
		err := setCfg(t, e, "8.3", map[string]string{"zeta": "1", "alpha": "2", "memory_limit": "1G"})
		if err == nil || !strings.HasPrefix(err.Error(), "Unsupported key: alpha. Keys: ") {
			t.Fatalf("err = %v", err)
		}
	}
	eq(t, "nothing written", e.exists(userIni), false)
}

func TestEnsureSnippet(t *testing.T) {
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	must(t, setCfg(t, e, "8.3", map[string]string{"post_max_size": "200M"}))
	if err := os.Remove(e.path(snip)); err != nil {
		t.Fatal(err)
	}
	must(t, e.cfg.EnsureSnippet("8.3"))
	eq(t, "default snippet created", strings.Contains(e.read(t, snip), "client_max_body_size 200M;"), true)

	// Does not overwrite an existing snippet
	e.write(t, snip, "# custom\n", 0o644)
	must(t, e.cfg.EnsureSnippet("8.3"))
	eq(t, "existing snippet kept", e.read(t, snip), "# custom\n")
}

func TestUpgradePreSnippetSetupsAndRollback(t *testing.T) {
	const (
		oldVhost    = "etc/nginx/conf.d/old.example.com.conf"
		staticVhost = "etc/nginx/conf.d/st.example.com.conf"
		panelVhost  = "etc/nginx/conf.d/pn.example.com.conf"
		pmaSnip     = "etc/nginx/conf.d/snippets/pma.conf"
	)
	oldBody := "# meow-lemp: type=php php=8.3\nserver {\n    server_name old.example.com;\n    error_log /x;\n    client_max_body_size 64m;\n    location ~ \\.php$ {\n        fastcgi_read_timeout 60s;\n    }\n}\n"
	staticBody := "# meow-lemp: type=static php=8.3\nserver {\n    server_name st.example.com;\n}\n"
	panelBody := "# meow-lemp: type=panel php=-\nserver {\n    server_name pn.example.com;\n}\n"
	pmaBody := "location /pma {\n    fastcgi_read_timeout 60s;\n}\n"

	setupOld := func(e *env) {
		_ = os.Remove(e.path(snip))
		e.write(t, oldVhost, oldBody, 0o644)
		e.write(t, staticVhost, staticBody, 0o644)
		e.write(t, panelVhost, panelBody, 0o644)
		e.write(t, pmaSnip, pmaBody, 0o644)
	}

	// 1. Rollback when nginx -t fails
	e := newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	setupOld(e)
	e.f.On("nginx -t", sys.Result{}, errors.New("exit 1"))
	if err := setCfg(t, e, "8.3", map[string]string{"post_max_size": "100M"}); err == nil {
		t.Fatal("expected error when nginx -t fails")
	}
	eq(t, "rollback: old vhost restored", e.read(t, oldVhost), oldBody)
	eq(t, "rollback: pma snippet restored", e.read(t, pmaSnip), pmaBody)
	eq(t, "rollback: new snippet removed", e.exists(snip), false)

	// 2. Unrelated key leaves nginx alone, then post_max_size upgrades
	e = newEnv(t, false)
	must(t, e.ini.WriteInstall("8.3"))
	setupOld(e)
	must(t, setCfg(t, e, "8.3", map[string]string{"memory_limit": "256M"}))
	eq(t, "memory_limit leaves old vhost untouched", e.read(t, oldVhost), oldBody)
	eq(t, "memory_limit leaves pma untouched", e.read(t, pmaSnip), pmaBody)
	eq(t, "memory_limit creates no snippet", e.exists(snip), false)

	nBefore := len(e.f.Lines())
	must(t, setCfg(t, e, "8.3", map[string]string{"post_max_size": "100M"}))
	gotOld := e.read(t, oldVhost)
	eq(t, "hardcoded client_max_body_size gone", strings.Contains(gotOld, "client_max_body_size"), false)
	eq(t, "hardcoded fastcgi_read_timeout gone", strings.Contains(gotOld, "fastcgi_read_timeout"), false)
	linesOld := strings.Split(gotOld, "\n")
	eq(t, "snippet included after server_name", linesOld[3], "    include "+e.cfg.Snippet()+";")
	eq(t, "pma timeout dropped", strings.Contains(e.read(t, pmaSnip), "fastcgi_read_timeout"), false)
	eq(t, "static vhost untouched", e.read(t, staticVhost), staticBody)
	eq(t, "panel vhost untouched", e.read(t, panelVhost), panelBody)
	nginxReloads := 0
	for _, l := range e.f.Lines()[nBefore:] {
		if l == "systemctl reload nginx" {
			nginxReloads++
		}
	}
	eq(t, "nginx reloaded once", nginxReloads, 1)

	// 3. Idempotent on re-run
	must(t, setCfg(t, e, "8.3", map[string]string{"post_max_size": "110M"}))
	eq(t, "include once", strings.Count(e.read(t, oldVhost), "snippets/meow-php.conf"), 1)
}
