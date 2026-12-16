package server

import (
	"bytes"
	"context"
	"crypto/elliptic"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/panel/auth"
	"meow/internal/panel/backups"
	"meow/internal/panel/certtest"
	"meow/internal/panel/helper"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/monitoring"
	"meow/internal/panel/store"
)

// fakeHelper records calls and, if srv is set, runs them through a real
// helper.Server (temp dirs, no-op executor) so the helper's own validation
// checks every argument the panel sends.
type fakeHelper struct {
	mu    sync.Mutex // guards calls when requests run concurrently
	srv   *helper.Server
	calls []string
	fail  map[string]error                          // by action
	on    func(action string, args any) (any, bool) // if set and ok, its result replaces the call's
	after func(action string) error                 // after the real helper succeeds
}

func (f *fakeHelper) Call(ctx context.Context, action string, args, out any) error {
	f.mu.Lock()
	f.calls = append(f.calls, action)
	f.mu.Unlock()
	if err := f.fail[action]; err != nil {
		return err
	}
	if f.on != nil {
		if v, ok := f.on(action, args); ok {
			raw, _ := json.Marshal(v)
			if out == nil {
				return nil
			}
			return json.Unmarshal(raw, out)
		}
	}
	if f.srv == nil {
		return nil
	}
	raw, _ := json.Marshal(args)
	r := f.srv.Handle(ctx, rpc.Request{Action: action, Args: raw})
	if r.Error != nil {
		return r.Error
	}
	if f.after != nil {
		if err := f.after(action); err != nil {
			return err
		}
	}
	if out != nil {
		return json.Unmarshal(r.Data, out)
	}
	return nil
}

type siteEnv struct {
	app            *fiber.App
	h              *fakeHelper
	tok            string
	nginx, www     string
	pool83, pool82 string
	env            *state.Env
	dbPath         string
	db             *sql.DB
	sealer         *secrets.Sealer
	acme           *certtest.FakeCertbot
	logDir         string
	cronDir        string
	bk             *backups.Backups
	mon            *monitoring.Monitor
	ntf            *monitoring.Notifier
	clock          time.Time // the fake clock behind bk
	users          map[string]int
	dns            map[string]bool // host names that resolve; every other name does not exist
	dnsFail        map[string]bool // host names whose lookup fails without an answer
	dnsHang        bool            // every lookup waits for its context to end
}

func newSiteEnv(t *testing.T) *siteEnv {
	t.Helper()
	base := t.TempDir()
	se := &siteEnv{dns: map[string]bool{}, nginx: filepath.Join(base, "conf.d"), www: filepath.Join(base, "www"),
		pool83: filepath.Join(base, "83", "pool.d"), pool82: filepath.Join(base, "82", "pool.d")}
	ht := filepath.Join(base, "lemp-htpasswd")
	sess := filepath.Join(base, "sessions")
	for _, d := range []string{se.nginx, ht, sess, filepath.Join(base, "certs"), filepath.Join(base, "letsencrypt"), se.www, se.pool83, se.pool82, filepath.Join(base, "83", "conf.d"), filepath.Join(base, "82", "conf.d"), filepath.Join(base, "etc/nginx/conf.d"), filepath.Join(base, "etc/meow-lemp")} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(base, "nginx.conf"), []byte("user "+isolation.WebUser+";\n"), 0o644)
	os.WriteFile(filepath.Join(se.nginx, "00-meow-isolation.conf"), []byte("disable_symlinks if_not_owner;\n"), 0o644)
	opcache := "opcache.validate_permission=1\nopcache.validate_root=1\nopcache.restrict_api=" + isolation.OPcacheAPIDir + "\n"
	os.WriteFile(filepath.Join(base, "83", "conf.d", "99-meow-isolation.ini"), []byte(opcache), 0o644)
	os.WriteFile(filepath.Join(base, "82", "conf.d", "99-meow-isolation.ini"), []byte(opcache), 0o644)
	e, err := state.Load("../../../testdata/env.json")
	if err != nil {
		t.Fatal(err)
	}
	e.WebUser = isolation.WebUser
	e.PHP = []state.PHP{
		{Ver: "8.3", FPMService: "php8.3-fpm", FPMBin: "/x", PoolDir: se.pool83, IniDir: filepath.Join(base, "83", "conf.d"), SockDir: "/run/php"},
		{Ver: "8.2", FPMService: "php8.2-fpm", FPMBin: "/x", PoolDir: se.pool82, IniDir: filepath.Join(base, "82", "conf.d"), SockDir: "/run/php"},
	}
	acme := &certtest.FakeCertbot{LEDir: filepath.Join(base, "letsencrypt")}
	se.acme = acme
	se.logDir = filepath.Join(base, "log")
	os.MkdirAll(se.logDir, 0o755)
	se.cronDir = filepath.Join(base, "cron.d")
	os.MkdirAll(se.cronDir, 0o755)
	users := map[string]int{isolation.WebUser: os.Getuid()}
	se.users = users
	lookup := func(name string) (int, int, error) {
		if uid, ok := users[name]; ok {
			return uid, os.Getgid(), nil
		}
		return 0, 0, errors.New("no such user")
	}
	prov := isolation.Provisioner{
		Runner: &serverAccountRunner{Fake: sys.NewFake(), users: users},
		Root:   base,
		Lookup: lookup,
	}
	srv, err := helper.New(helper.Config{Root: base, StateFile: filepath.Join(base, "etc/meow-lemp/state"), Units: rpc.Units(e), Roots: []string{se.www}, NginxDir: se.nginx, HtpasswdDir: ht,
		CertDir: filepath.Join(base, "certs"), LEDir: filepath.Join(base, "letsencrypt"), LogDir: se.logDir, CronDir: se.cronDir, Logs: []rpc.LogFile{{ID: "nginx-access", Label: "nginx access", Group: "nginx", Path: filepath.Join(se.logDir, "access.log")}}, WebUser: isolation.WebUser, WebUID: os.Getuid(), WebGID: os.Getgid(), PHP: e.PHP, Runner: acme, LookupUser: lookup, Accounts: prov, LookupHost: se.lookupHost})
	if err != nil {
		t.Fatal(err)
	}
	se.dbPath = filepath.Join(base, "t.db")
	db, err := store.Open(se.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := auth.New(db)
	h, _ := auth.HashPassword("secret-password")
	db.Exec(`INSERT INTO users (username, hash, must_change, created_at) VALUES ('bob', ?, 0, 0)`, h)
	se.h = &fakeHelper{srv: srv, fail: map[string]error{}}
	se.clock = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	sealer := &secrets.Sealer{Path: filepath.Join(base, "backup.key")}
	se.db = db
	se.sealer = sealer
	hc := rpc.NewClientWithCaller(se.h)
	se.bk = backups.NewBackups(db, hc, sealer, func() time.Time { return se.clock })
	se.ntf = monitoring.NewNotifier(db, sealer, func() time.Time { return se.clock })
	se.mon = monitoring.NewMonitor(db, hc, e, se.ntf, func() time.Time { return se.clock })
	se.app = New(a, e, db, hc, WithSealer(sealer), WithBackups(se.bk), WithMonitor(se.mon), WithNotifier(se.ntf))
	se.env = e
	se.tok = loginTok(t, se.app)
	return se
}

