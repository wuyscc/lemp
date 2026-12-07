package server

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/panel/helper"
)

// siteWithID creates example.com and returns its id.
func (se *siteEnv) siteWithID(t *testing.T) string {
	t.Helper()
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	return fmt.Sprint(out["data"].(map[string]any)["id"])
}

func (se *siteEnv) snippetsOf(t *testing.T, id string) map[string]any {
	t.Helper()
	code, out := se.req(t, "GET", "/api/v1/sites/"+id+"/snippets", nil)
	if code != 200 {
		t.Fatalf("list %d %v", code, out)
	}
	return out["data"].(map[string]any)
}

func (se *siteEnv) enabled(t *testing.T, id string) map[string]map[string]any {
	t.Helper()
	got := map[string]map[string]any{}
	for _, x := range se.snippetsOf(t, id)["snippets"].([]any) {
		m := x.(map[string]any)
		if m["enabled"] == true {
			got[m["name"].(string)] = m["values"].(map[string]any)
		}
	}
	return got
}

// failStaged makes nginx -t fail on the staged copy only (the -c form).
func (se *siteEnv) failStaged(msg string) {
	se.acme.Inner = func(name string, args []string) ([]byte, error) {
		for _, a := range args {
			if a == "-c" {
				return []byte(msg), errors.New("exit status 1")
			}
		}
		return nil, nil
	}
}

func TestNginxRoutesRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/nginx/files"}, {"GET", "/api/v1/nginx/files/content?name=a.conf"},
		{"POST", "/api/v1/nginx/files/test"}, {"PUT", "/api/v1/nginx/files/content"}, {"GET", "/api/v1/nginx/snippets"},
		{"POST", "/api/v1/nginx/snippets/preview"}, {"GET", "/api/v1/sites/1/snippets"},
		{"POST", "/api/v1/sites/1/snippets/gzip/preview"}, {"PUT", "/api/v1/sites/1/snippets/gzip"},
		{"DELETE", "/api/v1/sites/1/snippets/gzip"}, {"POST", "/api/v1/sites/1/vhost/reset"}} {
		if res, _ := do(t, se.app, r[0], r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
		// authenticated but without the CSRF header: mutations are refused
		if r[0] != "GET" {
			if res, _ := do(t, se.app, r[0], r[1], "{}", se.tok, false); res.StatusCode != 403 {
				t.Errorf("%v without csrf: %d", r, res.StatusCode)
			}
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatal(se.h.calls)
	}
}

func TestNginxFileEditor(t *testing.T) {
	se := newSiteEnv(t)
	body := map[string]any{"name": "snippets/extra.conf", "content": "# mine\n"}

	code, out := se.req(t, "POST", "/api/v1/nginx/files/test", body)
	if code != 200 || out["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets", "extra.conf")); err == nil {
		t.Fatal("test wrote the file")
	}
	if code, out = se.req(t, "PUT", "/api/v1/nginx/files/content", body); code != 200 || out["data"].(map[string]any)["content"] != "# mine\n" {
		t.Fatalf("save %d %v", code, out)
	}
	code, out = se.req(t, "GET", "/api/v1/nginx/files", nil)
	files := out["data"].([]any)
	if code != 200 || len(files) != 1 || files[0].(map[string]any)["name"] != "snippets/extra.conf" {
		t.Fatalf("list %d %v", code, out)
	}
	code, out = se.req(t, "GET", "/api/v1/nginx/files/content?name=snippets/extra.conf", nil)
	if code != 200 || out["data"].(map[string]any)["content"] != "# mine\n" {
		t.Fatalf("read %d %v", code, out)
	}
	if code, _ = se.req(t, "GET", "/api/v1/nginx/files/content?name=missing.conf", nil); code != 404 {
		t.Fatalf("missing: %d", code)
	}
}

