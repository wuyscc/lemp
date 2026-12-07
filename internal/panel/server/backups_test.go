package server

import (
	"fmt"
	"strconv"
	"testing"

	"meow/internal/panel/helper/rpc"
)

type bkEnv struct {
	*siteEnv
	siteID string
	n      int
}

func newBkEnv(t *testing.T) *bkEnv {
	t.Helper()
	se, id := newFileEnv(t)
	be := &bkEnv{siteEnv: se, siteID: id}
	se.h.on = func(action string, args any) (any, bool) {
		switch action {
		case rpc.ActionBackupRun:
			a := args.(rpc.BackupRunArgs)
			be.n++
			return rpc.BackupInfo{
				ID:     fmt.Sprintf("example.com_20260310T120000Z_%08x", be.n),
				Domain: a.Domain,
				Size:   1000 + int64(be.n),
				SHA256: "abc",
			}, true
		case rpc.ActionBackupDelete:
			return struct{}{}, true
		case rpc.ActionBackupRestore:
			return rpc.BackupRestoreResult{DBs: []string{}}, true
		case rpc.ActionBackupTargetTest:
			return rpc.TargetTestResult{Writable: true}, true
		}
		return nil, false
	}
	return be
}

func mustInt(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func TestBackupsRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{
		{"GET", "/jobs"}, {"POST", "/jobs"}, {"PUT", "/jobs/1"}, {"DELETE", "/jobs/1"}, {"POST", "/jobs/1/run"},
		{"GET", "/runs"}, {"POST", "/runs/1/restore"}, {"DELETE", "/runs/1"},
	} {
		if res, _ := do(t, se.app, r[0], "/api/v1/backups"+r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
}

func TestBackupHTTPContract(t *testing.T) {
	be := newBkEnv(t)

	// Bind validation -> 422
	if code, _ := be.req(t, "POST", "/api/v1/backups/jobs", map[string]any{"site_id": mustInt(be.siteID), "schedule": "@reboot", "keep_last": 3}); code != 422 {
		t.Fatalf("bad schedule: %d", code)
	}
	// Domain validation -> 422 with fields
	if code, out := be.req(t, "POST", "/api/v1/backups/jobs", map[string]any{"site_id": 999, "schedule": "@daily", "keep_last": 3}); code != 422 {
		t.Fatalf("missing site: %d %v", code, out)
	}

	// Create -> 201
	code, out := be.req(t, "POST", "/api/v1/backups/jobs", map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 3})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	jid := fmt.Sprint(out["data"].(map[string]any)["id"])

	// ListJobs + ParseList error -> 200 / 422
	if code, out = be.req(t, "GET", "/api/v1/backups/jobs", nil); code != 200 || out["meta"].(map[string]any)["total"] != 1.0 {
		t.Fatalf("list jobs: %d %v", code, out)
	}
	if code, _ = be.req(t, "GET", "/api/v1/backups/jobs?sort=secret", nil); code != 422 {
		t.Fatalf("bad sort: %d", code)
	}

	// Update -> 200 / 404
	if code, _ = be.req(t, "PUT", "/api/v1/backups/jobs/"+jid, map[string]any{"site_id": mustInt(be.siteID), "schedule": "0 3 * * *", "keep_last": 5}); code != 200 {
		t.Fatalf("update: %d", code)
	}
	if code, _ = be.req(t, "PUT", "/api/v1/backups/jobs/999", map[string]any{"site_id": mustInt(be.siteID), "schedule": "@daily", "keep_last": 1}); code != 404 {
		t.Fatalf("update missing: %d", code)
	}

	// RunJob -> 202 and ErrBusy -> 409
	be.bk.SetBusy(true)
	if code, _ = be.req(t, "POST", "/api/v1/backups/jobs/"+jid+"/run", nil); code != 409 {
		t.Fatalf("busy: %d", code)
	}
	be.bk.SetBusy(false)
	code, out = be.req(t, "POST", "/api/v1/backups/jobs/"+jid+"/run", nil)
	if code != 202 {
		t.Fatalf("run: %d %v", code, out)
	}
	be.bk.Wait()
	rid := fmt.Sprint(out["data"].(map[string]any)["id"])

	// ListRuns + filter error -> 200 / 422
	if code, out = be.req(t, "GET", "/api/v1/backups/runs?filter[status]=ok", nil); code != 200 || out["meta"].(map[string]any)["total"] != 1.0 {
		t.Fatalf("list runs: %d %v", code, out)
	}
	if code, _ = be.req(t, "GET", "/api/v1/backups/runs?filter[status]=bogus", nil); code != 422 {
		t.Fatalf("bad filter: %d", code)
	}

	// Restore -> 202, missing -> 404
	if code, _ = be.req(t, "POST", "/api/v1/backups/runs/999/restore", map[string]any{"files": true}); code != 404 {
		t.Fatalf("restore missing: %d", code)
	}
	if code, _ = be.req(t, "POST", "/api/v1/backups/runs/"+rid+"/restore", map[string]any{"files": true}); code != 202 {
		t.Fatalf("restore: %d", code)
	}
	be.bk.Wait()

	// DeleteRun helper failure -> 502, success -> 200, missing -> 404
	be.h.fail[rpc.ActionBackupDelete] = &rpc.Error{Code: rpc.CodeIO, Message: "x"}
	if code, _ = be.req(t, "DELETE", "/api/v1/backups/runs/"+rid, nil); code != 502 {
		t.Fatalf("delete run io error: %d", code)
	}
	delete(be.h.fail, rpc.ActionBackupDelete)
	if code, _ = be.req(t, "DELETE", "/api/v1/backups/runs/"+rid, nil); code != 200 {
		t.Fatalf("delete run: %d", code)
	}
	if code, _ = be.req(t, "DELETE", "/api/v1/backups/runs/"+rid, nil); code != 404 {
		t.Fatalf("delete run again: %d", code)
	}

	// DeleteJob -> 200 / 404
	if code, _ = be.req(t, "DELETE", "/api/v1/backups/jobs/"+jid, nil); code != 200 {
		t.Fatalf("delete job: %d", code)
	}
	if code, _ = be.req(t, "DELETE", "/api/v1/backups/jobs/"+jid, nil); code != 404 {
		t.Fatalf("delete job again: %d", code)
	}
}