func (se *siteEnv) lookupHost(ctx context.Context, host string) ([]string, error) {
	if se.dnsHang {
		<-ctx.Done()
		return nil, &net.DNSError{Err: ctx.Err().Error(), Name: host, IsTimeout: true}
	}
	if se.dnsFail[host] {
		return nil, &net.DNSError{Err: "server misbehaving", Name: host, IsTemporary: true}
	}
	if se.dns[host] {
		return []string{"192.0.2.1"}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

func (se *siteEnv) req(t *testing.T, method, url string, body any) (int, map[string]any) {
	t.Helper()
	b := ""
	if body != nil {
		raw, _ := json.Marshal(body)
		b = string(raw)
	}
	se.h.calls = nil
	res, out := do(t, se.app, method, url, b, se.tok, true)
	return res.StatusCode, out
}

func errOf(out map[string]any) (code, msg string, fields map[string]string) {
	e, _ := out["error"].(map[string]any)
	if e == nil {
		return "", "", nil
	}
	fields = map[string]string{}
	fs, _ := e["fields"].([]any)
	for _, f := range fs {
		m := f.(map[string]any)
		fields[m["field"].(string)] = m["message"].(string)
	}
	return e["code"].(string), e["message"].(string), fields
}

func site(domain string) map[string]any {
	return map[string]any{"domain": domain, "php_version": "8.3", "root": "public",
		"redirects":  []map[string]any{{"from": "/old", "to": "https://example.org/new", "code": 301}},
		"basic_auth": map[string]any{"user": "admin", "password": "hunter2hunter2"},
		"pool":       map[string]any{"pm": "dynamic", "max_children": 8},
		"ini":        map[string]any{"memory_limit": 256}}
}

func TestSitesRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/sites"}, {"POST", "/api/v1/sites"}, {"GET", "/api/v1/sites/1"},
		{"PUT", "/api/v1/sites/1"}, {"DELETE", "/api/v1/sites/1"}, {"GET", "/api/v1/php"}, {"PUT", "/api/v1/php/8.3/ini"}} {
		if res, _ := do(t, se.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatal(se.h.calls)
	}
}

func TestSiteCreateShowUpdateDelete(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	if want := []string{rpc.ActionPHPList, rpc.ActionSitePrepareCreation}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	d := out["data"].(map[string]any)
	id := fmt.Sprint(d["id"])
	if d["domain"] != "example.com" || d["status"] != "active" || d["php_version"] != "8.3" || d["root"] != "public" ||
		d["user"] != isolation.DefaultUser("example.com") || d["doc_root"] != fmt.Sprint(d["dir"])+"/public_html/public" || d["basic_auth"].(map[string]any)["user"] != "admin" ||
		d["pool"].(map[string]any)["pm"] != "dynamic" || d["ini"].(map[string]any)["memory_limit"] != 256.0 ||
		len(d["redirects"].([]any)) != 1 || d["created_at"] == "" {
		t.Fatalf("site %v", d)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "$2a$") || strings.Contains(string(raw), "hunter2") {
		t.Fatal("credential leaked in response")
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "example.com.conf")); err != nil {
		t.Fatal("vhost not written")
	}
	if _, err := os.Stat(filepath.Join(se.pool83, "meow-example.com.conf")); err != nil {
		t.Fatal("pool not written")
	}
	htp := filepath.Join(filepath.Dir(se.nginx), "lemp-htpasswd", "example.com")
	hash, _ := os.ReadFile(htp)

	code, out = se.req(t, "GET", "/api/v1/sites/"+id, nil)
	if code != 200 || out["data"].(map[string]any)["domain"] != "example.com" {
		t.Fatalf("show %d %v", code, out)
	}

	// Switch PHP 8.3 -> 8.2, keep the password (omitted).
	upd := site("example.com")
	upd["php_version"] = "8.2"
	upd["basic_auth"] = map[string]any{"user": "admin"}
	code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if code != 200 {
		t.Fatalf("update %d %v", code, out)
	}
	if want := []string{rpc.ActionPHPList, rpc.ActionSiteServing}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if _, err := os.Stat(filepath.Join(se.pool83, "meow-example.com.conf")); err == nil {
		t.Fatal("old pool left behind")
	}
	if now, _ := os.ReadFile(htp); string(now) != string(hash) {
		t.Fatal("password hash not kept")
	}

	upd["domain"] = "other.com"
	if code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd); code != 422 {
		t.Fatalf("domain change %d", code)
	}
	if _, _, f := errOf(out); f["domain"] != "cannot be changed" {
		t.Fatalf("%v", out)
	}

	// Disable: vhost and pool go away, row stays.
	upd["domain"], upd["status"] = "example.com", "disabled"
	if code, _ = se.req(t, "PUT", "/api/v1/sites/"+id, upd); code != 200 {
		t.Fatalf("disable %d", code)
	}
	if want := []string{rpc.ActionPHPList, rpc.ActionSiteServing}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "example.com.conf")); err == nil {
		t.Fatal("vhost left after disable")
	}

	upd["status"] = "active"
	se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if code, _ = se.req(t, "DELETE", "/api/v1/sites/"+id, nil); code != 200 {
		t.Fatalf("delete %d", code)
	}
	if want := []string{rpc.ActionSiteRemove}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if code, _ = se.req(t, "GET", "/api/v1/sites/"+id, nil); code != 404 {
		t.Fatalf("after delete %d", code)
	}
	if _, err := os.Stat(filepath.Join(fmt.Sprint(d["dir"]), "public_html", "public")); err != nil {
		t.Fatal("site files must survive delete")
	}
	for _, u := range []string{"/api/v1/sites/999", "/api/v1/sites/abc"} {
		if code, _ := se.req(t, "GET", u, nil); code != 404 {
			t.Errorf("%s: %d", u, code)
		}
	}
}

func TestSiteValidation(t *testing.T) {
	se := newSiteEnv(t)
	cases := []struct {
		mod   func(map[string]any)
		field string
	}{
		{func(s map[string]any) { s["domain"] = "Example.com" }, "domain"},
		{func(s map[string]any) { s["domain"] = "example.com;\ninclude /etc/passwd" }, "domain"},
		{func(s map[string]any) { s["domain"] = "../etc" }, "domain"},
		{func(s map[string]any) { s["domain"] = "exämple.com" }, "domain"},
		{func(s map[string]any) { s["domain"] = "" }, "domain"},
		{func(s map[string]any) { s["root"] = "../../etc" }, "root"},
		{func(s map[string]any) { s["root"] = "/abs" }, "root"},
		{func(s map[string]any) { s["root"] = "a b" }, "root"},
		{func(s map[string]any) { s["php_version"] = "7.4" }, "php_version"},
		{func(s map[string]any) { s["status"] = "paused" }, "status"},
		{func(s map[string]any) {
			s["redirects"] = []map[string]any{{"from": "/a", "to": "https://x.com/$host", "code": 301}}
		}, "redirects[0].to"},
		{func(s map[string]any) {
			s["redirects"] = []map[string]any{{"from": "/a;\n", "to": "/b", "code": 301}}
		}, "redirects[0].from"},
		{func(s map[string]any) {
			s["redirects"] = []map[string]any{{"from": "/a", "to": "/b", "code": 200}}
		}, "redirects[0].code"},
		{func(s map[string]any) {
			s["redirects"] = []map[string]any{{"from": "/a", "to": "/b", "code": 301}, {"from": "/a", "to": "/c", "code": 301}}
		}, "redirects[1].from"},
		{func(s map[string]any) { s["basic_auth"] = map[string]any{"user": "admin"} }, "basic_auth.password"},
		{func(s map[string]any) { s["basic_auth"] = map[string]any{"user": "a:b", "password": "longenough"} }, "basic_auth.user"},
		{func(s map[string]any) { s["basic_auth"] = map[string]any{"user": "a", "password": "short"} }, "basic_auth.password"},
		{func(s map[string]any) { s["pool"] = map[string]any{"pm": "static\nuser=root", "max_children": 5} }, "pool.pm"},
		{func(s map[string]any) { s["pool"] = map[string]any{"pm": "static", "max_children": 0} }, "pool.max_children"},
		{func(s map[string]any) { s["ini"] = map[string]any{"open_basedir": 1} }, "ini.open_basedir"},
		{func(s map[string]any) { s["ini"] = map[string]any{"memory_limit": 99999} }, "ini.memory_limit"},
	}
	for _, c := range cases {
		s := site("example.com")
		c.mod(s)
		code, out := se.req(t, "POST", "/api/v1/sites", s)
		if _, _, f := errOf(out); code != 422 || f[c.field] == "" {
			t.Errorf("%s: %d %v", c.field, code, out["error"])
		}
	}
	for _, c := range se.h.calls {
		if c != rpc.ActionPHPList {
			t.Fatalf("helper called for invalid input: %v", se.h.calls)
		}
	}

	if code, _ := se.req(t, "POST", "/api/v1/sites", site("example.com")); code != 201 {
		t.Fatal(code)
	}
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if c, _, f := errOf(out); code != 409 || c != "conflict" || f["domain"] == "" || !reflect.DeepEqual(se.h.calls, []string{rpc.ActionPHPList}) {
		t.Fatalf("duplicate: %d %v %v", code, out, se.h.calls)
	}
}