func TestNginxFileTestFailureReturnsNginxText(t *testing.T) {
	se := newSiteEnv(t)
	se.failStaged("nginx: [emerg] unknown directive \"foo\" in " + se.nginx + "/x.conf:1")
	body := map[string]any{"name": "x.conf", "content": "foo;\n"}
	for _, r := range [][2]string{{"POST", "/api/v1/nginx/files/test"}, {"PUT", "/api/v1/nginx/files/content"}} {
		code, out := se.req(t, r[0], r[1], body)
		c, msg, _ := errOf(out)
		if code != 422 || c != "nginx_test_failed" || !strings.Contains(msg, `unknown directive "foo"`) {
			t.Fatalf("%v: %d %v", r, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "x.conf")); err == nil {
		t.Fatal("a rejected save left the file")
	}
}

func TestNginxFileValidation(t *testing.T) {
	se := newSiteEnv(t)
	for _, name := range []string{"", "../nginx.conf", "/etc/passwd", "a/b/c.conf", "00-lemp.conf", "x.txt", ".hidden.conf", "a b.conf", "snippets/../x.conf"} {
		for _, r := range [][2]string{{"POST", "/api/v1/nginx/files/test"}, {"PUT", "/api/v1/nginx/files/content"}} {
			code, out := se.req(t, r[0], r[1], map[string]any{"name": name, "content": "x"})
			if _, _, f := errOf(out); code != 422 || f["name"] == "" {
				t.Errorf("%q %v: %d %v", name, r, code, out)
			}
		}
		if code, _ := se.req(t, "GET", "/api/v1/nginx/files/content?name="+url.QueryEscape(name), nil); code != 422 && code != 404 {
			t.Errorf("read %q: %d", name, code)
		}
	}
	big := strings.Repeat("a", 1<<20+1)
	if code, _ := se.req(t, "PUT", "/api/v1/nginx/files/content", map[string]any{"name": "big.conf", "content": big}); code != 422 {
		t.Errorf("oversize: %d", code)
	}
	if len(se.h.calls) != 0 {
		t.Errorf("helper reached on invalid input: %v", se.h.calls)
	}
}

func TestNginxSaveOfSiteVhostMarksUserEdited(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	_, out := se.req(t, "GET", "/api/v1/nginx/files/content?name=example.com.conf", nil)
	conf := out["data"].(map[string]any)["content"].(string)
	if out["data"].(map[string]any)["state"] != "managed" {
		t.Fatalf("%v", out)
	}
	if code, out := se.req(t, "PUT", "/api/v1/nginx/files/content", map[string]any{"name": "example.com.conf", "content": conf + "# hand\n"}); code != 200 ||
		out["data"].(map[string]any)["state"] != "user-edited" {
		t.Fatalf("%d %v", code, out)
	}
	// a normal site save now conflicts; reset_edited re-renders from the template
	upd := site("example.com")
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if c, _, _ := errOf(out); code != 409 || c != "vhost_user_edited" {
		t.Fatalf("save over edited vhost: %d %v", code, out)
	}
	upd["reset_edited"] = true
	if code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd); code != 200 {
		t.Fatalf("reset save: %d %v", code, out)
	}
	got, _ := os.ReadFile(filepath.Join(se.nginx, "example.com.conf"))
	if strings.Contains(string(got), "# hand") {
		t.Fatal("hand edit survived reset_edited")
	}
}

func TestSnippetCatalogueAndPreview(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	code, out := se.req(t, "GET", "/api/v1/nginx/snippets", nil)
	if code != 200 || len(out["data"].([]any)) < 5 {
		t.Fatalf("catalogue %d %v", code, out)
	}
	code, out = se.req(t, "POST", "/api/v1/nginx/snippets/preview", map[string]any{"domain": "example.com", "name": "gzip"})
	d, _ := out["data"].(map[string]any)
	if code != 200 || len(d["files"].([]any)) != 1 || d["vars"].(map[string]any)["level"] == nil {
		t.Fatalf("preview %d %v", code, out)
	}
	code, out = se.req(t, "POST", "/api/v1/sites/"+id+"/snippets/gzip/preview", map[string]any{"vars": map[string]string{"level": "3"}})
	if code != 200 || out["data"].(map[string]any)["vars"].(map[string]any)["level"] != "3" {
		t.Fatalf("site preview %d %v", code, out)
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets")); err == nil {
		t.Fatal("preview wrote files")
	}
	// validation
	for _, c := range []struct {
		url  string
		body map[string]any
		want int
	}{
		{"/api/v1/nginx/snippets/preview", map[string]any{"domain": "Bad;Domain", "name": "gzip"}, 422},
		{"/api/v1/nginx/snippets/preview", map[string]any{"domain": "example.com", "name": "../x"}, 422},
		{"/api/v1/nginx/snippets/preview", map[string]any{"domain": "example.com", "name": "nope"}, 422},
		{"/api/v1/sites/" + id + "/snippets/nope/preview", map[string]any{}, 404},
		{"/api/v1/sites/" + id + "/snippets/gzip/preview", map[string]any{"vars": map[string]string{"level": "x;}"}}, 422},
	} {
		if code, out := se.req(t, "POST", c.url, c.body); code != c.want {
			t.Errorf("%s %v: %d %v", c.url, c.body, code, out)
		}
	}
	se.failStaged("nginx: [emerg] bad snippet")
	code, out = se.req(t, "POST", "/api/v1/sites/"+id+"/snippets/gzip/preview", map[string]any{})
	if c, msg, _ := errOf(out); code != 422 || c != "nginx_test_failed" || !strings.Contains(msg, "bad snippet") {
		t.Fatalf("failing preview: %d %v", code, out)
	}
}

