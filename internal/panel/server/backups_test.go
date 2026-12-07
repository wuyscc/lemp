package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/api"
	"meow/internal/core/secrets"
	"meow/internal/panel/helper"
)

// bkEnv scripts the helper's backup actions.
type bkEnv struct {
	*siteEnv
	siteID  string
	runs    []helper.BackupRunArgs
	deleted []string
	restore []helper.BackupRestoreArgs
	n       int
}

func newBkEnv(t *testing.T) *bkEnv {
	t.Helper()
	se, id := newFileEnv(t)
	be := &bkEnv{siteEnv: se, siteID: id}
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case helper.ActionBackupRun:
			a := args.(helper.BackupRunArgs)
			be.runs = append(be.runs, a)
			be.n++
			return helper.BackupInfo{ID: fmt.Sprintf("example.com_20260310T120000Z_%08x", be.n), Domain: a.Domain, Size: 1000 + int64(be.n),
				SHA256: "abc", Encrypted: a.Passphrase != ""}, true
		case helper.ActionBackupDelete:
			be.deleted = append(be.deleted, args.(helper.BackupIDArgs).ID)
			return struct{}{}, true
		case helper.ActionBackupRestore:
			be.restore = append(be.restore, args.(helper.BackupRestoreArgs))
			return helper.BackupRestoreResult{DBs: []string{}}, true
		}
		return nil, false
	}
	se.bk.db.Exec(`INSERT INTO databases (name, charset, collation, created_at) VALUES ('shop', 'utf8mb4', 'utf8mb4_unicode_ci', 0)`)
	return be
}

func (be *bkEnv) job(t *testing.T, over map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 3, "keep_days": 0}
	for k, v := range over {
		body[k] = v
	}
	code, out := be.req(t, "POST", "/api/v1/backups/jobs", body)
	if code != 201 {
		t.Fatalf("create job %d %v", code, out)
	}
	return out["data"].(map[string]any)
}

func mustInt(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

// run starts a manual run and waits for it; it returns the run row.
func (be *bkEnv) run(t *testing.T, jobID any) map[string]any {
	t.Helper()
	code, out := be.req(t, "POST", fmt.Sprintf("/api/v1/backups/jobs/%v/run", jobID), nil)
	if code != 202 {
		t.Fatalf("run %d %v", code, out)
	}
	be.bk.Wait()
	id := out["data"].(map[string]any)["id"]
	_, out = be.req(t, "GET", "/api/v1/backups/runs?per_page=100", nil)
	for _, r := range out["data"].([]any) {
		if r.(map[string]any)["id"] == id {
			return r.(map[string]any)
		}
	}
	t.Fatal("run not listed")
	return nil
}

func TestBackupsRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/jobs"}, {"POST", "/jobs"}, {"PUT", "/jobs/1"}, {"DELETE", "/jobs/1"}, {"POST", "/jobs/1/run"},
		{"GET", "/runs"}, {"POST", "/runs/1/restore"}, {"DELETE", "/runs/1"}} {
		if res, _ := do(t, se.app, r[0], "/api/v1/backups"+r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
}

func TestBackupJobCRUD(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, map[string]any{"databases": []string{"shop"}, "keep_days": 30})
	id := fmt.Sprint(j["id"])
	if j["domain"] != "example.com" || j["enabled"] != true || j["encrypted"] != false || j["last_run"] != nil ||
		j["next_run"] != "2026-03-11T00:00:00Z" || fmt.Sprint(j["databases"]) != "[shop]" || j["keep_last"] != 3.0 {
		t.Fatalf("job %v", j)
	}

	bad := []map[string]any{
		{"schedule": "* * * *"}, {"schedule": "@reboot"}, {"schedule": "$(id) * * * *"},
		{"keep_last": 0, "keep_days": 0}, {"keep_last": -1}, {"keep_last": 1000}, {"keep_days": 99999},
		{"databases": []string{"nope"}}, {"databases": []string{"shop", "shop"}}, {"databases": []string{"a;b"}},
		{"site_id": 999}, {"encrypted": true}, {"encrypted": true, "passphrase": "short"},
		{"encrypted": false, "passphrase": "long enough passphrase"},
	}
	for _, o := range bad {
		body := map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 3}
		for k, v := range o {
			body[k] = v
		}
		if code, out := be.req(t, "POST", "/api/v1/backups/jobs", body); code != 422 {
			t.Errorf("%v: %d %v", o, code, out)
		}
	}
	if len(be.runs) != 0 || len(be.deleted) != 0 {
		t.Fatal("helper called")
	}

	code, out := be.req(t, "PUT", "/api/v1/backups/jobs/"+id, map[string]any{"site_id": mustInt(be.siteID), "schedule": "0 3 * * *",
		"keep_last": 5, "enabled": false})
	d := out["data"].(map[string]any)
	if code != 200 || d["schedule"] != "0 3 * * *" || d["enabled"] != false || d["next_run"] != nil || d["keep_last"] != 5.0 {
		t.Fatalf("update %d %v", code, out)
	}
	if code, _ = be.req(t, "PUT", "/api/v1/backups/jobs/"+id, map[string]any{"site_id": 999, "schedule": "@daily", "keep_last": 1}); code != 422 {
		t.Fatalf("site change %d", code)
	}
	if code, _ = be.req(t, "PUT", "/api/v1/backups/jobs/999", map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 1}); code != 404 {
		t.Fatalf("update missing %d", code)
	}

	be.job(t, map[string]any{"enabled": false})
	_, out = be.req(t, "GET", "/api/v1/backups/jobs", nil)
	if out["meta"].(map[string]any)["total"] != 2.0 {
		t.Fatalf("list %v", out)
	}
	_, out = be.req(t, "GET", "/api/v1/backups/jobs?filter[enabled]=true", nil)
	if out["meta"].(map[string]any)["total"] != 0.0 {
		t.Fatalf("filter %v", out)
	}
	if code, _ = be.req(t, "GET", "/api/v1/backups/jobs?sort=secret", nil); code != 422 {
		t.Fatalf("sort %d", code)
	}

	if code, _ = be.req(t, "DELETE", "/api/v1/backups/jobs/"+id, nil); code != 200 {
		t.Fatalf("delete %d", code)
	}
	if code, _ = be.req(t, "DELETE", "/api/v1/backups/jobs/"+id, nil); code != 404 {
		t.Fatalf("delete again %d", code)
	}
}