func TestSiteHelperFailureRollsBackAndHidesDetail(t *testing.T) {
	se := newSiteEnv(t)
	se.acme.Inner = func(name string, args []string) ([]byte, error) {
		if name == "nginx" && slices.Contains(args, "-t") {
			return []byte("nginx: [emerg] secret /etc/path detail"), errors.New("test configuration failure")
		}
		return nil, nil
	}
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	c, msg, _ := errOf(out)
	if code != 422 || c != "nginx_test_failed" || strings.Contains(msg, "emerg") || strings.Contains(msg, "/etc") {
		t.Fatalf("%d %v", code, out)
	}
	if want := []string{rpc.ActionPHPList, rpc.ActionSitePrepareCreation}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if _, exists, err := isolation.RegistryAt(filepath.Dir(se.dbPath)).Get("example.com"); err != nil || exists {
		t.Fatalf("site still registered after failed serving: %t (%v)", exists, err)
	}
	if _, err := os.Stat(filepath.Join(se.pool83, "meow-example.com.conf")); err == nil {
		t.Fatal("pool left after failed create")
	}
	if _, out := se.req(t, "GET", "/api/v1/sites", nil); out["meta"].(map[string]any)["total"] != 0.0 {
		t.Fatal("site stored despite helper failure")
	}

	for err, want := range map[error][2]any{
		&rpc.Error{Code: rpc.CodePHPTestFailed, Message: "x"}:    {422, "php_test_failed"},
		&rpc.Error{Code: rpc.CodeInvalidArgs, Message: "x"}:      {422, "helper_rejected"},
		&rpc.Error{Code: rpc.CodeIO, Message: "/etc/x: denied"}:  {502, "helper_failed"},
		errors.New("dial unix /run/lemp/rpc.sock: no such file"): {502, "helper_unavailable"},
	} {
		se.h.fail = map[string]error{rpc.ActionSitePrepareCreation: err}
		code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
		c, msg, _ := errOf(out)
		if code != want[0] || c != want[1] || strings.Contains(msg, "/") {
			t.Errorf("%v: %d %v", err, code, out)
		}
	}
}

