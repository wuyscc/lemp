package server

import (
	"fmt"
	"testing"
)

func s3Body(over map[string]any) map[string]any {
	b := map[string]any{
		"name":    "offsite",
		"type":    "s3",
		"config":  map[string]any{"endpoint": "s3.example.com", "region": "eu-1", "bucket": "backups", "prefix": "lemp", "access_key": "AKID", "path_style": true},
		"secrets": map[string]any{"secret_key": "SK-very-secret-value"},
	}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func TestBackupTargetsRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"POST", "/test"}, {"PUT", "/1"}, {"DELETE", "/1"}} {
		if res, _ := do(t, se.app, r[0], "/api/v1/backup-targets"+r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
}

func TestBackupTargetHTTPContract(t *testing.T) {
	be := newBkEnv(t)

	// Validation -> 422
	if code, _ := be.req(t, "POST", "/api/v1/backup-targets", s3Body(map[string]any{"type": "ftp"})); code != 422 {
		t.Fatalf("bad type: %d", code)
	}
	if code, _ := be.req(t, "POST", "/api/v1/backup-targets", s3Body(map[string]any{"name": ""})); code != 422 {
		t.Fatalf("empty name: %d", code)
	}

	// Create -> 201
	code, out := be.req(t, "POST", "/api/v1/backup-targets", s3Body(nil))
	if code != 201 {
		t.Fatalf("create target: %d %v", code, out)
	}
	tid := fmt.Sprint(out["data"].(map[string]any)["id"])

	// List -> 200, invalid sort -> 422
	if code, out = be.req(t, "GET", "/api/v1/backup-targets", nil); code != 200 || out["meta"].(map[string]any)["total"] != 1.0 {
		t.Fatalf("list targets: %d %v", code, out)
	}
	if code, _ = be.req(t, "GET", "/api/v1/backup-targets?sort=secret", nil); code != 422 {
		t.Fatalf("bad sort: %d", code)
	}

	// TestTarget -> 200 / 422
	if code, out = be.req(t, "POST", "/api/v1/backup-targets/test", s3Body(nil)); code != 200 || out["data"].(map[string]any)["ok"] != true {
		t.Fatalf("test target: %d %v", code, out)
	}
	if code, _ = be.req(t, "POST", "/api/v1/backup-targets/test", s3Body(map[string]any{"config": map[string]any{"endpoint": "http://x", "bucket": "b", "access_key": "a"}})); code != 422 {
		t.Fatalf("invalid test target: %d", code)
	}

	// Update -> 200 / 404
	if code, _ = be.req(t, "PUT", "/api/v1/backup-targets/"+tid, s3Body(map[string]any{"name": "offsite2"})); code != 200 {
		t.Fatalf("update target: %d", code)
	}
	if code, _ = be.req(t, "PUT", "/api/v1/backup-targets/999", s3Body(nil)); code != 404 {
		t.Fatalf("update missing: %d", code)
	}

	// Delete in use -> 409; free -> 200; missing -> 404
	if code, _ := be.req(t, "POST", "/api/v1/backups/jobs", map[string]any{
		"site_id":    mustInt(be.siteID),
		"schedule":   "@daily",
		"keep_last":  3,
		"encrypted":  true,
		"passphrase": "correct horse battery",
		"target_id":  mustInt(tid),
	}); code != 201 {
		t.Fatalf("create job: %d", code)
	}
	if code, _ = be.req(t, "DELETE", "/api/v1/backup-targets/"+tid, nil); code != 409 {
		t.Fatalf("delete in use: %d", code)
	}
	if code, out = be.req(t, "POST", "/api/v1/backup-targets", s3Body(map[string]any{"name": "free"})); code != 201 {
		t.Fatalf("create free: %d %v", code, out)
	}
	freeID := fmt.Sprint(out["data"].(map[string]any)["id"])
	if code, _ = be.req(t, "DELETE", "/api/v1/backup-targets/"+freeID, nil); code != 200 {
		t.Fatalf("delete free: %d", code)
	}
	if code, _ = be.req(t, "DELETE", "/api/v1/backup-targets/"+freeID, nil); code != 404 {
		t.Fatalf("delete again: %d", code)
	}
}