func TestBackupManualRunAndKeepLast(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, map[string]any{"databases": []string{"shop"}, "keep_last": 2})
	var ids []string
	for i := 0; i < 3; i++ {
		be.clock = be.clock.Add(time.Hour)
		r := be.run(t, j["id"])
		if r["status"] != "ok" || r["source"] != "manual" || r["archive_id"] == "" || r["size"].(float64) < 1000 || r["error"] != "" {
			t.Fatalf("run %v", r)
		}
		ids = append(ids, r["archive_id"].(string))
	}
	if be.runs[0].Domain != "example.com" || fmt.Sprint(be.runs[0].DBs) != "[shop]" || be.runs[0].Passphrase != "" {
		t.Fatalf("args %+v", be.runs[0])
	}
	if fmt.Sprint(be.deleted) != "["+ids[0]+"]" {
		t.Fatalf("pruned %v, want [%s]", be.deleted, ids[0])
	}
	_, out := be.req(t, "GET", "/api/v1/backups/runs?filter[status]=ok", nil)
	if out["meta"].(map[string]any)["total"] != 2.0 {
		t.Fatalf("runs %v", out)
	}
	// Newest first; the job reports its last run.
	first := out["data"].([]any)[0].(map[string]any)
	if first["archive_id"] != ids[2] {
		t.Fatalf("order %v", first)
	}
	_, out = be.req(t, "GET", "/api/v1/backups/jobs", nil)
	if lr := out["data"].([]any)[0].(map[string]any)["last_run"].(map[string]any); lr["archive_id"] != ids[2] {
		t.Fatalf("last_run %v", lr)
	}
}

func TestBackupKeepDays(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, map[string]any{"keep_last": 100, "keep_days": 5})
	r1 := be.run(t, j["id"])
	be.clock = be.clock.Add(3 * 24 * time.Hour)
	be.run(t, j["id"])
	if len(be.deleted) != 0 {
		t.Fatalf("pruned too early %v", be.deleted)
	}
	be.clock = be.clock.Add(4 * 24 * time.Hour) // first is now 7 days old
	be.run(t, j["id"])
	if fmt.Sprint(be.deleted) != "["+r1["archive_id"].(string)+"]" {
		t.Fatalf("pruned %v", be.deleted)
	}
	// The newest archive survives even when it is older than keep_days.
	be.clock = be.clock.Add(30 * 24 * time.Hour)
	be.h.fail[helper.ActionBackupRun] = &helper.Error{Code: helper.CodeIO, Message: "x"}
	be.run(t, j["id"])
	_, out := be.req(t, "GET", "/api/v1/backups/runs?filter[status]=ok", nil)
	if out["meta"].(map[string]any)["total"] != 2.0 {
		t.Fatalf("failed run pruned archives: %v", out)
	}
}

