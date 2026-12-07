package server

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/panel/helper"
)

func TestReconcile(t *testing.T) {
	for _, c := range []struct {
		row, applied bool
		want         drift
	}{
		{false, false, driftNone},
		{true, true, driftNone},
		{true, false, driftRowWithoutFile},
		{false, true, driftFileWithoutRow},
	} {
		if got := reconcile(c.row, c.applied); got != c.want {
			t.Errorf("reconcile(row=%v, applied=%v) = %q, want %q", c.row, c.applied, got, c.want)
		}
	}
}

// snippetEntry is one snippet of the site's list.
func (se *siteEnv) snippetEntry(t *testing.T, id, name string) map[string]any {
	t.Helper()
	for _, x := range se.snippetsOf(t, id)["snippets"].([]any) {
		if m := x.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("no snippet %s in the list", name)
	return nil
}

// consistent fails unless the row and the files agree for every snippet.
func (se *siteEnv) consistent(t *testing.T, id string) {
	t.Helper()
	for _, x := range se.snippetsOf(t, id)["snippets"].([]any) {
		m := x.(map[string]any)
		if m["drift"] != "" || m["enabled"] != m["applied"] {
			t.Errorf("%s: enabled=%v applied=%v drift=%q", m["name"], m["enabled"], m["applied"], m["drift"])
		}
	}
}

func gzipFile(se *siteEnv) string {
	return filepath.Join(se.nginx, "snippets", "example.com--gzip.conf")
}

func TestSnippetListReportsRowWithoutFile(t *testing.T) {
	se := newSiteEnv(t)
	id := se.enableGzip(t)
	se.consistent(t, id)
	if err := os.Remove(gzipFile(se)); err != nil {
		t.Fatal(err)
	}
	m := se.snippetEntry(t, id, "gzip")
	if m["enabled"] != true || m["applied"] != false || m["drift"] != "row_without_file" || m["drift_message"] == "" {
		t.Fatalf("%v", m)
	}
	// saving the settings writes the file again
	if code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	se.consistent(t, id)
}

func TestSnippetListReportsFileWithoutRow(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	if r := se.h.srv.Handle(context.Background(), helper.Request{Action: helper.ActionNginxSnippetApply,
		Args: json.RawMessage(`{"domain":"example.com","name":"gzip"}`)}); r.Error != nil {
		t.Fatal(r.Error)
	}
	m := se.snippetEntry(t, id, "gzip")
	if m["enabled"] != false || m["applied"] != true || m["drift"] != "file_without_row" || m["drift_message"] == "" {
		t.Fatalf("%v", m)
	}
	// disabling removes the orphan file; the vhost and the row are not touched
	se.h.calls = nil
	code, out := se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil)
	if code != 200 || out["data"].(map[string]any)["vhost_rendered"] != false {
		t.Fatalf("disable orphan %d %v", code, out)
	}
	if want := []string{helper.ActionNginxFileRead, helper.ActionNginxSnippetList, helper.ActionNginxSnippetRemove}; !reflect.DeepEqual(se.h.calls, want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	if _, err := os.Stat(gzipFile(se)); err == nil {
		t.Fatal("orphan file left behind")
	}
	se.consistent(t, id)
	if code, _ := se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil); code != 404 {
		t.Fatalf("disable of a snippet with neither row nor file: %d", code)
	}
}

