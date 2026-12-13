package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

func TestSiteSnippetsSurviveSave(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/sites", site("example.com"))
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	if s := out["data"].(map[string]any)["snippets"]; len(s.([]any)) != 0 {
		t.Fatalf("new site has snippets: %v", s)
	}
	if r := se.h.srv.Handle(context.Background(), rpc.Request{Action: rpc.ActionNginxSnippetApply,
		Args: json.RawMessage(`{"domain":"example.com","name":"gzip"}`)}); r.Error != nil {
		t.Fatal(r.Error)
	}
	db, err := store.Open(se.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE sites SET snippets = ? WHERE id = ?`, `[{"name":"gzip","vars":{"level":"5","min_length":"256"}}]`, id); err != nil {
		t.Fatal(err)
	}
	db.Close()

	code, out = se.req(t, "PUT", "/api/v1/sites/"+id, site("example.com"))
	if code != 200 {
		t.Fatalf("update %d %v", code, out)
	}
	if s := out["data"].(map[string]any)["snippets"].([]any); len(s) != 1 || s[0].(map[string]any)["name"] != "gzip" {
		t.Fatalf("snippets lost on save: %v", s)
	}
	conf, _ := os.ReadFile(filepath.Join(se.nginx, "example.com.conf"))
	if !strings.Contains(string(conf), "include "+se.nginx+"/snippets/example.com--gzip.conf;") {
		t.Fatalf("vhost lost the include:\n%s", conf)
	}
}

// Deleting a site removes its snippet files on the host, and its snippet
// state, which lives only in the deleted row.
func TestSiteDeleteRemovesSnippets(t *testing.T) {
	se := newSiteEnv(t)
	id := se.siteWithID(t)
	for _, n := range []string{"gzip", "rate-limit"} {
		if code, out := se.req(t, "PUT", "/api/v1/sites/"+id+"/snippets/"+n, map[string]any{}); code != 200 {
			t.Fatalf("enable %s: %d %v", n, code, out)
		}
	}
	files := []string{"example.com--gzip.conf", "example.com--rate-limit.conf", "example.com--rate-limit.http.conf"}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(se.nginx, "snippets", f)); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := se.req(t, "DELETE", "/api/v1/sites/"+id, nil); code != 200 {
		t.Fatalf("delete %d %v", code, out)
	}
	for _, f := range files {
		if _, err := os.Stat(filepath.Join(se.nginx, "snippets", f)); !os.IsNotExist(err) {
			t.Errorf("%s left after site deletion: %v", f, err)
		}
	}
	db, err := store.Open(se.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sites WHERE domain = 'example.com' OR snippets != '[]'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("snippet rows left: %d %v", n, err)
	}
}