func TestBackupFailureTokenOnly(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, nil)
	be.h.fail[helper.ActionBackupRun] = &helper.Error{Code: helper.CodeNoSpace, Message: "secret detail /var/backups/lemp"}
	r := be.run(t, j["id"])
	if r["status"] != "failed" || r["error"] != "no_space" || r["archive_id"] != "" || r["finished_at"] == nil {
		t.Fatalf("run %v", r)
	}
	be.h.fail[helper.ActionBackupRun] = errors.New("dial unix: no such file")
	if r = be.run(t, j["id"]); r["error"] != "helper_unavailable" {
		t.Fatalf("run %v", r)
	}
	if len(be.deleted) != 0 {
		t.Fatal("pruned on failure")
	}
	// Only the latest maxFailedRuns failures are kept.
	for i := 0; i < maxFailedRuns+3; i++ {
		be.run(t, j["id"])
	}
	_, out := be.req(t, "GET", "/api/v1/backups/runs?filter[status]=failed&per_page=100", nil)
	if out["meta"].(map[string]any)["total"] != float64(maxFailedRuns) {
		t.Fatalf("failed runs %v", out["meta"])
	}
}

func TestBackupBusy(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, nil)
	be.bk.busy.Store(true)
	code, out := be.req(t, "POST", fmt.Sprintf("/api/v1/backups/jobs/%v/run", j["id"]), nil)
	if code != 409 {
		t.Fatalf("%d %v", code, out)
	}
	if be.bk.runDue(context.Background()); len(be.runs) != 0 {
		t.Fatal("scheduler ran while busy")
	}
	be.bk.busy.Store(false)
}

func TestBackupEncryptedJob(t *testing.T) {
	be := newBkEnv(t)
	const pass = "correct horse battery"
	j := be.job(t, map[string]any{"encrypted": true, "passphrase": pass})
	if j["encrypted"] != true {
		t.Fatalf("job %v", j)
	}
	if strings.Contains(fmt.Sprint(j), pass) {
		t.Fatal("passphrase echoed")
	}
	if fi, err := os.Stat(be.bk.sealer.Path); err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != 32 {
		t.Fatalf("key file %v %v", fi, err)
	}
	// Not in the database in the clear.
	var secret []byte
	be.bk.db.QueryRow(`SELECT secret FROM backup_jobs`).Scan(&secret)
	if len(secret) == 0 || strings.Contains(string(secret), pass) {
		t.Fatalf("secret column %q", secret)
	}

	r := be.run(t, j["id"])
	if be.runs[0].Passphrase != pass || r["encrypted"] != true {
		t.Fatalf("run args %+v run %v", be.runs[0], r)
	}
	if strings.Contains(fmt.Sprint(r), pass) {
		t.Fatal("passphrase in run")
	}

	// Restore falls back to the job's stored passphrase, and prefers one in the request.
	rid := fmt.Sprint(r["id"])
	code, out := be.req(t, "POST", "/api/v1/backups/runs/"+rid+"/restore", map[string]any{"files": true})
	if code != 202 {
		t.Fatalf("restore %d %v", code, out)
	}
	be.bk.Wait()
	if len(be.restore) != 1 || be.restore[0].Passphrase != pass {
		t.Fatalf("restore %+v", be.restore)
	}
	be.req(t, "POST", "/api/v1/backups/runs/"+rid+"/restore", map[string]any{"files": true, "passphrase": "another passphrase!"})
	be.bk.Wait()
	if be.restore[1].Passphrase != "another passphrase!" {
		t.Fatalf("restore %+v", be.restore)
	}

	// An update without a passphrase keeps the secret; turning encryption off drops it.
	upd := map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 3, "encrypted": true}
	if code, out = be.req(t, "PUT", fmt.Sprintf("/api/v1/backups/jobs/%v", j["id"]), upd); code != 200 {
		t.Fatalf("update %d %v", code, out)
	}
	be.run(t, j["id"])
	if be.runs[1].Passphrase != pass {
		t.Fatal("secret lost on update")
	}
	upd["encrypted"] = false
	be.req(t, "PUT", fmt.Sprintf("/api/v1/backups/jobs/%v", j["id"]), upd)
	be.run(t, j["id"])
	if be.runs[2].Passphrase != "" {
		t.Fatal("still encrypting")
	}
	be.bk.db.QueryRow(`SELECT secret FROM backup_jobs`).Scan(&secret)
	if len(secret) != 0 {
		t.Fatal("secret kept after disabling encryption")
	}
	// Turning it on again needs a new passphrase.
	upd["encrypted"] = true
	if code, _ = be.req(t, "PUT", fmt.Sprintf("/api/v1/backups/jobs/%v", j["id"]), upd); code != 422 {
		t.Fatalf("re-enable without passphrase %d", code)
	}
}

