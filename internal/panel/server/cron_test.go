package server

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/panel/helper/rpc"
)

func cronFile(se *siteEnv) string { return filepath.Join(se.cronDir, "lemp-example_com") }

func TestCronCRUD(t *testing.T) {
	se, id := newFileEnv(t)
	base := "/api/v1/sites/" + id + "/cron"
	_, siteOut := se.req(t, "GET", "/api/v1/sites/"+id, nil)
	codeDir := filepath.Join(fmt.Sprint(siteOut["data"].(map[string]any)["dir"]), "public_html")

	code, out := se.req(t, "GET", base, nil)
	if code != 200 || len(out["data"].([]any)) != 0 {
		t.Fatalf("empty list %d %v", code, out)
	}

	code, out = se.req(t, "POST", base, map[string]any{"schedule": "*/5 * * * *", "kind": "php", "script": "scripts/job.php"})
	if code != 201 {
		t.Fatalf("create %d %v", code, out)
	}
	e := out["data"].(map[string]any)
	cid := fmt.Sprint(e["id"])
	if e["enabled"] != true || e["command"] != "/usr/bin/php8.3 "+codeDir+"/scripts/job.php" || e["kind"] != "php" {
		t.Fatalf("entry %v", e)
	}
	if want := []string{rpc.ActionCronWrite}; fmt.Sprint(se.h.calls) != fmt.Sprint(want) {
		t.Fatalf("calls %v", se.h.calls)
	}
	b, err := os.ReadFile(cronFile(se))
	if err != nil || !strings.Contains(string(b), "*/5 * * * * s_example_com_270849da63 /usr/bin/php8.3 "+codeDir+"/scripts/job.php >/dev/null 2>&1\n") {
		t.Fatalf("file %v:\n%s", err, b)
	}

	code, out = se.req(t, "POST", base, map[string]any{"schedule": "@daily", "kind": "artisan"})
	if code != 201 || out["data"].(map[string]any)["command"] != "/usr/bin/php8.3 "+codeDir+"/artisan schedule:run" {
		t.Fatalf("artisan %d %v", code, out)
	}

	// Disable the first: it is rendered commented out.
	code, out = se.req(t, "PUT", base+"/"+cid, map[string]any{"schedule": "0 3 * * *", "kind": "php", "script": "scripts/job.php", "enabled": false})
	if code != 200 || out["data"].(map[string]any)["enabled"] != false || out["data"].(map[string]any)["schedule"] != "0 3 * * *" {
		t.Fatalf("update %d %v", code, out)
	}
	b, _ = os.ReadFile(cronFile(se))
	if !strings.Contains(string(b), "\n#0 3 * * * s_example_com_270849da63 /usr/bin/php8.3 ") || !strings.Contains(string(b), "\n@daily s_example_com_270849da63 /usr/bin/php8.3 ") {
		t.Fatalf("file:\n%s", b)
	}

	code, out = se.req(t, "GET", base, nil)
	if code != 200 || len(out["data"].([]any)) != 2 {
		t.Fatalf("list %d %v", code, out)
	}

	if code, _ = se.req(t, "DELETE", base+"/"+cid, nil); code != 200 {
		t.Fatalf("delete %d", code)
	}
	if code, _ = se.req(t, "DELETE", base+"/"+cid, nil); code != 404 {
		t.Fatalf("delete again %d", code)
	}
	if code, _ = se.req(t, "PUT", base+"/"+cid, map[string]any{"schedule": "@daily", "kind": "artisan"}); code != 404 {
		t.Fatalf("update missing %d", code)
	}
	// Deleting the last entry removes the file.
	_, out = se.req(t, "GET", base, nil)
	last := fmt.Sprint(out["data"].([]any)[0].(map[string]any)["id"])
	if code, _ = se.req(t, "DELETE", base+"/"+last, nil); code != 200 {
		t.Fatal(code)
	}
	if _, err := os.Stat(cronFile(se)); err == nil {
		t.Fatal("cron file not removed")
	}
}

