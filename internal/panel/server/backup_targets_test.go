package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"meow/internal/panel/helper"
)

const (
	tgSecret = "SK-very-secret-value"
	tgPass   = "correct horse battery"
	tgPrint  = "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
)

// tgEnv adds scripted remote actions to a backup env; no network involved.
type tgEnv struct {
	*bkEnv
	pushed  []helper.BackupPushArgs
	pulled  []helper.BackupPullArgs
	rdel    []helper.BackupRemoteDeleteArgs
	tested  []helper.TargetTestArgs
	order   []string
	pushSum string // "" = echo the archive's checksum
}

func newTgEnv(t *testing.T) *tgEnv {
	be := newBkEnv(t)
	te := &tgEnv{bkEnv: be}
	prev := be.h.on
	be.h.on = func(action string, args any) (any, bool) {
		te.order = append(te.order, action)
		switch action {
		case helper.ActionBackupPush:
			a := args.(helper.BackupPushArgs)
			te.pushed = append(te.pushed, a)
			sum := "abc"
			if te.pushSum != "" {
				sum = te.pushSum
			}
			return helper.BackupPushResult{Name: a.ID + ".tar.zst.age", Size: 1000 + int64(be.n), SHA256: sum}, true
		case helper.ActionBackupPull:
			te.pulled = append(te.pulled, args.(helper.BackupPullArgs))
			return helper.BackupPullResult{}, true
		case helper.ActionBackupRemoteDelete:
			te.rdel = append(te.rdel, args.(helper.BackupRemoteDeleteArgs))
			return struct{}{}, true
		case helper.ActionBackupTargetTest:
			a := args.(helper.TargetTestArgs)
			te.tested = append(te.tested, a)
			if a.Target.Type == helper.TargetSFTP && a.Target.HostKey == "" {
				return helper.TargetTestResult{Fingerprint: tgPrint}, true
			}
			return helper.TargetTestResult{Fingerprint: a.Target.HostKey, Pinned: a.Target.Type == helper.TargetSFTP, Writable: true}, true
		}
		return prev(action, args)
	}
	return te
}