func TestBackupEncryptedNeedsKey(t *testing.T) {
	be := newBkEnv(t)
	b := NewBackups(be.bk.db, be.h, nil, time.Now)
	if _, err := b.seal("x"); !errors.Is(err, errNoKey) {
		t.Fatal(err)
	}
	// A wrongly protected key file is refused.
	p := t.TempDir() + "/k"
	os.WriteFile(p, make([]byte, 32), 0o644)
	if _, err := NewBackups(be.bk.db, be.h, &secrets.Sealer{Path: p}, time.Now).seal("x"); err == nil {
		t.Fatal("accepted a world-readable key")
	}
}

func TestBackupRestore(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, map[string]any{"databases": []string{"shop"}})
	r := be.run(t, j["id"])
	rid := fmt.Sprint(r["id"])
	url := "/api/v1/backups/runs/" + rid + "/restore"

	for _, body := range []map[string]any{{}, {"files": false, "db": false}, {"files": true, "passphrase": "short"}} {
		if code, _ := be.req(t, "POST", url, body); code != 422 {
			t.Errorf("%v: %d", body, code)
		}
	}
	if code, _ := be.req(t, "POST", "/api/v1/backups/runs/999/restore", map[string]any{"files": true}); code != 404 {
		t.Errorf("missing %d", code)
	}
	if len(be.restore) != 0 {
		t.Fatal("helper called")
	}

	code, out := be.req(t, "POST", url, map[string]any{"files": true, "db": true})
	if code != 202 || out["data"].(map[string]any)["restore_status"] != "running" {
		t.Fatalf("restore %d %v", code, out)
	}
	be.bk.Wait()
	if len(be.restore) != 1 || be.restore[0].ID != r["archive_id"] || !be.restore[0].Files || !be.restore[0].DB {
		t.Fatalf("args %+v", be.restore)
	}
	_, out = be.req(t, "GET", "/api/v1/backups/runs", nil)
	got := out["data"].([]any)[0].(map[string]any)
	if got["restore_status"] != "ok" || got["restored_at"] == nil || got["restore_error"] != "" {
		t.Fatalf("run %v", got)
	}

	be.h.fail[helper.ActionBackupRestore] = &helper.Error{Code: helper.CodeBadPassphrase, Message: "leak"}
	be.req(t, "POST", url, map[string]any{"files": true})
	be.bk.Wait()
	_, out = be.req(t, "GET", "/api/v1/backups/runs", nil)
	got = out["data"].([]any)[0].(map[string]any)
	if got["restore_status"] != "failed" || got["restore_error"] != "bad_passphrase" {
		t.Fatalf("run %v", got)
	}

	// A db restore needs a dump in the archive; a failed run has no archive.
	j2 := be.job(t, nil)
	r2 := be.run(t, j2["id"])
	if code, _ = be.req(t, "POST", fmt.Sprintf("/api/v1/backups/runs/%v/restore", r2["id"]), map[string]any{"db": true}); code != 422 {
		t.Errorf("db restore without dump: %d", code)
	}
	be.h.fail[helper.ActionBackupRun] = errors.New("x")
	r3 := be.run(t, j2["id"])
	if code, _ = be.req(t, "POST", fmt.Sprintf("/api/v1/backups/runs/%v/restore", r3["id"]), map[string]any{"files": true}); code != 422 {
		t.Errorf("restore failed run: %d", code)
	}

	// Encrypted archive without any passphrase available.
	be.h.fail = map[string]error{}
	je := be.job(t, map[string]any{"encrypted": true, "passphrase": "correct horse battery"})
	re := be.run(t, je["id"])
	be.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/jobs/%v", je["id"]), nil)
	if code, _ = be.req(t, "POST", fmt.Sprintf("/api/v1/backups/runs/%v/restore", re["id"]), map[string]any{"files": true}); code != 422 {
		t.Errorf("encrypted, job gone: %d", code)
	}
}