// Failures part-way through enable and disable: the steps undo in reverse and
// the row and the files end in agreement.
func TestSnippetFailureInjectionEndsConsistent(t *testing.T) {
	for _, c := range []struct {
		name    string
		enabled bool   // gzip enabled before the request
		method  string // PUT enable, DELETE disable
		action  string // failing helper action ("" = the row write fails)
		want    []string
		row     bool // gzip enabled after the failure
	}{
		// enable: the row write fails after snippet.apply wrote the files
		{"enable row fails", false, "PUT", "",
			[]string{helper.ActionNginxFileRead, helper.ActionNginxSnippetApply, helper.ActionNginxSnippetRemove}, false},
		// enable: write_vhost fails after the row was stored
		{"enable vhost fails", false, "PUT", helper.ActionNginxWriteVhost,
			[]string{helper.ActionNginxFileRead, helper.ActionNginxSnippetApply, helper.ActionNginxWriteVhost, helper.ActionNginxSnippetRemove}, false},
		// disable: the row write fails after the vhost was re-rendered
		{"disable row fails", true, "DELETE", "",
			[]string{helper.ActionNginxFileRead, helper.ActionNginxWriteVhost, helper.ActionNginxWriteVhost}, true},
		// disable: snippet.remove fails after the row was stored
		{"disable remove fails", true, "DELETE", helper.ActionNginxSnippetRemove,
			[]string{helper.ActionNginxFileRead, helper.ActionNginxWriteVhost, helper.ActionNginxSnippetRemove, helper.ActionNginxWriteVhost}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			se := newSiteEnv(t)
			var id string
			if c.enabled {
				id = se.enableGzip(t)
			} else {
				id = se.siteWithID(t)
				se.h.calls = nil
			}
			if c.action == "" {
				se.breakWrites(t, "UPDATE OF snippets ON sites")
			} else {
				se.h.fail[c.action] = &helper.Error{Code: helper.CodeNginxTestFailed, Message: "injected"}
			}
			if code, out := se.req(t, c.method, "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{}); code < 400 {
				t.Fatalf("%d %v", code, out)
			} else if _, msg, _ := errOf(out); strings.Contains(msg, "rollback did not finish") {
				t.Fatalf("clean rollback reported as unfinished: %v", out)
			}
			if !reflect.DeepEqual(se.h.calls, c.want) {
				t.Fatalf("calls %v", se.h.calls)
			}
			delete(se.h.fail, c.action)
			m := se.snippetEntry(t, id, "gzip")
			if m["enabled"] != c.row {
				t.Fatalf("enabled=%v, want %v", m["enabled"], c.row)
			}
			se.consistent(t, id)
			if c.row != se.vhostIncludesGzip(t) {
				t.Fatalf("vhost include %v, row %v", se.vhostIncludesGzip(t), c.row)
			}
		})
	}
}

// An inverse that fails leaves drift behind: the error says the rollback did
// not finish and the list reports the drift.
func TestSnippetUnfinishedRollbackIsReported(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	se.h.fail[helper.ActionNginxWriteVhost] = &helper.Error{Code: helper.CodeNginxTestFailed, Message: "vhost rejected"}
	se.h.fail[helper.ActionNginxSnippetRemove] = &helper.Error{Code: helper.CodeIO, Message: "disk gone"}
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{})
	c, msg, _ := errOf(out)
	if code != 422 || c != "nginx_test_failed" || !strings.Contains(msg, "vhost rejected") || !strings.Contains(msg, "rollback did not finish") {
		t.Fatalf("%d %v", code, out)
	}
	delete(se.h.fail, helper.ActionNginxWriteVhost)
	delete(se.h.fail, helper.ActionNginxSnippetRemove)
	if m := se.snippetEntry(t, id, "gzip"); m["drift"] != "file_without_row" {
		t.Fatalf("%v", m)
	}
}

func TestSnippetWarningMessageFromServer(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	if d := se.snippetsOf(t, id); d["warning"] != "" || d["warning_message"] != "" {
		t.Fatalf("%v", d)
	}
	_, out := se.req(t, "GET", "/api/v1/nginx/files/content?name=example.com.conf", nil)
	conf := out["data"].(map[string]any)["content"].(string)
	if code, out := se.req(t, "PUT", "/api/v1/nginx/files/content", map[string]any{"name": "example.com.conf", "content": conf + "# hand\n"}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	d := se.snippetsOf(t, id)
	if d["warning"] != "vhost_user_edited" || !strings.Contains(d["warning_message"].(string), "edited by hand") {
		t.Fatalf("list %v", d)
	}
	code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/gzip", map[string]any{})
	if code != 200 || out["data"].(map[string]any)["warning_message"] != d["warning_message"] {
		t.Fatalf("enable %d %v", code, out)
	}
	code, out = se.req(t, "DELETE", "/api/v1/sites/"+id+"/snippets/gzip", nil)
	if code != 200 || out["data"].(map[string]any)["warning_message"] != d["warning_message"] {
		t.Fatalf("disable %d %v", code, out)
	}
}