func TestCronValidation(t *testing.T) {
	se, id := newFileEnv(t)
	base := "/api/v1/sites/" + id + "/cron"
	bad := []map[string]any{
		{"schedule": "* * * *", "kind": "php", "script": "a.php"},
		{"schedule": "*/5 * * * *; reboot", "kind": "php", "script": "a.php"},
		{"schedule": "@reboot", "kind": "php", "script": "a.php"},
		{"schedule": "* * * * *", "kind": "php", "script": "../a.php"},
		{"schedule": "* * * * *", "kind": "php", "script": "a.php; rm -rf /"},
		{"schedule": "* * * * *", "kind": "php", "script": "$(id).php"},
		{"schedule": "* * * * *", "kind": "php", "script": "/etc/x.php"},
		{"schedule": "* * * * *", "kind": "php"},
		{"schedule": "* * * * *", "kind": "artisan", "script": "a.php"},
		{"schedule": "* * * * *", "kind": "sh", "script": "a.php"},
		{"schedule": "", "kind": "php", "script": "a.php"},
	}
	for _, b := range bad {
		if code, _ := se.req(t, "POST", base, b); code != 422 {
			t.Errorf("%v: %d", b, code)
		}
	}
	if code, _ := se.req(t, "POST", "/api/v1/sites/999/cron", map[string]any{"schedule": "@daily", "kind": "artisan"}); code != 404 {
		t.Errorf("unknown site %d", code)
	}
	if len(se.h.calls) != 0 {
		t.Fatalf("helper called: %v", se.h.calls)
	}
	if _, err := os.Stat(cronFile(se)); err == nil {
		t.Fatal("file written")
	}
	ok := map[string]any{"schedule": "0 * * * *", "kind": "php", "script": "a.php"}
	for i := 0; i < rpc.MaxCronEntries; i++ {
		if code, out := se.req(t, "POST", base, ok); code != 201 {
			t.Fatalf("%d: %d %v", i, code, out)
		}
	}
	if code, out := se.req(t, "POST", base, ok); code != 422 || out["error"].(map[string]any)["code"] != "too_many" {
		t.Fatalf("limit %d %v", code, out)
	}
}