func TestBackupDeleteRun(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, nil)
	r := be.run(t, j["id"])
	url := fmt.Sprintf("/api/v1/backups/runs/%v", r["id"])
	if code, _ := be.req(t, "DELETE", url, nil); code != 200 {
		t.Fatalf("delete %d", code)
	}
	if fmt.Sprint(be.deleted) != "["+r["archive_id"].(string)+"]" {
		t.Fatalf("deleted %v", be.deleted)
	}
	if code, _ := be.req(t, "DELETE", url, nil); code != 404 {
		t.Fatalf("again %d", code)
	}
	// An archive that is already gone does not block deleting its row.
	r = be.run(t, j["id"])
	be.h.fail[helper.ActionBackupDelete] = &helper.Error{Code: helper.CodeNotFound, Message: "x"}
	if code, _ := be.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/runs/%v", r["id"]), nil); code != 200 {
		t.Fatalf("missing archive %d", code)
	}
	// Other helper failures keep the row.
	r = be.run(t, j["id"])
	be.h.fail[helper.ActionBackupDelete] = &helper.Error{Code: helper.CodeIO, Message: "x"}
	if code, _ := be.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/runs/%v", r["id"]), nil); code == 200 {
		t.Fatal("deleted row although the archive remains")
	}
	// A running run cannot be deleted.
	be.bk.db.Exec(`UPDATE backup_runs SET status = 'running' WHERE id = ?`, r["id"])
	be.h.fail = map[string]error{}
	if code, _ := be.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/runs/%v", r["id"]), nil); code != 409 {
		t.Fatalf("running %d", code)
	}
}

func TestBackupDeleteJobKeepsArchives(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, nil)
	be.run(t, j["id"])
	be.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/jobs/%v", j["id"]), nil)
	if len(be.deleted) != 0 {
		t.Fatalf("archives deleted: %v", be.deleted)
	}
	_, out := be.req(t, "GET", "/api/v1/backups/runs", nil)
	r := out["data"].([]any)[0].(map[string]any)
	if out["meta"].(map[string]any)["total"] != 1.0 || r["job_id"] != nil || r["archive_id"] == "" {
		t.Fatalf("runs %v", out)
	}
	// Runs filter by site and status.
	_, out = be.req(t, "GET", "/api/v1/backups/runs?filter[site]="+be.siteID+"&filter[status]=ok", nil)
	if out["meta"].(map[string]any)["total"] != 1.0 {
		t.Fatalf("filter %v", out)
	}
	for _, q := range []string{"?filter[status]=bogus", "?filter[site]=x", "?sort=sha256"} {
		if code, _ := be.req(t, "GET", "/api/v1/backups/runs"+q, nil); code != 422 {
			t.Errorf("%s: %d", q, code)
		}
	}
}

func TestBackupScheduler(t *testing.T) {
	be := newBkEnv(t)
	ctx := context.Background()
	j := be.job(t, nil) // @daily, created 2026-03-10 12:00
	be.bk.runDue(ctx)
	if len(be.runs) != 0 {
		t.Fatal("ran before due")
	}
	be.clock = time.Date(2026, 3, 11, 0, 0, 30, 0, time.UTC)
	be.bk.runDue(ctx)
	if len(be.runs) != 1 {
		t.Fatalf("runs %d", len(be.runs))
	}
	be.bk.runDue(ctx) // same minute: not due again
	if len(be.runs) != 1 {
		t.Fatalf("re-ran: %d", len(be.runs))
	}
	_, out := be.req(t, "GET", "/api/v1/backups/runs", nil)
	r := out["data"].([]any)[0].(map[string]any)
	if r["source"] != "schedule" || r["status"] != "ok" {
		t.Fatalf("run %v", r)
	}
	// Missed days run once, not once per day.
	be.clock = be.clock.Add(5 * 24 * time.Hour)
	be.bk.runDue(ctx)
	be.bk.runDue(ctx)
	if len(be.runs) != 2 {
		t.Fatalf("catch-up runs %d", len(be.runs))
	}
	// A disabled job is skipped; re-enabling does not catch up.
	be.req(t, "PUT", fmt.Sprintf("/api/v1/backups/jobs/%v", j["id"]), map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 3, "enabled": false})
	be.clock = be.clock.Add(48 * time.Hour)
	be.bk.runDue(ctx)
	be.req(t, "PUT", fmt.Sprintf("/api/v1/backups/jobs/%v", j["id"]), map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 3, "enabled": true})
	be.bk.runDue(ctx)
	if len(be.runs) != 2 {
		t.Fatalf("ran while disabled: %d", len(be.runs))
	}
	// A failing run is recorded and not retried before the next fire time.
	be.clock = be.clock.Add(24 * time.Hour)
	be.h.fail[helper.ActionBackupRun] = errors.New("boom")
	be.bk.runDue(ctx)
	be.bk.runDue(ctx)
	_, out = be.req(t, "GET", "/api/v1/backups/runs?filter[status]=failed", nil)
	if out["meta"].(map[string]any)["total"] != 1.0 {
		t.Fatalf("failed %v", out)
	}
}