func TestSnippetEnableDisable(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{"vars": map[string]string{"level": "4"}})
	if code != 200 {
		t.Fatalf("enable %d %v", code, out)
	}
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxSnippetApply, helper.ActionNginxWriteVhost}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("enable order %v", se.h.calls)
	}
	d := out["data"].(map[string]any)
	if d["vhost_rendered"] != true || d["warning"] != "" {
		t.Fatalf("%v", d)
	}
	// the RESOLVED variables are stored (defaults filled in), not the input
	vals := se.enabled(t, id)["gzip"]
	if vals["level"] != "4" || vals["min_length"] == nil {
		t.Fatalf("stored vars %v", vals)
	}
	conf, _ := os.ReadFile(filepath.Join(se.nginx, "example.com.conf"))
	inc := "include " + se.nginx + "/snippets/example.com--gzip.conf;"
	if !strings.Contains(string(conf), inc) {
		t.Fatalf("vhost lacks the include:\n%s", conf)
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")); err != nil {
		t.Fatal(err)
	}

	code, out = se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil)
	if code != 200 {
		t.Fatalf("disable %d %v", code, out)
	}
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxWriteVhost, helper.ActionNginxSnippetRemove}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("disable order %v", se.h.calls)
	}
	conf, _ = os.ReadFile(filepath.Join(se.nginx, "example.com.conf"))
	if strings.Contains(string(conf), "--gzip.conf") || len(se.enabled(t, id)) != 0 {
		t.Fatal("snippet still included or enabled")
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")); err == nil {
		t.Fatal("snippet file left behind")
	}
	if code, _ = se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil); code != 404 {
		t.Fatalf("disable twice: %d", code)
	}
}

func TestSnippetEnableBadVariable(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{"vars": map[string]string{"level": "99"}})
	if c, msg, _ := errOf(out); code != 422 || c != "invalid_config" || !strings.Contains(msg, "level") {
		t.Fatalf("%d %v", code, out)
	}
	if len(se.enabled(t, id)) != 0 {
		t.Fatal("row stored for a rejected snippet")
	}
}

func TestSnippetEnableCompensatesWhenVhostFails(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	se.h.fail[helper.ActionNginxWriteVhost] = &helper.Error{Code: helper.CodeNginxTestFailed, Message: "nginx: [emerg] vhost rejected"}
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{})
	if c, msg, _ := errOf(out); code != 422 || c != "nginx_test_failed" || !strings.Contains(msg, "vhost rejected") {
		t.Fatalf("%d %v", code, out)
	}
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxSnippetApply, helper.ActionNginxWriteVhost, helper.ActionNginxSnippetRemove}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	delete(se.h.fail, helper.ActionNginxWriteVhost)
	if len(se.enabled(t, id)) != 0 {
		t.Fatal("row not reverted")
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")); err == nil {
		t.Fatal("snippet file not removed")
	}
}

func TestSnippetChangeVarsRestoresOldOnFailure(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	if code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{"vars": map[string]string{"level": "4"}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	se.h.fail[helper.ActionNginxWriteVhost] = &helper.Error{Code: helper.CodeNginxTestFailed, Message: "boom"}
	if code, _ := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{"vars": map[string]string{"level": "7"}}); code != 422 {
		t.Fatal(code)
	}
	delete(se.h.fail, helper.ActionNginxWriteVhost)
	if v := se.enabled(t, id)["gzip"]["level"]; v != "4" {
		t.Fatalf("row not restored: %v", v)
	}
	if b, _ := os.ReadFile(filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")); !strings.Contains(string(b), "4") {
		t.Fatalf("snippet file not restored:\n%s", b)
	}
}