func TestSiteUpdateRecordFailureCanRetry(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	if _, err := se.db.Exec(`CREATE TRIGGER reject_site_change BEFORE UPDATE ON sites
		BEGIN SELECT RAISE(ABORT, 'test row failure'); END`); err != nil {
		t.Fatal(err)
	}
	upd := site("example.com")
	upd["php_version"] = "8.2"
	code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if c, _, _ := errOf(out); code != 500 || c != "site_record_pending" {
		t.Fatalf("%d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(se.pool82, "meow-example.com.conf")); err != nil {
		t.Fatal(err)
	}
	if _, err := se.db.Exec(`DROP TRIGGER reject_site_change`); err != nil {
		t.Fatal(err)
	}
	code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if code != 200 || out["data"].(map[string]any)["php_version"] != "8.2" {
		t.Fatalf("retry: %d %v", code, out)
	}
}

func TestSiteLateServingFailureRestoresImportedConfig(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])

	vhost := filepath.Join(se.nginx, "example.com.conf")
	pool := filepath.Join(se.pool83, "meow-example.com.conf")
	oldVhost := []byte("# meow-lemp: type=php php=8.3\n# Custom installer config\nserver { server_name example.com; }\n")
	if err := os.WriteFile(vhost, oldVhost, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := se.db.Exec(`UPDATE sites SET imported = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	oldPool, err := os.ReadFile(pool)
	if err != nil {
		t.Fatal(err)
	}
	// Fail the last reload after the new pool and nginx already reloaded.
	var reloads []string
	se.acme.Inner = func(name string, args []string) ([]byte, error) {
		if name == "systemctl" && len(args) == 3 && args[0] == "reload" {
			reloads = append(reloads, args[2])
			if len(reloads) == 3 && args[2] == "php8.3-fpm" {
				return nil, errors.New("reload failed")
			}
		}
		return nil, nil
	}
	upd := site("example.com")
	upd["php_version"] = "8.2"
	upd["basic_auth"] = map[string]any{"user": "admin"}
	code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if code != 502 {
		t.Fatalf("expected reload failure, got %d %v", code, out)
	}
	if want := []string{"php8.2-fpm", "nginx", "php8.3-fpm", "php8.3-fpm", "nginx", "php8.2-fpm"}; !slices.Equal(reloads, want) {
		t.Fatalf("reload sequence = %v, want %v", reloads, want)
	}
	if got, err := os.ReadFile(vhost); err != nil || !bytes.Equal(got, oldVhost) {
		t.Fatalf("vhost did not roll back: %v", err)
	}
	if got, err := os.ReadFile(pool); err != nil || !bytes.Equal(got, oldPool) {
		t.Fatalf("pool did not roll back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(se.pool82, "meow-example.com.conf")); !os.IsNotExist(err) {
		t.Fatalf("new pool was not removed: %v", err)
	}
	// DB row still has php_version 8.3
	_, out = se.req(t, "GET", "/api/v1/sites/"+id, nil)
	if out["data"].(map[string]any)["php_version"] != "8.3" {
		t.Fatalf("php_version changed despite failure: %v", out)
	}
}

func TestSiteListQuery(t *testing.T) {
	se := newSiteEnv(t)
	for i := 0; i < 25; i++ {
		s := map[string]any{"domain": fmt.Sprintf("s%02d.example.com", i), "php_version": "8.3"}
		if i%5 == 0 {
			s["php_version"], s["status"] = "", "disabled"
		}
		if code, out := se.req(t, "POST", "/api/v1/sites", s); code != 201 {
			t.Fatalf("%d %v", code, out)
		}
	}
	se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "a-b.test.org"})
	se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "axb.test.org"})

	domains := func(out map[string]any) []string {
		var ds []string
		for _, s := range out["data"].([]any) {
			ds = append(ds, s.(map[string]any)["domain"].(string))
		}
		return ds
	}
	meta := func(out map[string]any) [4]float64 {
		m := out["meta"].(map[string]any)
		return [4]float64{m["page"].(float64), m["per_page"].(float64), m["total"].(float64), m["total_pages"].(float64)}
	}

	_, out := se.req(t, "GET", "/api/v1/sites?page=2&per_page=10&q=example", nil)
	if ds := domains(out); meta(out) != [4]float64{2, 10, 25, 3} || len(ds) != 10 || ds[0] != "s10.example.com" {
		t.Fatalf("%v %v", meta(out), ds)
	}
	_, out = se.req(t, "GET", "/api/v1/sites?sort=-domain&per_page=1", nil)
	if ds := domains(out); ds[0] != "s24.example.com" {
		t.Fatalf("%v", ds)
	}
	_, out = se.req(t, "GET", "/api/v1/sites?filter[status]=disabled", nil)
	if meta(out)[2] != 5 {
		t.Fatalf("status filter %v", meta(out))
	}
	_, out = se.req(t, "GET", "/api/v1/sites?filter[php]=none&q=example", nil)
	if meta(out)[2] != 5 {
		t.Fatalf("php filter %v", meta(out))
	}
	_, out = se.req(t, "GET", "/api/v1/sites?filter[php]=8.3", nil)
	if meta(out)[2] != 20 {
		t.Fatalf("php filter %v", meta(out))
	}
	// LIKE wildcards in q are literal
	_, out = se.req(t, "GET", "/api/v1/sites?q=a-b", nil)
	if ds := domains(out); len(ds) != 1 || ds[0] != "a-b.test.org" {
		t.Fatalf("%v", ds)
	}
	_, out = se.req(t, "GET", "/api/v1/sites?q=a_b", nil)
	if len(out["data"].([]any)) != 0 {
		t.Fatalf("_ treated as wildcard: %v", domains(out))
	}
	_, out = se.req(t, "GET", "/api/v1/sites?q=%25", nil)
	if len(out["data"].([]any)) != 0 {
		t.Fatalf("%% treated as wildcard")
	}
	for _, u := range []string{"?sort=auth_hash", "?sort=domain;drop", "?per_page=0", "?page=-1"} {
		if code, _ := se.req(t, "GET", "/api/v1/sites"+u, nil); code != 422 {
			t.Errorf("%s: %d", u, code)
		}
	}
}

func TestPHPEndpoints(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/php", nil)
	d := out["data"].(map[string]any)
	vers := d["versions"].([]any)
	if code != 200 || len(vers) != 2 || vers[0].(map[string]any)["version"] != "8.3" ||
		d["ini_limits"].(map[string]any)["memory_limit"].(map[string]any)["max"] != 4096.0 ||
		d["pool_limits"].(map[string]any)["max_children"].(map[string]any)["max"] != 200.0 {
		t.Fatalf("%d %v", code, out)
	}

	var readScopes []rpc.PHPListArgs
	se.h.on = func(action string, args any) (any, bool) {
		if action != rpc.ActionPHPList {
			return nil, false
		}
		scope := args.(rpc.PHPListArgs)
		readScopes = append(readScopes, scope)
		if scope.Version != "8.2" {
			return nil, false
		}
		return rpc.PHPListResult{Versions: []rpc.PHPVersionInfo{
			{Version: "8.2", FPMService: "php8.2-fpm", CurrentIni: map[string]string{"memory_limit": "512M"}},
		}}, true
	}
	code, out = se.req(t, "PUT", "/api/v1/php/8.2/ini", map[string]any{"ini": map[string]any{"memory_limit": 512, "max_input_vars": 3000}})
	if code != 200 || out["data"].(map[string]any)["ini"].(map[string]any)["memory_limit"] != 512.0 ||
		out["data"].(map[string]any)["current_ini"].(map[string]any)["memory_limit"] != "512M" ||
		!reflect.DeepEqual(readScopes, []rpc.PHPListArgs{{InventoryOnly: true}, {Version: "8.2"}}) ||
		!reflect.DeepEqual(se.h.calls, []string{rpc.ActionPHPList, rpc.ActionPHPWriteIni, rpc.ActionPHPList}) {
		t.Fatalf("%d %v %v", code, out, se.h.calls)
	}
	se.h.on = nil
	_, out = se.req(t, "GET", "/api/v1/php", nil)
	if v := out["data"].(map[string]any)["versions"].([]any)[1].(map[string]any); v["ini"].(map[string]any)["max_input_vars"] != 3000.0 {
		t.Fatalf("%v", v)
	}

	for body, field := range map[string]string{
		`{"ini":{"auto_prepend_file":1}}`: "ini.auto_prepend_file",
		`{"ini":{"post_max_size":0}}`:     "ini.post_max_size",
	} {
		res, out := do(t, se.app, "PUT", "/api/v1/php/8.3/ini", body, se.tok, true)
		if _, _, f := errOf(out); res.StatusCode != 422 || f[field] == "" {
			t.Errorf("%s: %d %v", body, res.StatusCode, out)
		}
	}
	for _, v := range []string{"7.4", "..", "8.3;x"} {
		if code, _ := se.req(t, "PUT", "/api/v1/php/"+v+"/ini", map[string]any{"ini": map[string]any{}}); code != 404 {
			t.Errorf("%s: %d", v, code)
		}
	}
}

func TestPHPExtEndpoints(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionPHPExtList:
			return rpc.PHPExtListResult{Extensions: []string{"Core", "redis"}}, true
		case rpc.ActionPHPExtAdd, rpc.ActionPHPExtRemove:
			return rpc.ToolRunResult{Job: "job-1"}, true
		}
		return nil, false
	}

	// List extensions.
	code, out := se.req(t, "GET", "/api/v1/php/8.3/extensions", nil)
	if code != 200 {
		t.Fatalf("GET extensions: %d %v", code, out)
	}
	exts := out["data"].(map[string]any)["extensions"].([]any)
	if len(exts) != 2 || exts[0] != "Core" || exts[1] != "redis" {
		t.Fatalf("unexpected extensions: %v", exts)
	}

	// Add extensions (202 async job).
	se.h.calls = nil
	code, out = se.req(t, "POST", "/api/v1/php/8.3/extensions", map[string]any{"extensions": []string{"redis", "imagick"}})
	if code != 202 || !reflect.DeepEqual(se.h.calls, []string{rpc.ActionPHPList, rpc.ActionPHPExtAdd}) {
		t.Fatalf("POST extensions: %d %v calls=%v", code, out, se.h.calls)
	}

	// Delete extension (202 async job).
	se.h.calls = nil
	code, out = se.req(t, "DELETE", "/api/v1/php/8.3/extensions/redis", nil)
	if code != 202 || !reflect.DeepEqual(se.h.calls, []string{rpc.ActionPHPList, rpc.ActionPHPExtRemove}) {
		t.Fatalf("DELETE extension: %d %v calls=%v", code, out, se.h.calls)
	}

	// Uninstalled PHP version -> 404.
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/v1/php/7.4/extensions", nil},
		{"POST", "/api/v1/php/7.4/extensions", map[string]any{"extensions": []string{"redis"}}},
		{"DELETE", "/api/v1/php/7.4/extensions/redis", nil},
	} {
		if c, _ := se.req(t, tc.method, tc.path, tc.body); c != 404 {
			t.Errorf("%s %s: got %d, want 404", tc.method, tc.path, c)
		}
	}

	// Invalid extension names -> 422.
	for _, body := range []any{
		map[string]any{"extensions": []string{}},
		map[string]any{"extensions": []string{"Redis"}},
		map[string]any{"extensions": []string{"redis;rm"}},
	} {
		if c, _ := se.req(t, "POST", "/api/v1/php/8.3/extensions", body); c != 422 {
			t.Errorf("POST %v: got %d, want 422", body, c)
		}
	}
	if c, _ := se.req(t, "DELETE", "/api/v1/php/8.3/extensions/BadExt", nil); c != 422 {
		t.Errorf("DELETE BadExt: got %d, want 422", c)
	}
}

func TestPHPRemovedAtRuntime(t *testing.T) {
	se := newSiteEnv(t)
	// Startup se.env.PHP has both 8.3 and 8.2, but live helper reports only 8.3 (active).
	live := []rpc.PHPVersionInfo{
		{Version: "8.3", FPMService: "php8.3-fpm", Active: true, Default: true},
	}
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionPHPList {
			return rpc.PHPListResult{Versions: live, Available: []string{"8.2"}}, true
		}
		return nil, false
	}

	// hasPHP must reject 8.2 even though it is in startup s.env.PHP.
	s82 := site("removed.example.com")
	s82["php_version"] = "8.2"
	code, out := se.req(t, "POST", "/api/v1/sites", s82)
	if _, _, f := errOf(out); code != 422 || f["php_version"] == "" {
		t.Fatalf("expected 422 for removed PHP 8.2, got %d %v", code, out)
	}

	// phpVersion must return 404 for removed 8.2.
	if code, out := se.req(t, "PUT", "/api/v1/php/8.2/ini", map[string]any{"ini": map[string]any{}}); code != 404 {
		t.Fatalf("expected 404 for removed PHP 8.2 ini, got %d %v", code, out)
	}

	// phpVersion must return live Active: true for 8.3 rather than stale Active: false.
	code, out = se.req(t, "PUT", "/api/v1/php/8.3/ini", map[string]any{"ini": map[string]any{"memory_limit": 256}})
	if code != 200 || out["data"].(map[string]any)["active"] != true {
		t.Fatalf("expected 200 with active=true for 8.3, got %d %v", code, out)
	}

	// Services catalogue must not include removed php8.2-fpm.
	liveState := state.Store{Root: filepath.Dir(se.www)}
	if err := liveState.WriteEnv(state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "www-data", PHP: se.env.PHP[:1],
	}); err != nil {
		t.Fatal(err)
	}
	code, out = se.req(t, "GET", "/api/v1/services", nil)
	if code != 200 {
		t.Fatalf("services: %d %v", code, out)
	}
	for _, r := range rowsOf(out) {
		if r["unit"] == "php8.2-fpm" {
			t.Fatalf("removed php8.2-fpm still in services: %v", out)
		}
	}

	// Even when all PHPs are removed at runtime, livePHPs must not fall back to stale s.env.PHP.
	live = []rpc.PHPVersionInfo{}
	if code, out := se.req(t, "POST", "/api/v1/sites", site("allgone.example.com")); code != 422 {
		t.Fatalf("expected 422 when all PHPs removed, got %d %v", code, out)
	}
	if code, out := se.req(t, "PUT", "/api/v1/php/8.3/ini", map[string]any{"ini": map[string]any{}}); code != 404 {
		t.Fatalf("expected 404 when all PHPs removed, got %d %v", code, out)
	}
}

func TestSiteCreateSendsOneKeyedPreparation(t *testing.T) {
	se := newSiteEnv(t)
	se.h.srv = nil
	var request rpc.SitePrepareCreationArgs
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionPHPList:
			return rpc.PHPListResult{Versions: []rpc.PHPVersionInfo{{Version: "8.3"}}}, true
		case rpc.ActionSitePrepareCreation:
			request = args.(rpc.SitePrepareCreationArgs)
			return rpc.SitePrepareCreationResult{SiteInfo: rpc.SiteInfo{Domain: request.Domain, User: "s_shop_test", Dir: "/meow/" + request.Domain}}, true
		}
		return nil, false
	}

	code, body := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "shop.test", "php_version": "8.3"})
	if code != 201 {
		t.Fatalf("create %d %v", code, body)
	}
	if want := []string{rpc.ActionPHPList, rpc.ActionSitePrepareCreation}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls = %v, want %v", se.h.calls, want)
	}
	if request.Serving == nil || request.Serving.Vhost.Domain != "shop.test" ||
		request.Serving.Pool.PHP != "8.3" || !isolation.ValidCreationKey(request.CreationKey) {
		t.Fatalf("invalid host preparation: %+v", request)
	}
	data := body["data"].(map[string]any)
	if data["user"] != "s_shop_test" || data["dir"] != "/meow/shop.test" {
		t.Fatalf("site data = %v", data)
	}
}

func TestSiteDeleteCallsSiteRemoveForDisabledAndImported(t *testing.T) {
	se := newSiteEnv(t)
	se.h.srv = nil
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionPHPList:
			return rpc.PHPListResult{Versions: []rpc.PHPVersionInfo{{Version: "8.3"}}}, true
		case rpc.ActionSitePrepareCreation:
			a := args.(rpc.SitePrepareCreationArgs)
			return rpc.SitePrepareCreationResult{SiteInfo: rpc.SiteInfo{Domain: a.Domain, User: "s_dis_test", Dir: "/meow/" + a.Domain}}, true
		}
		return nil, false
	}

	code, body := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "dis.test", "status": "disabled"})
	if code != 201 {
		t.Fatalf("create disabled %d %v", code, body)
	}
	id := body["data"].(map[string]any)["id"]
	se.h.calls = nil
	code, _ = se.req(t, "DELETE", fmt.Sprintf("/api/v1/sites/%v", id), nil)
	if code != 200 {
		t.Fatalf("delete disabled %d", code)
	}
	if len(se.h.calls) == 0 || se.h.calls[len(se.h.calls)-1] != rpc.ActionSiteRemove {
		t.Fatalf("expected delete disabled to end with site.remove, calls = %v", se.h.calls)
	}

	// Imported site also ends with site.remove.
	res, err := se.db.Exec(`INSERT INTO sites (domain, status, php_version, root, redirects, auth_user, auth_hash, pm, max_children, ini, ssl, imported, monitor, monitor_path, snippets, created_at, updated_at)
		VALUES ('imp.test', 'active', '8.3', '', '[]', '', '', 'ondemand', 5, '{}', 0, 1, 0, '/', '[]', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	impID, _ := res.LastInsertId()
	se.h.calls = nil
	code, _ = se.req(t, "DELETE", fmt.Sprintf("/api/v1/sites/%d", impID), nil)
	if code != 200 {
		t.Fatalf("delete imported %d", code)
	}
	if len(se.h.calls) == 0 || se.h.calls[len(se.h.calls)-1] != rpc.ActionSiteRemove {
		t.Fatalf("expected delete imported to end with site.remove, calls = %v", se.h.calls)
	}
}

func TestSiteCreateHelperFieldErrors(t *testing.T) {
	se := newSiteEnv(t)
	se.h.srv = nil
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionPHPList {
			return rpc.PHPListResult{Versions: []rpc.PHPVersionInfo{{Version: "8.3"}}}, true
		}
		return nil, false
	}

	se.h.fail[rpc.ActionSitePrepareCreation] = &rpc.Error{Code: rpc.CodeSiteFilesExist, Field: "domain", Message: "not empty"}
	code, body := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "files.test"})
	if code != 422 {
		t.Fatalf("expected 422, got %d %v", code, body)
	}
	fields := body["error"].(map[string]any)["fields"].([]any)
	if fields[0].(map[string]any)["field"] != "domain" {
		t.Fatalf("expected domain field error, got %v", fields)
	}

	se.h.fail[rpc.ActionSitePrepareCreation] = &rpc.Error{Code: rpc.CodeUserTaken, Field: "user", Message: "taken"}
	code, body = se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": "taken.test", "user": "shop"})
	if code != 422 {
		t.Fatalf("expected 422, got %d %v", code, body)
	}
	fields = body["error"].(map[string]any)["fields"].([]any)
	if fields[0].(map[string]any)["field"] != "user" {
		t.Fatalf("expected user field error, got %v", fields)
	}
}