func TestBackupSchedulerStopsOnCancel(t *testing.T) {
	be := newBkEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { be.bk.RunScheduler(ctx, 5*time.Millisecond); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func TestBackupRecoversInterruptedRuns(t *testing.T) {
	be := newBkEnv(t)
	j := be.job(t, nil)
	be.bk.db.Exec(`INSERT INTO backup_runs (job_id, domain, source, status, started_at, restore_status) VALUES (?, 'example.com', 'manual', 'running', 1, 'running')`, j["id"])
	NewBackups(be.bk.db, be.h, nil, func() time.Time { return be.clock })
	_, out := be.req(t, "GET", "/api/v1/backups/runs", nil)
	r := out["data"].([]any)[0].(map[string]any)
	if r["status"] != "failed" || r["error"] != "interrupted" || r["restore_status"] != "failed" {
		t.Fatalf("run %v", r)
	}
}

func TestBackupsLegacyFallback(t *testing.T) {
	be := newBkEnv(t)
	sealed, err := be.bk.sealer.Seal([]byte("legacy-target-pass"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := be.bk.open(sealed)
	if err != nil || got != "legacy-target-pass" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestBackupsDomainOrchestration(t *testing.T) {
	te := newTgEnv(t)
	ctx := context.Background()

	// Target lifecycle through Backups domain methods (no HTTP).
	tg, err := te.bk.CreateTarget(targetReq{
		Name:    "s3-direct",
		Type:    helper.TargetS3,
		Config:  helper.TargetSpec{Endpoint: "s3.example.com", Bucket: "backups", AccessKey: "AKID"},
		Secrets: helper.TargetSecrets{SecretKey: "SK-1"},
	})
	if err != nil || !tg.SecretSet || tg.Type != helper.TargetS3 {
		t.Fatalf("CreateTarget: tg=%+v err=%v", tg, err)
	}
	res, err := te.bk.TestTarget(ctx, targetTestReq{
		ID:     &tg.ID,
		Type:   helper.TargetS3,
		Config: helper.TargetSpec{Endpoint: "s3.example.com", Bucket: "backups", AccessKey: "AKID"},
	})
	if err != nil || !res.OK {
		t.Fatalf("TestTarget: res=%+v err=%v", res, err)
	}

	// Job creation, manual runs, retention pruning, and busy guard without HTTP.
	j, err := te.bk.CreateJob(jobReq{SiteID: mustInt(te.siteID), Schedule: "@daily", KeepLast: 1})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	te.bk.busy.Store(true)
	if _, err := te.bk.RunJob(j.ID); !errors.Is(err, errBusy) {
		t.Fatalf("expected errBusy, got %v", err)
	}
	te.bk.busy.Store(false)

	r1, err := te.bk.RunJob(j.ID)
	if err != nil || r1.Status != "running" {
		t.Fatalf("RunJob 1: r=%+v err=%v", r1, err)
	}
	te.bk.Wait()
	te.clock = te.clock.Add(time.Hour)
	if _, err := te.bk.RunJob(j.ID); err != nil {
		t.Fatalf("RunJob 2: %v", err)
	}
	te.bk.Wait()
	runs, total, err := te.bk.ListRuns(api.ListQuery{Page: 1, PerPage: 10, Sort: api.Sort{Field: "started_at", Desc: true}})
	if err != nil || total != 1 || len(runs) != 1 {
		t.Fatalf("ListRuns after keep_last=1 prune: total=%d runs=%+v err=%v", total, runs, err)
	}
	if len(te.deleted) != 1 {
		t.Fatalf("expected 1 pruned archive, got %v", te.deleted)
	}
	if err := te.bk.DeleteTarget(tg.ID); err != nil {
		t.Fatalf("DeleteTarget: %v", err)
	}
}