func TestSnippetUserEditedVhostWarns(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	_, out := se.req(t, "GET", "/api/v1/nginx/files/content?name=example.com.conf", nil)
	conf := out["data"].(map[string]any)["content"].(string)
	if code, out := se.req(t, "PUT", "/api/v1/nginx/files/content", map[string]any{"name": "example.com.conf", "content": conf + "# hand\n"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	d := se.snippetsOf(t, id)
	if d["warning"] != "vhost_user_edited" || d["vhost_state"] != "user-edited" {
		t.Fatalf("list: %v", d)
	}
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{})
	if code != 200 || out["data"].(map[string]any)["warning"] != "vhost_user_edited" || out["data"].(map[string]any)["vhost_rendered"] != false {
		t.Fatalf("enable %d %v", code, out)
	}
	for _, c := range se.h.calls {
		if c == helper.ActionNginxWriteVhost {
			t.Fatal("a user-edited vhost was re-rendered")
		}
	}
	if len(se.enabled(t, id)) != 1 {
		t.Fatal("row not stored")
	}
	if b, _ := os.ReadFile(filepath.Join(se.nginx, "example.com.conf")); !strings.Contains(string(b), "# hand") || strings.Contains(string(b), "--gzip.conf") {
		t.Fatalf("user-edited vhost was touched:\n%s", b)
	}

	// reset to template: hand edits go, the enabled snippet's include comes in
	if code, out = se.req(t, "POST", "/api/v1/sites/"+id+"/vhost/reset", nil); code != 200 {
		t.Fatalf("reset %d %v", code, out)
	}
	b, _ := os.ReadFile(filepath.Join(se.nginx, "example.com.conf"))
	if strings.Contains(string(b), "# hand") || !strings.Contains(string(b), "--gzip.conf") {
		t.Fatalf("after reset:\n%s", b)
	}
	if d := se.snippetsOf(t, id); d["warning"] != "" {
		t.Fatalf("warning after reset: %v", d)
	}
}

func TestVhostResetNotFoundAndImported(t *testing.T) {
	se := newSiteEnv(t)
	if code, _ := se.req(t, "POST", "/api/v1/sites/99/vhost/reset", nil); code != 404 {
		t.Fatal(code)
	}
	if code, _ := se.req(t, "GET", "/api/v1/sites/99/snippets", nil); code != 404 {
		t.Fatal(code)
	}
}

func (se *siteEnv) enableGzip(t *testing.T) string {
	t.Helper()
	id := se.siteWithID(t)
	if code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	se.h.calls = nil
	return id
}

func (se *siteEnv) vhostIncludesGzip(t *testing.T) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(se.nginx, "example.com.conf"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(b), "--gzip.conf")
}

// Removing the snippet files fails last: the row and the vhost include come back.
func TestSnippetDisableRemoveFailureRestoresRowAndVhost(t *testing.T) {
	se := newSiteEnv(t)
	id := se.enableGzip(t)
	se.h.fail[helper.ActionNginxSnippetRemove] = &helper.Error{Code: helper.CodeNginxTestFailed, Message: "x"}
	if code, _ := se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil); code < 400 {
		t.Fatal(code)
	}
	delete(se.h.fail, helper.ActionNginxSnippetRemove)
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxWriteVhost, helper.ActionNginxSnippetRemove, helper.ActionNginxWriteVhost}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if len(se.enabled(t, id)) != 1 || !se.vhostIncludesGzip(t) {
		t.Fatal("row or vhost include not restored")
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")); err != nil {
		t.Fatal("snippet file lost:", err)
	}
}

// Storing the row fails after the vhost was re-rendered: the vhost goes back
// and the snippet files are never removed.
func TestSnippetDisableRowFailureRestoresVhost(t *testing.T) {
	se := newSiteEnv(t)
	id := se.enableGzip(t)
	se.breakWrites(t, "UPDATE OF snippets ON sites")
	if code, _ := se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil); code != 500 {
		t.Fatal(code)
	}
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxWriteVhost, helper.ActionNginxWriteVhost}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if !se.vhostIncludesGzip(t) {
		t.Fatal("vhost include not restored")
	}
	if _, err := os.Stat(filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")); err != nil {
		t.Fatal("snippet file lost:", err)
	}
}

// The first vhost render fails: nothing else is touched.
func TestSnippetDisableRenderFailureTouchesNothing(t *testing.T) {
	se := newSiteEnv(t)
	id := se.enableGzip(t)
	se.h.fail[helper.ActionNginxWriteVhost] = &helper.Error{Code: helper.CodeNginxTestFailed, Message: "x"}
	if code, _ := se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil); code != 422 {
		t.Fatal(code)
	}
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxWriteVhost}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	delete(se.h.fail, helper.ActionNginxWriteVhost)
	if len(se.enabled(t, id)) != 1 {
		t.Fatal("row removed")
	}
}