type serverAccountRunner struct {
	*sys.Fake
	users map[string]int
}

func (r *serverAccountRunner) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	res, err := r.Fake.Run(ctx, c)
	if err != nil {
		return res, err
	}
	name := ""
	if len(c.Args) > 0 {
		name = c.Args[len(c.Args)-1]
	}
	switch c.Name {
	case "id", "getent":
		if _, ok := r.users[name]; !ok {
			return res, &sys.ExitError{Cmd: c, Code: 1}
		}
	case "useradd":
		r.users[name] = os.Getuid()
	case "userdel":
		delete(r.users, name)
	}
	return res, nil
}

func TestSiteRetirementRetryKeepsOneIdentity(t *testing.T) {
	for _, purge := range []bool{false, true} {
		label := "keep"
		if purge {
			label = "purge"
		}
		t.Run(label, func(t *testing.T) {
			se := newSiteEnv(t)
			const domain = "retire.example.com"
			code, out := se.req(t, "POST", "/api/v1/sites", site(domain))
			if code != 201 {
				t.Fatalf("create: %d %v", code, out)
			}
			row := out["data"].(map[string]any)
			url := fmt.Sprintf("/api/v1/sites/%.0f", row["id"])
			folder := row["dir"].(string)
			outside := filepath.Join(t.TempDir(), "keep")
			if err := os.WriteFile(outside, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, filepath.Join(folder, "public_html", "link")); err != nil {
				t.Fatal(err)
			}
			authFile := filepath.Join(filepath.Dir(se.nginx), "lemp-htpasswd", domain)
			if _, err := os.Stat(authFile); err != nil {
				t.Fatal(err)
			}
			se.h.after = func(action string) error {
				if action == rpc.ActionSiteRemove {
					return io.ErrUnexpectedEOF
				}
				return nil
			}
			removeURL := fmt.Sprintf("%s?delete_files=%t", url, purge)
			if code, _ := se.req(t, "DELETE", removeURL, nil); code != 502 {
				t.Fatalf("lost helper reply: %d", code)
			}
			se.h.after = nil
			_, err := os.Lstat(folder)
			if purge && !errors.Is(err, os.ErrNotExist) || !purge && err != nil {
				t.Fatalf("unexpected folder disposition: %v", err)
			}
			if _, err := os.Stat(authFile); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Basic Auth file remains: %v", err)
			}
			if _, err := os.Stat(filepath.Join(se.pool83, "meow-"+domain+".conf")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("PHP-FPM pool remains: %v", err)
			}
			if _, err := os.Stat(outside); err != nil {
				t.Fatal(err)
			}
			if purge {
				if code, _ := se.req(t, "DELETE", url, nil); code != 409 {
					t.Fatalf("retry without purge: %d", code)
				}
			}
			if code, out := se.req(t, "DELETE", removeURL, nil); code != 200 {
				t.Fatalf("retry: %d %v", code, out)
			}
		})
	}
}