func TestCronHelperFailureRollsBackDB(t *testing.T) {
	se, id := newFileEnv(t)
	base := "/api/v1/sites/" + id + "/cron"
	se.h.fail[rpc.ActionCronWrite] = errors.New("boom")
	if code, _ := se.req(t, "POST", base, map[string]any{"schedule": "@daily", "kind": "artisan"}); code != 502 {
		t.Fatalf("create %d", code)
	}
	delete(se.h.fail, rpc.ActionCronWrite)
	if _, out := se.req(t, "GET", base, nil); len(out["data"].([]any)) != 0 {
		t.Fatalf("row kept after helper failure: %v", out)
	}
	_, out := se.req(t, "POST", base, map[string]any{"schedule": "@daily", "kind": "artisan"})
	cid := fmt.Sprint(out["data"].(map[string]any)["id"])
	se.h.fail[rpc.ActionCronWrite] = errors.New("boom")
	if code, _ := se.req(t, "DELETE", base+"/"+cid, nil); code != 502 {
		t.Fatalf("delete %d", code)
	}
	if code, _ := se.req(t, "PUT", base+"/"+cid, map[string]any{"schedule": "@hourly", "kind": "artisan"}); code != 502 {
		t.Fatalf("update %d", code)
	}
	delete(se.h.fail, rpc.ActionCronWrite)
	_, out = se.req(t, "GET", base, nil)
	rows := out["data"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["schedule"] != "@daily" {
		t.Fatalf("rows %v", rows)
	}
}

func TestCronRemovedWithSite(t *testing.T) {
	se, id := newFileEnv(t)
	se.req(t, "POST", "/api/v1/sites/"+id+"/cron", map[string]any{"schedule": "@daily", "kind": "artisan"})
	if _, err := os.Stat(cronFile(se)); err != nil {
		t.Fatal(err)
	}
	if code, _ := se.req(t, "DELETE", "/api/v1/sites/"+id, nil); code != 200 {
		t.Fatal(code)
	}
	if _, err := os.Stat(cronFile(se)); err == nil {
		t.Fatal("cron file left behind after site deletion")
	}
	var n int
	db, err := sql.Open("sqlite", se.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.QueryRow(`SELECT COUNT(*) FROM cron_entries`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

func TestCronCannotChangeWhileSitePurgeIsPending(t *testing.T) {
	se, id := newFileEnv(t)
	siteURL := "/api/v1/sites/" + id
	cronURL := siteURL + "/cron"
	code, out := se.req(t, "POST", cronURL, map[string]any{"schedule": "@daily", "kind": "artisan"})
	if code != 201 {
		t.Fatalf("create cron: %d %v", code, out)
	}
	entryURL := cronURL + "/" + fmt.Sprint(out["data"].(map[string]any)["id"])

	// Account retirement reads /proc after removing the schedule. A file
	// at that path fails the process check while the site is still registered.
	proc := filepath.Join(filepath.Dir(se.www), "proc")
	if err := os.WriteFile(proc, nil, 0600); err != nil {
		t.Fatal(err)
	}
	removeURL := siteURL + "?delete_files=true"
	if code, out = se.req(t, "DELETE", removeURL, nil); code != 502 {
		t.Fatalf("partial purge: %d %v", code, out)
	}
	if _, err := os.Stat(cronFile(se)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial purge did not remove cron: %v", err)
	}

	se.h.calls = nil
	update := map[string]any{"schedule": "@hourly", "kind": "artisan"}
	for _, change := range []struct {
		method string
		url    string
		body   any
	}{
		{"POST", cronURL, update},
		{"PUT", entryURL, update},
		{"DELETE", entryURL, nil},
	} {
		code, out := se.req(t, change.method, change.url, change.body)
		if errCode, _, _ := errOf(out); code != 409 || errCode != "purge_pending" {
			t.Errorf("%s while purge pending: %d %v", change.method, code, out)
		}
	}
	if len(se.h.calls) > 0 {
		t.Errorf("schedule mutation reached the helper: %v", se.h.calls)
	}
	if _, err := os.Stat(cronFile(se)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("schedule file was recreated: %v", err)
	}
	if err := os.Remove(proc); err != nil {
		t.Fatal(err)
	}
	if code, out := se.req(t, "DELETE", removeURL, nil); code != 200 {
		t.Fatalf("retry purge: %d %v", code, out)
	}
	if code, out := se.req(t, "GET", cronURL, nil); code != 404 {
		t.Fatalf("list after purge: %d %v", code, out)
	}
}

func TestCronRewrittenOnPHPChange(t *testing.T) {
	se, id := newFileEnv(t)
	base := "/api/v1/sites/" + id + "/cron"
	code, out := se.req(t, "POST", base, map[string]any{"schedule": "* * * * *", "kind": "artisan"})
	if code != 201 {
		t.Fatalf("create cron %d %v", code, out)
	}

	upd := site("example.com")
	upd["php_version"] = "8.2"
	se.h.calls = nil
	code, out = se.req(t, "PUT", "/api/v1/sites/"+id, upd)
	if code != 200 {
		t.Fatalf("update php %d %v", code, out)
	}
	b, err := os.ReadFile(cronFile(se))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "/usr/bin/php8.2 ") {
		t.Errorf("cron file not rewritten for PHP 8.2:\n%s", b)
	}
}

func TestCronRollbackFailureSurfacesUnfinishedNote(t *testing.T) {
	se, id := newFileEnv(t)
	if _, err := se.db.Exec(`CREATE TRIGGER fail_cron_insert BEFORE INSERT ON cron_entries BEGIN SELECT RAISE(ABORT, 'test cron db failure'); END`); err != nil {
		t.Fatal(err)
	}
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionCronWrite {
			// Forward write succeeds; arm failure for the rollback write.
			se.h.fail[rpc.ActionCronWrite] = errors.New("rollback cron gone")
		}
		return nil, false
	}

	code, out := se.req(t, "POST", "/api/v1/sites/"+id+"/cron", map[string]any{"schedule": "@daily", "kind": "artisan"})
	errCode, msg, _ := errOf(out)
	if code != 500 || errCode != "internal" {
		t.Fatalf("expected 500 internal, got %d %v", code, out)
	}
	if !strings.Contains(msg, "not undone: write cron example.com") || !strings.Contains(msg, "The panel's record and the server may disagree.") {
		t.Fatalf("expected unfinishedNote in error message, got %q", msg)
	}
}
