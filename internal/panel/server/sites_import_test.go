package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

// installerVhost is what `meow site add` writes (header, then the nginx config).
func installerVhost(se *siteEnv, domain, typ, php string, ssl bool) string {
	p, _ := isolation.PathsFor(filepath.Dir(se.www), domain)
	listen := "    listen 80;\n"
	if ssl {
		listen += "    listen 443 ssl; # managed by Certbot\n"
	}
	return "# meow-lemp: type=" + typ + " php=" + php + "\n# root: " + p.Code + "\nserver {\n" + listen +
		"    server_name " + domain + " www." + domain + ";\n    root " + p.Code + "/public;\n    # custom directive\n}\n"
}

func importFixture(t *testing.T) (*siteEnv, func(d string) string) {
	se := newSiteEnv(t)
	root := filepath.Dir(se.www)
	reg := isolation.RegistryAt(root)
	conf := func(d string) string { return filepath.Join(se.nginx, d+".conf") }
	write := func(d, body string) {
		p, _ := isolation.PathsFor(root, d)
		os.MkdirAll(filepath.Join(p.Code, "public"), 0o755)
		u := isolation.DefaultUser(d)
		se.users[u] = os.Getuid()
		reg.Put(isolation.Entry{Domain: d, ID: "00112233", User: u, UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive})
		os.WriteFile(conf(d), []byte(body), 0o644)
	}
	write("wp.example.com", installerVhost(se, "wp.example.com", "wordpress", "8.3", true))
	write("static.example.com", installerVhost(se, "static.example.com", "static", "-", false))
	write("old.example.com", installerVhost(se, "old.example.com", "php", "7.4", false))
	os.WriteFile(conf("foreign.example.com"), []byte("server {}\n"), 0o644)
	return se, conf
}