func TestSiteRetirementRejectsRecreatedSite(t *testing.T) {
	for _, purge := range []bool{false, true} {
		label := "keep"
		if purge {
			label = "purge"
		}
		t.Run(label, func(t *testing.T) {
			se := newSiteEnv(t)
			const domain = "recreated.example.com"
			code, out := se.req(t, "POST", "/api/v1/sites", site(domain))
			if code != 201 {
				t.Fatalf("create: %d %v", code, out)
			}
			row := out["data"].(map[string]any)
			reg := isolation.RegistryAt(filepath.Dir(se.www))
			e, ok, err := reg.Get(domain)
			if err != nil || !ok {
				t.Fatalf("read isolated site: %v", err)
			}
			e.ID = "abcd1234"
			if err := reg.Put(e); err != nil {
				t.Fatal(err)
			}
			url := fmt.Sprintf("/api/v1/sites/%.0f?delete_files=%t", row["id"], purge)
			if code, _ := se.req(t, "DELETE", url, nil); code != 409 {
				t.Fatalf("stale panel record: %d", code)
			}
			if _, err := os.Stat(filepath.Join(se.nginx, domain+".conf")); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(row["dir"].(string)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSiteCreateWithDatabase(t *testing.T) {
	se := newSiteEnv(t)
	var request rpc.SitePrepareCreationArgs
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionSiteLinkedDatabase:
			return &rpc.SiteDatabaseRef{Name: request.Database.Name, User: request.Database.User}, true
		case rpc.ActionSitePrepareCreation:
			request = args.(rpc.SitePrepareCreationArgs)
			return rpc.SitePrepareCreationResult{
				SiteInfo: rpc.SiteInfo{Domain: request.Domain, User: "s_test", Dir: "/meow/" + request.Domain},
				Database: &db.Provisioned{Name: request.Database.Name, User: request.Database.User, Pass: "my-fake-password"},
			}, true
		}
		return nil, false
	}
	in := site("database.example.com")
	in["db"], in["db_name"], in["db_user"] = true, "custom_db", "custom_user"
	code, out := se.req(t, "POST", "/api/v1/sites", in)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	row := out["data"].(map[string]any)
	database := row["database"].(map[string]any)
	if database["password"] != "my-fake-password" || database["user"] != "custom_user" ||
		database["name"] != "custom_db" || !isolation.ValidCreationKey(request.CreationKey) {
		t.Fatal("database options or credentials were missing")
	}
	url := fmt.Sprintf("/api/v1/sites/%.0f", row["id"])
	_, out = se.req(t, "GET", url, nil)
	linked, _ := out["data"].(map[string]any)["database"].(map[string]any)
	if linked["name"] != "custom_db" || linked["user"] != "custom_user" {
		t.Fatalf("a subsequent read lacks the database: %v", out["data"])
	}
	if _, ok := linked["password"]; ok {
		t.Fatal("a subsequent read returned the credentials")
	}
}

func TestSiteChooserCanReachBeyondFirstHundred(t *testing.T) {
	se := newSiteEnv(t)
	_, err := se.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<103)
		INSERT INTO sites (domain, status, pm, max_children, created_at, updated_at)
		SELECT printf('site-%03d.example.com', i), 'active', 'ondemand', 5, 0, 0 FROM n`)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query string
		count int
		first string
	}{
		{"page=2&per_page=100&filter[status]=active", 3, "site-101.example.com"},
		{"q=site-103&per_page=100&filter[status]=active", 1, "site-103.example.com"},
	} {
		code, out := se.req(t, "GET", "/api/v1/sites?"+test.query, nil)
		if code != 200 {
			t.Fatalf("list: %d %v", code, out)
		}
		rows := out["data"].([]any)
		if len(rows) != test.count || rows[0].(map[string]any)["domain"] != test.first {
			t.Fatalf("unexpected result for %s: %v", test.query, rows)
		}
	}
}

func TestSiteWWWToggle(t *testing.T) {
	se := newSiteEnv(t)
	domain := "toggle.example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain})
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	path := "/api/v1/sites/" + fmt.Sprint(out["data"].(map[string]any)["id"])
	conf := filepath.Join(se.nginx, domain+".conf")
	www := func(want bool) {
		t.Helper()
		code, out := se.req(t, "GET", path, nil)
		if code != 200 || out["data"].(map[string]any)["www"] != want {
			t.Fatalf("GET www: %d %v, want %v", code, out, want)
		}
		vhost, _ := os.ReadFile(conf)
		if strings.Contains(string(vhost), "www."+domain) != want {
			t.Fatalf("vhost www want %v:\n%s", want, vhost)
		}
	}
	// No www record when the site was created: the site serves the domain only.
	www(false)
	for _, enabled := range []bool{true, false, true} {
		code, out := se.req(t, "PUT", path+"/www", map[string]any{"enabled": enabled})
		if code != 200 || out["data"].(map[string]any)["www"] != enabled {
			t.Fatalf("PUT www=%v: %d %v", enabled, code, out)
		}
		www(enabled)
	}
	// A save that says nothing about www keeps what the vhost serves.
	if code, out := se.req(t, "PUT", path, map[string]any{"domain": domain}); code != 200 {
		t.Fatalf("plain save %d %v", code, out)
	}
	www(true)
	if code, out := se.req(t, "PUT", path+"/www", map[string]any{}); code != 422 {
		t.Fatalf("missing enabled: %d %v", code, out)
	}

	// With HTTPS on a certificate without www, turning www on needs a new certificate.
	if code, out := se.req(t, "PUT", path+"/www", map[string]any{"enabled": false}); code != 200 {
		t.Fatalf("PUT www=false: %d %v", code, out)
	}
	if code, out := se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": domain, "email": "a@example.com"}); code != 201 {
		t.Fatalf("issue %d %v", code, out)
	}
	if code, out := se.req(t, "PUT", path, map[string]any{"domain": domain, "ssl": true}); code != 200 {
		t.Fatalf("enable HTTPS %d %v", code, out)
	}
	code, out = se.req(t, "PUT", path+"/www", map[string]any{"enabled": true})
	if ec, msg, _ := errOf(out); code != 422 || ec != rpc.CodeCertUnusable || !strings.Contains(msg, "new certificate") {
		t.Fatalf("www on over HTTPS: %d %v", code, out)
	}
	www(false)

	// A disabled site has no vhost to change.
	if code, out := se.req(t, "PUT", path, map[string]any{"domain": domain, "status": "disabled"}); code != 200 {
		t.Fatalf("disable %d %v", code, out)
	}
	if code, out := se.req(t, "PUT", path+"/www", map[string]any{"enabled": true}); code != 422 {
		t.Fatalf("disabled site: %d %v", code, out)
	}
}

func TestSiteCreateChoosesWhetherToServeWWW(t *testing.T) {
	se := newSiteEnv(t)
	se.dns["www.resolves.example.com"] = true
	for _, tc := range []struct {
		domain string
		www    any
		want   bool
	}{
		{"auto-missing.example.com", nil, false},
		{"resolves.example.com", nil, false}, // www is opt-in, even when it resolves
		{"include.example.com", true, true},
		{"leave.example.com", false, false},
	} {
		body := map[string]any{"domain": tc.domain}
		if tc.www != nil {
			body["www"] = tc.www
		}
		if tc.domain == "leave.example.com" {
			se.dns["www.leave.example.com"] = true
		}
		code, out := se.req(t, "POST", "/api/v1/sites", body)
		if code != 201 {
			t.Fatalf("%s: create %d %v", tc.domain, code, out)
		}
		vhost, _ := os.ReadFile(filepath.Join(se.nginx, tc.domain+".conf"))
		if got := strings.Contains(string(vhost), "www."+tc.domain); got != tc.want {
			t.Fatalf("%s (www=%v): serves www %v, want %v:\n%s", tc.domain, tc.www, got, tc.want, vhost)
		}
	}
}

func TestReenablingASiteKeepsWWWUnlessItHasNoRecord(t *testing.T) {
	se := newSiteEnv(t)
	domain := "reenable.example.com"
	alias := "www." + domain
	se.dns[alias] = true
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain})
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	path := "/api/v1/sites/" + fmt.Sprint(out["data"].(map[string]any)["id"])
	conf := filepath.Join(se.nginx, domain+".conf")
	reenable := func() map[string]any {
		t.Helper()
		if code, out := se.req(t, "PUT", path, map[string]any{"domain": domain, "status": "disabled"}); code != 200 {
			t.Fatalf("disable %d %v", code, out)
		}
		code, out := se.req(t, "PUT", path, map[string]any{"domain": domain, "status": "active"})
		if code != 200 {
			t.Fatalf("enable %d %v", code, out)
		}
		return out["data"].(map[string]any)
	}
	served := func() bool {
		vhost, _ := os.ReadFile(conf)
		return strings.Contains(string(vhost), alias)
	}

	// The lookup fails: www is kept, and the response says DNS was not checked.
	se.dnsFail = map[string]bool{alias: true}
	data := reenable()
	notice, _ := data["www_notice"].(string)
	if !served() || data["www"] != true || data["www_skipped"] != nil || !strings.Contains(notice, "could not be checked") {
		t.Fatalf("unknown lookup: served %v, %v", served(), data)
	}

	// No record: www is left out, and the response says so.
	se.dnsFail = nil
	delete(se.dns, alias)
	data = reenable()
	if served() || data["www"] != false || data["www_skipped"] != true || data["www_notice"] != nil {
		t.Fatalf("no record: served %v, %v", served(), data)
	}

	// A plain save of an active site says nothing about www.
	code, out = se.req(t, "PUT", path, map[string]any{"domain": domain})
	if data := out["data"].(map[string]any); code != 200 || data["www_skipped"] != nil || data["www"] != nil {
		t.Fatalf("plain save %d %v", code, out)
	}

	// A new site still serves www only when it resolves: a failed lookup leaves it out.
	fresh := "fresh.example.com"
	se.dnsFail = map[string]bool{"www." + fresh: true}
	if code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": fresh}); code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	if vhost, _ := os.ReadFile(filepath.Join(se.nginx, fresh+".conf")); strings.Contains(string(vhost), "www."+fresh) {
		t.Fatalf("new site with failed lookup serves www:\n%s", vhost)
	}
}

func TestSiteReadReportsWhetherWWWResolves(t *testing.T) {
	se := newSiteEnv(t)
	domain := "dns.example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain})
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	path := "/api/v1/sites/" + fmt.Sprint(out["data"].(map[string]any)["id"])
	wwwDNS := func() any {
		t.Helper()
		code, out := se.req(t, "GET", path, nil)
		if code != 200 {
			t.Fatalf("GET %d %v", code, out)
		}
		return out["data"].(map[string]any)["www_dns"]
	}
	if got := wwwDNS(); got != "missing" {
		t.Fatalf("no record: www_dns %v", got)
	}
	se.dns["www."+domain] = true
	if got := wwwDNS(); got != "resolves" {
		t.Fatalf("record: www_dns %v", got)
	}
	se.dnsFail = map[string]bool{"www." + domain: true}
	if got := wwwDNS(); got != "unknown" {
		t.Fatalf("failed lookup: www_dns %v", got)
	}
	// A resolver that never answers delays the read by about two seconds,
	// not the five a certificate check waits.
	se.dnsHang = true
	start := time.Now()
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Cookie", "lemp_session="+se.tok)
	res, err := se.app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	var hung struct {
		Data struct {
			WWWDNS string `json:"www_dns"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&hung); err != nil || hung.Data.WWWDNS != "unknown" {
		t.Fatalf("hanging lookup: %v %+v", err, hung)
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Fatalf("hanging lookup took %v", took)
	}
	se.dnsHang = false

	// A disabled site has no vhost and no lookup.
	if code, out := se.req(t, "PUT", path, map[string]any{"domain": domain, "status": "disabled"}); code != 200 {
		t.Fatalf("disable %d %v", code, out)
	}
	if got := wwwDNS(); got != nil {
		t.Fatalf("disabled: www_dns %v", got)
	}
}

func TestSiteWWWToggleThatChangesNothingWritesNothing(t *testing.T) {
	se := newSiteEnv(t)
	domain := "same.example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain})
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	path := "/api/v1/sites/" + id
	// Mark the site imported: a real save would re-render and clear it.
	if _, err := se.db.Exec(`UPDATE sites SET imported = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(se.nginx, domain+".conf")
	before, _ := os.ReadFile(conf)
	code, out = se.req(t, "PUT", path+"/www", map[string]any{"enabled": false})
	if code != 200 {
		t.Fatalf("PUT www=false: %d %v", code, out)
	}
	data := out["data"].(map[string]any)
	if data["www"] != false || data["imported"] != true {
		t.Fatalf("no-op toggle: %v", data)
	}
	for _, call := range se.h.calls {
		if call == rpc.ActionSiteServing {
			t.Fatalf("no-op toggle wrote the vhost: %v", se.h.calls)
		}
	}
	if after, _ := os.ReadFile(conf); string(after) != string(before) {
		t.Fatalf("vhost changed:\n%s", after)
	}
}

func TestTurningWWWOnSaysWhenItsDNSIsMissingOrUnchecked(t *testing.T) {
	se := newSiteEnv(t)
	domain := "notice.example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain})
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	path := "/api/v1/sites/" + fmt.Sprint(out["data"].(map[string]any)["id"])
	for _, tc := range []struct {
		name, dns, notice string
		setup             func()
	}{
		{"no record", "missing", "no DNS record", func() {}},
		{"lookup fails", "unknown", "could not be checked", func() { se.dnsFail = map[string]bool{"www." + domain: true} }},
		{"resolves", "resolves", "", func() { se.dnsFail = nil; se.dns["www."+domain] = true }},
	} {
		tc.setup()
		if code, out := se.req(t, "PUT", path+"/www", map[string]any{"enabled": false}); code != 200 {
			t.Fatalf("%s: PUT www=false: %d %v", tc.name, code, out)
		}
		code, out := se.req(t, "PUT", path+"/www", map[string]any{"enabled": true})
		if code != 200 {
			t.Fatalf("%s: PUT www=true: %d %v", tc.name, code, out)
		}
		data := out["data"].(map[string]any)
		notice, _ := data["www_notice"].(string)
		if data["www"] != true || data["www_dns"] != tc.dns {
			t.Fatalf("%s: www kept on with dns %s: %v", tc.name, tc.dns, data)
		}
		if tc.notice == "" && notice != "" || !strings.Contains(notice, tc.notice) {
			t.Fatalf("%s: notice %q, want %q", tc.name, notice, tc.notice)
		}
		vhost, _ := os.ReadFile(filepath.Join(se.nginx, domain+".conf"))
		if !strings.Contains(string(vhost), "www."+domain) {
			t.Fatalf("%s: vhost lost www:\n%s", tc.name, vhost)
		}
	}
}

func TestSiteDeleteWithDatabaseForgetsTheDroppedRegistryRows(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("dropdb.example.com"))
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprintf("%.0f", out["data"].(map[string]any)["id"])
	if _, err := se.db.Exec(`INSERT INTO databases (id, name, charset, collation, created_at) VALUES (1, 'site_db', 'utf8mb4', 'utf8mb4_bin', 0), (2, 'other_db', 'utf8mb4', 'utf8mb4_bin', 0);
		INSERT INTO db_users (id, name, host, created_at, updated_at) VALUES (1, 'site_user', 'localhost', 0, 0), (2, 'site_user', '127.0.0.1', 0, 0), (3, 'reader', 'localhost', 0, 0);
		INSERT INTO db_grants (database_id, user_id, privileges) VALUES (1, 1, 'all'), (1, 3, 'read_only'), (2, 3, 'read_only')`); err != nil {
		t.Fatal(err)
	}
	var sent rpc.SiteRemoveArgs
	se.h.on = func(action string, args any) (any, bool) {
		if action != rpc.ActionSiteRemove {
			return nil, false
		}
		sent = args.(rpc.SiteRemoveArgs)
		return rpc.SiteRemoveResult{Database: &rpc.SiteDatabaseRef{Name: "site_db", User: "site_user"}}, true
	}
	code, out = se.req(t, "DELETE", "/api/v1/sites/"+id+"?delete_database=true", nil)
	if code != 200 {
		t.Fatalf("delete: %d %v", code, out)
	}
	if data := out["data"].(map[string]any); len(data) != 0 {
		t.Errorf("response = %v, want no warning", data)
	}
	if !sent.DeleteDatabase || sent.HostID == "" || sent.DeleteFiles {
		t.Errorf("helper args = %+v", sent)
	}
	var rows []string
	r, err := se.db.Query(`SELECT 'db ' || name FROM databases UNION ALL SELECT 'user ' || name || '@' || host FROM db_users
		UNION ALL SELECT 'grant ' || database_id || '/' || user_id FROM db_grants ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for r.Next() {
		var s string
		r.Scan(&s)
		rows = append(rows, s)
	}
	want := []string{"db other_db", "grant 2/3", "user reader@localhost", "user site_user@127.0.0.1"}
	if !reflect.DeepEqual(rows, want) {
		t.Errorf("registry = %q, want %q", rows, want)
	}
}

func TestSiteDeleteReportsAFailedDatabaseDropAsAWarning(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("keepdb.example.com"))
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprintf("%.0f", out["data"].(map[string]any)["id"])
	if _, err := se.db.Exec(`INSERT INTO databases (name, charset, collation, created_at) VALUES ('site_db', 'utf8mb4', 'utf8mb4_bin', 0)`); err != nil {
		t.Fatal(err)
	}
	// The real helper has no database server here, so the drop fails after
	// the site is retired.
	code, out = se.req(t, "DELETE", "/api/v1/sites/"+id+"?delete_database=true", nil)
	if code != 200 {
		t.Fatalf("delete: %d %v", code, out)
	}
	warning, _ := out["data"].(map[string]any)["database_warning"].(string)
	if !strings.Contains(warning, "only partly dropped") {
		t.Errorf("database_warning = %q", warning)
	}
	if code, _ := se.req(t, "GET", "/api/v1/sites/"+id, nil); code != 404 {
		t.Errorf("site record kept: %d", code)
	}
	if _, ok, _ := isolation.RegistryAt(filepath.Dir(se.www)).Get("keepdb.example.com"); ok {
		t.Error("site still on the host")
	}
	var n int
	if err := se.db.QueryRow(`SELECT count(*) FROM databases WHERE name = 'site_db'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("registry row of the kept database: %d %v", n, err)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/sites/"+id+"?delete_database=maybe", nil); code != 422 {
		t.Errorf("invalid delete_database: %d", code)
	}
}

func TestSiteCreateWithExistingCertificate(t *testing.T) {
	se := newSiteEnv(t)
	const missing = "nocert.example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": missing, "ssl": true})
	if reason, _, _ := errOf(out); code != 422 || reason != "no_certificate" {
		t.Fatalf("create without cert = %d %v", code, out)
	}

	const domain = "hascert.example.com"
	certDir := filepath.Join(filepath.Dir(se.nginx), "certs", domain)
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, issuer := certtest.NewCA("Existing")
	key := certtest.ECKey(elliptic.P256())
	now := time.Now()
	leaf := issuer.Leaf(key, []string{domain}, now.Add(-time.Hour), now.Add(24*time.Hour))
	if err := os.WriteFile(filepath.Join(certDir, "fullchain.pem"), []byte(certtest.PEM(leaf, issuer.Cert)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "privkey.pem"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	code, out = se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain, "ssl": true})
	if code != 201 {
		t.Fatalf("create with valid cert = %d %v", code, out)
	}
	if out["data"].(map[string]any)["ssl"] != true {
		t.Fatalf("site ssl = %v, want true", out["data"].(map[string]any)["ssl"])
	}
}