func s3Body(over map[string]any) map[string]any {
	b := map[string]any{"name": "offsite", "type": "s3",
		"config":  map[string]any{"endpoint": "s3.example.com", "region": "eu-1", "bucket": "backups", "prefix": "lemp", "access_key": "AKID", "path_style": true},
		"secrets": map[string]any{"secret_key": tgSecret}}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func sftpBody(over map[string]any) map[string]any {
	b := map[string]any{"name": "nas", "type": "sftp",
		"config":  map[string]any{"host": "nas.example.com", "user": "bk", "dir": "/srv/bk", "host_key": tgPrint},
		"secrets": map[string]any{"password": "pw-123"}}
	for k, v := range over {
		b[k] = v
	}
	return b
}

func (te *tgEnv) target(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	code, out := te.req(t, "POST", "/api/v1/backup-targets", body)
	if code != 201 {
		t.Fatalf("create target %d %v", code, out)
	}
	return out["data"].(map[string]any)
}

func TestBackupTargetsRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"POST", "/test"}, {"PUT", "/1"}, {"DELETE", "/1"}} {
		if res, _ := do(t, se.app, r[0], "/api/v1/backup-targets"+r[1], "{}", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
}

func TestBackupTargetCRUDNeverReturnsSecrets(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	id := fmt.Sprint(tg["id"])
	if tg["secret_set"] != true || tg["type"] != "s3" || tg["config"].(map[string]any)["bucket"] != "backups" {
		t.Fatalf("target %v", tg)
	}
	var secret []byte
	te.bk.db.QueryRow(`SELECT secret FROM backup_targets`).Scan(&secret)
	var cfg string
	te.bk.db.QueryRow(`SELECT config FROM backup_targets`).Scan(&cfg)
	if len(secret) == 0 || strings.Contains(string(secret), tgSecret) || strings.Contains(cfg, tgSecret) {
		t.Fatal("secret stored in the clear")
	}
	for _, url := range []string{"/api/v1/backup-targets", "/api/v1/backup-targets"} {
		_, out := te.req(t, "GET", url, nil)
		if b, _ := json.Marshal(out); strings.Contains(string(b), tgSecret) || strings.Contains(string(b), "secret_key") {
			t.Fatalf("list echoes secret: %s", b)
		}
	}
	if b, _ := json.Marshal(tg); strings.Contains(string(b), tgSecret) {
		t.Fatal("create echoes secret")
	}

	bad := []map[string]any{
		{"name": ""}, {"type": "ftp"},
		{"config": map[string]any{"endpoint": "https://s3.example.com", "bucket": "backups", "access_key": "a"}},
		{"config": map[string]any{"endpoint": "u:p@s3.example.com", "bucket": "backups", "access_key": "a"}},
		{"config": map[string]any{"endpoint": "s3.example.com", "bucket": "backups", "prefix": "../x", "access_key": "a"}},
		{"config": map[string]any{"endpoint": "s3.example.com", "bucket": "backups", "access_key": "a", "host": "x.example.com"}},
		{"secrets": map[string]any{}},
		{"type": "sftp", "config": map[string]any{"host": "nas.example.com", "user": "bk", "dir": "/x"}, "secrets": map[string]any{"password": "p"}}, // no host key
		{"type": "sftp", "config": map[string]any{"host": "nas.example.com", "user": "bk", "dir": "/x", "host_key": tgPrint}, "secrets": map[string]any{"password": "p", "private_key": "-----BEGIN X"}},
	}
	for i, o := range bad {
		if code, out := te.req(t, "POST", "/api/v1/backup-targets", s3Body(o)); code != 422 {
			t.Errorf("bad[%d] %v: %d %v", i, o, code, out)
		}
	}
	if code, _ := te.req(t, "POST", "/api/v1/backup-targets", s3Body(nil)); code != 422 { // duplicate name
		t.Errorf("duplicate name: %d", code)
	}
	if len(te.tested)+len(te.pushed) != 0 {
		t.Fatal("helper called")
	}

	// Update with empty secrets keeps the stored one; a name/config change applies.
	body := s3Body(map[string]any{"name": "offsite2", "secrets": map[string]any{}})
	body["config"].(map[string]any)["bucket"] = "other"
	code, out := te.req(t, "PUT", "/api/v1/backup-targets/"+id, body)
	if code != 200 || out["data"].(map[string]any)["name"] != "offsite2" {
		t.Fatalf("update %d %v", code, out)
	}
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": mustInt(id)})
	te.run(t, j["id"])
	if len(te.pushed) != 1 || te.pushed[0].Target.SecretKey != tgSecret || te.pushed[0].Target.Bucket != "other" || te.pushed[0].Target.AccessKey != "AKID" {
		t.Fatalf("push spec %+v", te.pushed)
	}
	// Replacing the secret works too.
	body["secrets"] = map[string]any{"secret_key": "new-secret"}
	if code, _ = te.req(t, "PUT", "/api/v1/backup-targets/"+id, body); code != 200 {
		t.Fatal(code)
	}
	te.run(t, j["id"])
	if te.pushed[1].Target.SecretKey != "new-secret" {
		t.Fatalf("secret not replaced: %+v", te.pushed[1].Target)
	}
	if code, _ = te.req(t, "PUT", "/api/v1/backup-targets/999", body); code != 404 {
		t.Errorf("missing %d", code)
	}
	// Type cannot change while in use; the target cannot be deleted while in use.
	if code, _ = te.req(t, "PUT", "/api/v1/backup-targets/"+id, sftpBody(nil)); code != 422 {
		t.Errorf("type change in use: %d", code)
	}
	if code, _ = te.req(t, "DELETE", "/api/v1/backup-targets/"+id, nil); code != 409 {
		t.Errorf("delete in use: %d", code)
	}
	free := te.target(t, sftpBody(nil))
	if code, _ = te.req(t, "DELETE", fmt.Sprintf("/api/v1/backup-targets/%v", free["id"]), nil); code != 200 {
		t.Errorf("delete free: %d", code)
	}
	// Switching an sftp target from password to key drops the password.
	sf := te.target(t, sftpBody(map[string]any{"name": "nas2"}))
	code, out = te.req(t, "PUT", fmt.Sprintf("/api/v1/backup-targets/%v", sf["id"]), sftpBody(map[string]any{"name": "nas2",
		"secrets": map[string]any{"private_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n"}}))
	if code != 200 {
		t.Fatalf("switch auth %d %v", code, out)
	}
	spec, err := te.bk.targetSpec(mustInt(fmt.Sprint(sf["id"])))
	if err != nil || spec.Password != "" || !strings.HasPrefix(spec.PrivateKey, "-----BEGIN") {
		t.Fatalf("spec %+v %v", spec, err)
	}
}

func TestBackupTargetTest(t *testing.T) {
	te := newTgEnv(t)
	post := func(body map[string]any) map[string]any {
		code, out := te.req(t, "POST", "/api/v1/backup-targets/test", body)
		if code != 200 {
			t.Fatalf("test %d %v", code, out)
		}
		return out["data"].(map[string]any)
	}
	// unsaved s3
	if d := post(s3Body(nil)); d["ok"] != true || len(te.tested) != 1 || te.tested[0].Target.SecretKey != tgSecret {
		t.Fatalf("%v %+v", d, te.tested)
	}
	// unpinned sftp: fingerprint comes back for trust-on-first-use
	body := sftpBody(nil)
	delete(body["config"].(map[string]any), "host_key")
	d := post(body)
	if d["fingerprint"] != tgPrint || d["ok"] != false || d["pinned"] != false {
		t.Fatalf("%v", d)
	}
	// pinned
	if d = post(sftpBody(nil)); d["ok"] != true || d["pinned"] != true {
		t.Fatalf("%v", d)
	}
	// saved target supplies its secrets
	tg := te.target(t, s3Body(nil))
	body = s3Body(map[string]any{"id": tg["id"], "secrets": map[string]any{}})
	if d = post(body); d["ok"] != true || te.tested[len(te.tested)-1].Target.SecretKey != tgSecret {
		t.Fatalf("%v", d)
	}
	// helper failure surfaces as a token only
	te.h.fail[helper.ActionBackupTargetTest] = &helper.Error{Code: helper.CodeAuthFailed, Message: "AKID rejected by 10.0.0.1"}
	d = post(s3Body(nil))
	if d["ok"] != false || d["error"] != "auth_failed" || strings.Contains(fmt.Sprint(d), "10.0.0.1") {
		t.Fatalf("%v", d)
	}
	te.h.fail[helper.ActionBackupTargetTest] = errors.New("socket gone")
	if d = post(s3Body(nil)); d["error"] != "helper_unavailable" {
		t.Fatalf("%v", d)
	}
	// invalid specs are rejected before the helper
	n := len(te.tested)
	if code, _ := te.req(t, "POST", "/api/v1/backup-targets/test", s3Body(map[string]any{"config": map[string]any{"endpoint": "http://x", "bucket": "backups", "access_key": "a"}})); code != 422 {
		t.Errorf("invalid: %d", code)
	}
	if len(te.tested) != n {
		t.Fatal("helper called for invalid spec")
	}
}

func TestBackupJobTargetRules(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	for _, o := range []map[string]any{
		{"target_id": tg["id"]}, // needs encryption
		{"target_id": 999, "encrypted": true, "passphrase": tgPass}, // unknown target
		{"keep_local": false}, // needs a target
		{"target_id": tg["id"], "encrypted": false, "keep_local": false}, // still unencrypted
	} {
		body := map[string]any{"site_id": mustInt(te.siteID), "schedule": "@daily", "keep_last": 3}
		for k, v := range o {
			body[k] = v
		}
		if code, out := te.req(t, "POST", "/api/v1/backups/jobs", body); code != 422 {
			t.Errorf("%v: %d %v", o, code, out)
		}
	}
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": tg["id"], "keep_local": false})
	if j["target_name"] != "offsite" || j["keep_local"] != false || j["target_id"] != tg["id"] {
		t.Fatalf("job %v", j)
	}
	if j2 := te.job(t, nil); j2["target_id"] != nil || j2["keep_local"] != true {
		t.Fatalf("plain job %v", j2)
	}
}

func TestBackupPushKeepLocalFalseAndRetention(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": tg["id"], "keep_local": false, "keep_last": 2})

	r1 := te.run(t, j["id"])
	if r1["remote_status"] != "ok" || r1["remote_error"] != "" || r1["local_present"] != false || r1["target_name"] != "offsite" {
		t.Fatalf("run %v", r1)
	}
	if len(te.pushed) != 1 || te.pushed[0].ID != r1["archive_id"] || te.pushed[0].Target.SecretKey != tgSecret || te.pushed[0].Target.Type != "s3" {
		t.Fatalf("push %+v", te.pushed)
	}
	if len(te.deleted) != 1 || te.deleted[0] != r1["archive_id"] {
		t.Fatalf("local delete after verified push: %v", te.deleted)
	}
	// push comes after the local run and before the local delete
	if i := indexOf(te.order, helper.ActionBackupPush); i < indexOf(te.order, helper.ActionBackupRun) || i > indexOf(te.order, helper.ActionBackupDelete) {
		t.Fatalf("order %v", te.order)
	}
	if strings.Contains(fmt.Sprint(r1), tgSecret) {
		t.Fatal("secret in run")
	}

	te.run(t, j["id"])
	te.deleted = nil
	r3 := te.run(t, j["id"]) // keep_last 2: the oldest goes, remotely only (local is already gone)
	if len(te.rdel) != 1 || te.rdel[0].ID != r1["archive_id"] || te.rdel[0].Target.SecretKey != tgSecret {
		t.Fatalf("remote delete %+v", te.rdel)
	}
	for _, d := range te.deleted {
		if d == r1["archive_id"] {
			t.Fatal("deleted a local archive that was already removed")
		}
	}
	_, out := te.req(t, "GET", "/api/v1/backups/runs?per_page=100", nil)
	if n := len(out["data"].([]any)); n != 2 || r3["remote_status"] != "ok" {
		t.Fatalf("runs %d", n)
	}
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func TestBackupPushFailureKeepsLocal(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": tg["id"], "keep_local": false})

	te.h.fail[helper.ActionBackupPush] = &helper.Error{Code: helper.CodeAuthFailed, Message: "AKID bad at 10.0.0.1"}
	r := te.run(t, j["id"])
	if r["status"] != "ok" || r["remote_status"] != "failed" || r["remote_error"] != "auth_failed" || r["local_present"] != true {
		t.Fatalf("run %v", r)
	}
	if len(te.deleted) != 0 {
		t.Fatal("local archive removed without a verified push")
	}
	if strings.Contains(fmt.Sprint(r), "10.0.0.1") {
		t.Fatal("helper text leaked")
	}

	// A checksum mismatch counts as a failed push too.
	delete(te.h.fail, helper.ActionBackupPush)
	te.pushSum = "different"
	r = te.run(t, j["id"])
	if r["remote_status"] != "failed" || r["remote_error"] != "checksum" || len(te.deleted) != 0 {
		t.Fatalf("run %v deleted %v", r, te.deleted)
	}
	// Jobs without a target never push.
	n := len(te.pushed)
	plain := te.job(t, nil)
	if r = te.run(t, plain["id"]); r["remote_status"] != "" || len(te.pushed) != n {
		t.Fatalf("plain run %v", r)
	}
}

func TestBackupRestorePullsMissingArchive(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": tg["id"], "keep_local": false})
	r := te.run(t, j["id"])
	rid := fmt.Sprint(r["id"])
	te.order, te.deleted = nil, nil

	code, out := te.req(t, "POST", "/api/v1/backups/runs/"+rid+"/restore", map[string]any{"files": true})
	if code != 202 {
		t.Fatalf("restore %d %v", code, out)
	}
	te.bk.Wait()
	if len(te.pulled) != 1 || te.pulled[0].ID != r["archive_id"] || te.pulled[0].SHA256 != "abc" || te.pulled[0].Target.SecretKey != tgSecret {
		t.Fatalf("pull %+v", te.pulled)
	}
	if len(te.restore) != 1 || te.restore[0].Passphrase != tgPass {
		t.Fatalf("restore %+v", te.restore)
	}
	// pulled copy is removed again after the restore
	if strings.Join(te.order, ",") != "backup.pull,backup.restore,backup.delete" || len(te.deleted) != 1 {
		t.Fatalf("order %v deleted %v", te.order, te.deleted)
	}
	_, out = te.req(t, "GET", "/api/v1/backups/runs", nil)
	if got := out["data"].([]any)[0].(map[string]any); got["restore_status"] != "ok" || got["local_present"] != false {
		t.Fatalf("run %v", got)
	}

	// pull failure is a token on the run, restore never starts
	te.h.fail[helper.ActionBackupPull] = &helper.Error{Code: helper.CodeUnreachable, Message: "dial 10.0.0.1"}
	te.req(t, "POST", "/api/v1/backups/runs/"+rid+"/restore", map[string]any{"files": true})
	te.bk.Wait()
	_, out = te.req(t, "GET", "/api/v1/backups/runs", nil)
	if got := out["data"].([]any)[0].(map[string]any); got["restore_status"] != "failed" || got["restore_error"] != "unreachable" || len(te.restore) != 1 {
		t.Fatalf("run %v", got)
	}

	// A run whose local copy is gone and which has no remote copy cannot be restored.
	te.bk.db.Exec(`UPDATE backup_runs SET remote_status = 'failed' WHERE id = ?`, r["id"])
	if code, _ = te.req(t, "POST", "/api/v1/backups/runs/"+rid+"/restore", map[string]any{"files": true}); code != 422 {
		t.Errorf("no copy anywhere: %d", code)
	}
}

func TestBackupRestoreFallsBackToPullWhenLocalVanished(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": tg["id"]})
	r := te.run(t, j["id"])
	if r["local_present"] != true {
		t.Fatalf("run %v", r)
	}
	te.order = nil
	te.h.fail[helper.ActionBackupRestore] = &helper.Error{Code: helper.CodeNotFound, Message: "backup not found"}
	prev := te.h.on
	te.h.on = func(action string, args any) (any, bool) {
		if action == helper.ActionBackupPull {
			delete(te.h.fail, helper.ActionBackupRestore) // the pull brings the file back
		}
		return prev(action, args)
	}
	te.req(t, "POST", fmt.Sprintf("/api/v1/backups/runs/%v/restore", r["id"]), map[string]any{"files": true})
	te.bk.Wait()
	// (the first, failing restore is answered by the fake before it is recorded)
	if strings.Join(te.order, ",") != "backup.pull,backup.restore" {
		t.Fatalf("order %v", te.order)
	}
	_, out := te.req(t, "GET", "/api/v1/backups/runs", nil)
	if got := out["data"].([]any)[0].(map[string]any); got["restore_status"] != "ok" {
		t.Fatalf("run %v", got)
	}
}

func TestBackupDeleteRunDeletesRemoteCopy(t *testing.T) {
	te := newTgEnv(t)
	tg := te.target(t, s3Body(nil))
	j := te.job(t, map[string]any{"encrypted": true, "passphrase": tgPass, "target_id": tg["id"], "keep_local": false})
	r := te.run(t, j["id"])
	if code, out := te.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/runs/%v", r["id"]), nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if len(te.rdel) != 1 || te.rdel[0].ID != r["archive_id"] {
		t.Fatalf("remote delete %+v", te.rdel)
	}
	// A failing remote delete keeps the run so it can be retried.
	r = te.run(t, j["id"])
	te.h.fail[helper.ActionBackupRemoteDelete] = &helper.Error{Code: helper.CodeUnreachable}
	if code, _ := te.req(t, "DELETE", fmt.Sprintf("/api/v1/backups/runs/%v", r["id"]), nil); code != 502 {
		t.Fatalf("%d", code)
	}
	_, out := te.req(t, "GET", "/api/v1/backups/runs", nil)
	if len(out["data"].([]any)) != 1 {
		t.Fatal("run removed although the remote copy is still there")
	}
}