func TestImportableListsInstallerSites(t *testing.T) {
	se, _ := importFixture(t)
	code, out := se.req(t, "GET", "/api/v1/sites/importable", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	var got []string
	for _, r := range rowsOf(out) {
		got = append(got, r["domain"].(string)+"/"+r["type"].(string)+"/"+r["php"].(string)+"/"+r["root"].(string)+
			map[bool]string{true: "/ssl", false: ""}[r["ssl"].(bool)]+map[bool]string{true: "", false: "/skip"}[r["importable"].(bool)])
	}
	want := "old.example.com/php/7.4//skip static.example.com/static//public wp.example.com/wordpress/8.3/public/ssl"
	if strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
	if res, _ := do(t, se.app, "GET", "/api/v1/sites/importable", "", "", true); res.StatusCode != 401 {
		t.Fatalf("auth: %d", res.StatusCode)
	}
}

func TestImportAdoptsWithoutRewritingThenFirstSaveRerenders(t *testing.T) {
	se, conf := importFixture(t)
	se.dns["www.wp.example.com"] = true
	orig, _ := os.ReadFile(conf("wp.example.com"))

	// non-importable, unknown, foreign and duplicate domains are refused as a whole
	for _, d := range [][]string{{"old.example.com"}, {"nope.example.com"}, {"foreign.example.com"}, {"wp.example.com", "wp.example.com"}, {}} {
		if code, out := se.req(t, "POST", "/api/v1/sites/import", map[string]any{"domains": d}); code != 422 {
			t.Fatalf("%v: %d %v", d, code, out)
		}
	}
	if code, _ := se.req(t, "GET", "/api/v1/sites?q=example", nil); code != 200 {
		t.Fatal(code)
	}

	se.h.calls = nil
	code, out := se.req(t, "POST", "/api/v1/sites/import", map[string]any{"domains": []string{"wp.example.com", "static.example.com"}})
	if code != 201 {
		t.Fatalf("%d %v", code, out)
	}
	rows := rowsOf(out)
	wp := rows[0]
	if len(rows) != 2 || wp["domain"] != "wp.example.com" || wp["imported"] != true || wp["ssl"] != true ||
		wp["php_version"] != "8.3" || wp["root"] != "public" || wp["status"] != "active" {
		t.Fatalf("%v", rows)
	}
	for _, c := range se.h.calls {
		if c != "site.scan" {
			t.Fatalf("import touched the system: %v", se.h.calls)
		}
	}
	if now, _ := os.ReadFile(conf("wp.example.com")); string(now) != string(orig) {
		t.Fatal("import rewrote the vhost")
	}
	if ents, _ := os.ReadDir(se.pool83); len(ents) != 0 {
		t.Fatalf("pool written on import: %v", ents)
	}
	// adopted sites are no longer candidates; importing again is refused
	_, out = se.req(t, "GET", "/api/v1/sites/importable", nil)
	if r := rowsOf(out); len(r) != 1 || r[0]["domain"] != "old.example.com" {
		t.Fatalf("%v", r)
	}
	if code, _ := se.req(t, "POST", "/api/v1/sites/import", map[string]any{"domains": []string{"wp.example.com"}}); code != 422 {
		t.Fatalf("re-import %d", code)
	}

	// First save: HTTPS needs a certificate; the refused save leaves the installer's vhost and no pool behind.
	id := wp["id"].(float64)
	url := fmt.Sprintf("/api/v1/sites/%d", int64(id))
	body := map[string]any{"domain": "wp.example.com", "php_version": "8.3", "root": "public", "ssl": true}
	code, out = se.req(t, "PUT", url, body)
	if ec, _, _ := errOf(out); code != 422 || ec != "no_certificate" {
		t.Fatalf("%d %v", code, out)
	}
	if now, _ := os.ReadFile(conf("wp.example.com")); string(now) != string(orig) {
		t.Fatal("refused save changed the vhost")
	}
	if ents, _ := os.ReadDir(se.pool83); len(ents) != 0 {
		t.Fatalf("pool left behind: %v", ents)
	}
	_, out = se.req(t, "GET", url, nil)
	if out["data"].(map[string]any)["imported"] != true {
		t.Fatal("imported flag lost on a refused save")
	}

	// with the certificate certbot (or the panel) issued: the save succeeds and re-renders in the shared format
	if code, out = se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": "wp.example.com", "email": "a@example.com"}); code != 201 {
		t.Fatalf("issue %d %v", code, out)
	}
	if now, _ := os.ReadFile(conf("wp.example.com")); string(now) != string(orig) {
		t.Fatal("issuing a certificate rewrote the vhost")
	}
	code, out = se.req(t, "PUT", url, body)
	if code != 200 || out["data"].(map[string]any)["imported"] != false {
		t.Fatalf("%d %v", code, out)
	}
	got, _ := os.ReadFile(conf("wp.example.com"))
	wpPaths, _ := isolation.PathsFor(filepath.Dir(se.www), "wp.example.com")
	for _, want := range []string{"# meow-lemp: type=wordpress php=8.3\n# root: " + wpPaths.Code + "\n# managed-by: meow-meow-panel",
		"server_name wp.example.com www.wp.example.com;", "listen 443 ssl;", "/letsencrypt/live/wp.example.com/fullchain.pem"} {
		if !strings.Contains(string(got), want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(string(got), "custom directive") {
		t.Error("custom directives survive a re-render; the warning in the UI would be wrong")
	}
	if ents, _ := os.ReadDir(se.pool83); len(ents) != 1 || ents[0].Name() != "meow-wp.example.com.conf" {
		t.Fatalf("pool not written on first save: %v", ents)
	}
	if out["data"].(map[string]any)["user"] != isolation.DefaultUser("wp.example.com") {
		t.Fatalf("user not kept on save: %v", out["data"])
	}

	// removing an imported site that was never saved deletes the installer's vhost (like `meow site remove`)
	sid := rows[1]["id"].(float64)
	if code, out = se.req(t, "DELETE", fmt.Sprintf("/api/v1/sites/%d", int64(sid)), nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if _, err := os.Stat(conf("static.example.com")); err == nil {
		t.Fatal("vhost left behind")
	}
}

func TestDeletingImportedSiteReleasesSupersededDirectCreation(t *testing.T) {
	se, _ := importFixture(t)
	const domain = "static.example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", site(domain))
	if reason, _, _ := errOf(out); code != 502 || reason != "helper_failed" {
		t.Fatalf("helper should reject direct creation of the installer account: %d %v", code, out)
	}
	const appPath = "/api/v1/tools/" + rpc.ToolWPInstall + "/run"
	app := map[string]string{"domain": domain, "php": "8.3"}
	if code, out := se.req(t, "POST", appPath, app); code != 409 {
		t.Fatalf("application creation bypassed the direct reservation: %d %v", code, out)
	}

	code, out = se.req(t, "POST", "/api/v1/sites/import", map[string]any{"domains": []string{domain}})
	if code != 201 {
		t.Fatalf("import with a direct reservation: %d %v", code, out)
	}
	id := rowsOf(out)[0]["id"]
	if code, out := se.req(t, "DELETE", fmt.Sprintf("/api/v1/sites/%v", id), nil); code != 200 {
		t.Fatalf("delete imported site: %d %v", code, out)
	}

	se.h.on = func(action string, in any) (any, bool) {
		if action == rpc.ActionToolsRun {
			args := in.(rpc.ToolRunArgs)
			return rpc.ToolRunResult{Job: rpc.AppJobID(args.CreationKey)}, true
		}
		return nil, false
	}
	if code, out := se.req(t, "POST", appPath, app); code != 202 {
		t.Fatalf("application creation after deletion: %d %v", code, out)
	}
}

// A panel site cannot take over a domain whose conf.d file the panel does not manage.
func TestCreateSiteRefusesUnmanagedVhost(t *testing.T) {
	se, conf := importFixture(t)
	for _, d := range []string{"foreign.example.com"} {
		before, _ := os.ReadFile(conf(d))
		s := site(d)
		delete(s, "basic_auth")
		code, out := se.req(t, "POST", "/api/v1/sites", s)
		if ec, _, _ := errOf(out); code != 409 || ec != "vhost_conflict" {
			t.Fatalf("%s: %d %v", d, code, out)
		}
		if now, _ := os.ReadFile(conf(d)); string(now) != string(before) {
			t.Fatalf("%s clobbered", d)
		}
	}
	if _, out := se.req(t, "GET", "/api/v1/sites", nil); len(rowsOf(out)) != 0 {
		t.Fatalf("rows %v", out)
	}
}
