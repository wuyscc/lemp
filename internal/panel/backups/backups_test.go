package backups

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/secrets"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

const (
	tgSecret = "SK-very-secret-value"
	tgPass   = "correct horse battery"
	tgPrint  = "SHA256:abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQ"
)

type stubHelper struct{}

func (stubHelper) Call(context.Context, string, any, any) error { return nil }

type scriptedHelper struct {
	fail    map[string]error
	on      func(action string, args any) (any, bool)
	runs    []rpc.BackupRunArgs
	deleted []string
	restore []rpc.BackupRestoreArgs
	pushed  []rpc.BackupPushArgs
	pulled  []rpc.BackupPullArgs
	rdel    []rpc.BackupRemoteDeleteArgs
	tested  []rpc.TargetTestArgs
	order   []string
	pushSum string
	n       int
}

func decodeOut(res, out any) error {
	if out == nil {
		return nil
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (h *scriptedHelper) Call(_ context.Context, action string, args any, out any) error {
	h.order = append(h.order, action)
	if err := h.fail[action]; err != nil {
		return err
	}
	if h.on != nil {
		if res, ok := h.on(action, args); ok {
			return decodeOut(res, out)
		}
	}
	switch action {
	case rpc.ActionBackupRun:
		a := args.(rpc.BackupRunArgs)
		h.runs = append(h.runs, a)
		h.n++
		return decodeOut(rpc.BackupInfo{
			ID:        fmt.Sprintf("example.com_20260310T120000Z_%08x", h.n),
			Domain:    a.Domain,
			Size:      1000 + int64(h.n),
			SHA256:    "abc",
			Encrypted: a.Passphrase != "",
		}, out)
	case rpc.ActionBackupDelete:
		h.deleted = append(h.deleted, args.(rpc.BackupIDArgs).ID)
		return nil
	case rpc.ActionBackupRestore:
		h.restore = append(h.restore, args.(rpc.BackupRestoreArgs))
		return decodeOut(rpc.BackupRestoreResult{DBs: []string{}}, out)
	case rpc.ActionBackupPush:
		a := args.(rpc.BackupPushArgs)
		h.pushed = append(h.pushed, a)
		sum := "abc"
		if h.pushSum != "" {
			sum = h.pushSum
		}
		return decodeOut(rpc.BackupPushResult{
			Name:   a.ID + ".tar.zst.age",
			Size:   1000 + int64(h.n),
			SHA256: sum,
		}, out)
	case rpc.ActionBackupPull:
		h.pulled = append(h.pulled, args.(rpc.BackupPullArgs))
		return decodeOut(rpc.BackupPullResult{}, out)
	case rpc.ActionBackupRemoteDelete:
		h.rdel = append(h.rdel, args.(rpc.BackupRemoteDeleteArgs))
		return nil
	case rpc.ActionBackupTargetTest:
		a := args.(rpc.TargetTestArgs)
		h.tested = append(h.tested, a)
		if a.Target.Type == rpc.TargetSFTP && a.Target.HostKey == "" {
			return decodeOut(rpc.TargetTestResult{Fingerprint: tgPrint}, out)
		}
		return decodeOut(rpc.TargetTestResult{
			Fingerprint: a.Target.HostKey,
			Pinned:      a.Target.Type == rpc.TargetSFTP,
			Writable:    true,
		}, out)
	}
	return nil
}

type bkTestEnv struct {
	db     *sql.DB
	bk     *Backups
	h      *scriptedHelper
	sealer *secrets.Sealer
	clock  time.Time
	siteID int64
}

func newBkTestEnv(t *testing.T) *bkTestEnv {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sealer := &secrets.Sealer{Path: filepath.Join(dir, "backup.key")}
	h := &scriptedHelper{fail: map[string]error{}}
	env := &bkTestEnv{
		db:     db,
		h:      h,
		sealer: sealer,
		clock:  time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC),
	}
	env.bk = NewBackups(db, rpc.NewClientWithCaller(h), sealer, func() time.Time { return env.clock })
	res, err := db.Exec(`INSERT INTO sites (domain, status, root, pm, max_children, created_at, updated_at) VALUES ('example.com', 'active', 'public', 'ondemand', 5, 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	env.siteID, _ = res.LastInsertId()
	if _, err := db.Exec(`INSERT INTO databases (name, charset, collation, created_at) VALUES ('shop', 'utf8mb4', 'utf8mb4_unicode_ci', 0)`); err != nil {
		t.Fatal(err)
	}
	return env
}

func (e *bkTestEnv) createJob(t *testing.T, fn func(*JobInput)) *BackupJob {
	t.Helper()
	in := JobInput{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3}
	if fn != nil {
		fn(&in)
	}
	j, err := e.bk.CreateJob(in)
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	return j
}

func (e *bkTestEnv) runJob(t *testing.T, jobID int64) *BackupRun {
	t.Helper()
	r, err := e.bk.RunJob(jobID)
	if err != nil {
		t.Fatalf("RunJob: %v", err)
	}
	e.bk.Wait()
	got, err := e.bk.run(r.ID)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return got
}

func s3Input(fn func(*TargetInput)) TargetInput {
	in := TargetInput{
		Name:    "offsite",
		Type:    rpc.TargetS3,
		Config:  rpc.TargetSpec{Endpoint: "s3.example.com", Region: "eu-1", Bucket: "backups", Prefix: "lemp", AccessKey: "AKID", PathStyle: true},
		Secrets: rpc.TargetSecrets{SecretKey: tgSecret},
	}
	if fn != nil {
		fn(&in)
	}
	return in
}

func sftpInput(fn func(*TargetInput)) TargetInput {
	in := TargetInput{
		Name:    "nas",
		Type:    rpc.TargetSFTP,
		Config:  rpc.TargetSpec{Host: "nas.example.com", User: "bk", Dir: "/srv/bk", HostKey: tgPrint},
		Secrets: rpc.TargetSecrets{Password: "pw-123"},
	}
	if fn != nil {
		fn(&in)
	}
	return in
}

func requireErrKind(t *testing.T, err error, kind ErrorKind, code string) *Error {
	t.Helper()
	var be *Error
	if !errors.As(err, &be) {
		t.Fatalf("expected *backups.Error, got %T: %v", err, err)
	}
	if be.Kind != kind || (code != "" && be.Code != code) {
		t.Fatalf("got kind=%v code=%q (%v), want kind=%v code=%q", be.Kind, be.Code, be, kind, code)
	}
	return be
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

func TestBackupEncryptedNeedsKey(t *testing.T) {
	e := newBkTestEnv(t)
	b := NewBackups(e.db, rpc.NewClientWithCaller(stubHelper{}), nil, time.Now)
	if _, err := b.seal("x"); !errors.Is(err, errNoKey) {
		t.Fatal(err)
	}
	// A wrongly protected key file is refused.
	p := filepath.Join(t.TempDir(), "k")
	os.WriteFile(p, make([]byte, 32), 0o644)
	if _, err := NewBackups(e.db, rpc.NewClientWithCaller(stubHelper{}), &secrets.Sealer{Path: p}, time.Now).seal("x"); err == nil {
		t.Fatal("accepted a world-readable key")
	}
}

func TestBackupsLegacyFallback(t *testing.T) {
	e := newBkTestEnv(t)
	sealed, err := e.sealer.Seal([]byte("legacy-target-pass"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.bk.open(sealed)
	if err != nil || got != "legacy-target-pass" {
		t.Fatalf("got=%q err=%v", got, err)
	}
}

func TestTargetSpecSwitchAuth(t *testing.T) {
	e := newBkTestEnv(t)
	tg, err := e.bk.CreateTarget(TargetInput{
		Name:    "nas2",
		Type:    rpc.TargetSFTP,
		Config:  rpc.TargetSpec{Host: "sftp.example.com", Port: 22, User: "u", Dir: "/backups", HostKey: tgPrint},
		Secrets: rpc.TargetSecrets{Password: "pw"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Switching an sftp target from password to key drops the password.
	if _, err := e.bk.UpdateTarget(tg.ID, TargetInput{
		Name:    "nas2",
		Type:    rpc.TargetSFTP,
		Config:  rpc.TargetSpec{Host: "sftp.example.com", Port: 22, User: "u", Dir: "/backups", HostKey: tgPrint},
		Secrets: rpc.TargetSecrets{PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nabc\n"},
	}); err != nil {
		t.Fatal(err)
	}
	spec, err := e.bk.targetSpec(tg.ID)
	if err != nil || spec.Password != "" || !strings.HasPrefix(spec.PrivateKey, "-----BEGIN") {
		t.Fatalf("spec %+v %v", spec, err)
	}
}

func TestBackupJobCRUD(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, func(in *JobInput) {
		in.Databases = []string{"shop"}
		in.KeepDays = 30
	})
	if j.Domain != "example.com" || !j.Enabled || j.Encrypted || j.LastRun != nil ||
		j.NextRun == nil || j.NextRun.Format(time.RFC3339) != "2026-03-11T00:00:00Z" ||
		fmt.Sprint(j.Databases) != "[shop]" || j.KeepLast != 3 {
		t.Fatalf("job %+v", j)
	}

	bad := []func(*JobInput){
		func(in *JobInput) { in.KeepLast = 0; in.KeepDays = 0 },
		func(in *JobInput) { in.KeepLast = -1 },
		func(in *JobInput) { in.KeepLast = 1000 },
		func(in *JobInput) { in.KeepDays = 99999 },
		func(in *JobInput) { in.Databases = []string{"nope"} },
		func(in *JobInput) { in.Databases = []string{"shop", "shop"} },
		func(in *JobInput) { in.SiteID = 999 },
		func(in *JobInput) { in.Encrypted = true },
		func(in *JobInput) { in.Encrypted = false; in.Passphrase = "long enough passphrase" },
	}
	for i, mutate := range bad {
		in := JobInput{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3}
		mutate(&in)
		if _, err := e.bk.CreateJob(in); err == nil {
			t.Errorf("bad[%d]: expected error", i)
		} else {
			requireErrKind(t, err, KindValidation, "validation_failed")
		}
	}
	if len(e.h.runs) != 0 || len(e.h.deleted) != 0 {
		t.Fatal("helper called")
	}

	f := false
	d, err := e.bk.UpdateJob(j.ID, JobInput{SiteID: e.siteID, Schedule: "0 3 * * *", KeepLast: 5, Enabled: &f})
	if err != nil || d.Schedule != "0 3 * * *" || d.Enabled || d.NextRun != nil || d.KeepLast != 5 {
		t.Fatalf("update %+v %v", d, err)
	}
	if _, err := e.bk.UpdateJob(j.ID, JobInput{SiteID: 999, Schedule: "@daily", KeepLast: 1}); err == nil {
		t.Fatal("expected site change error")
	} else {
		requireErrKind(t, err, KindValidation, "validation_failed")
	}
	if _, err := e.bk.UpdateJob(999, JobInput{SiteID: e.siteID, Schedule: "@daily", KeepLast: 1}); err == nil {
		t.Fatal("expected not found")
	} else {
		requireErrKind(t, err, KindNotFound, "not_found")
	}

	e.createJob(t, func(in *JobInput) { in.Enabled = &f })
	_, total, err := e.bk.ListJobs(ListQuery{SortField: "domain", PerPage: 20})
	if err != nil || total != 2 {
		t.Fatalf("list %d %v", total, err)
	}
	_, total, err = e.bk.ListJobs(ListQuery{Filter: map[string]string{"enabled": "true"}, SortField: "domain", PerPage: 20})
	if err != nil || total != 0 {
		t.Fatalf("filter %d %v", total, err)
	}

	if err := e.bk.DeleteJob(j.ID); err != nil {
		t.Fatalf("delete %v", err)
	}
	requireErrKind(t, e.bk.DeleteJob(j.ID), KindNotFound, "not_found")
}

func TestBackupManualRunAndKeepLast(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, func(in *JobInput) {
		in.Databases = []string{"shop"}
		in.KeepLast = 2
	})
	var ids []string
	for i := 0; i < 3; i++ {
		e.clock = e.clock.Add(time.Hour)
		r := e.runJob(t, j.ID)
		if r.Status != "ok" || r.Source != "manual" || r.ArchiveID == "" || r.Size < 1000 || r.Error != "" {
			t.Fatalf("run %+v", r)
		}
		ids = append(ids, r.ArchiveID)
	}
	if e.h.runs[0].Domain != "example.com" || fmt.Sprint(e.h.runs[0].DBs) != "[shop]" || e.h.runs[0].Passphrase != "" {
		t.Fatalf("args %+v", e.h.runs[0])
	}
	if fmt.Sprint(e.h.deleted) != "["+ids[0]+"]" {
		t.Fatalf("pruned %v, want [%s]", e.h.deleted, ids[0])
	}
	runs, total, err := e.bk.ListRuns(ListQuery{Filter: map[string]string{"status": "ok"}, SortField: "started_at", SortDesc: true, PerPage: 20})
	if err != nil || total != 2 || runs[0].ArchiveID != ids[2] {
		t.Fatalf("runs total=%d runs=%+v err=%v", total, runs, err)
	}
	jobs, _, err := e.bk.ListJobs(ListQuery{SortField: "domain", PerPage: 20})
	if err != nil || jobs[0].LastRun == nil || jobs[0].LastRun.ArchiveID != ids[2] {
		t.Fatalf("last_run %+v err=%v", jobs, err)
	}
}

func TestBackupKeepDays(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, func(in *JobInput) {
		in.KeepLast = 100
		in.KeepDays = 5
	})
	r1 := e.runJob(t, j.ID)
	e.clock = e.clock.Add(3 * 24 * time.Hour)
	e.runJob(t, j.ID)
	if len(e.h.deleted) != 0 {
		t.Fatalf("pruned too early %v", e.h.deleted)
	}
	e.clock = e.clock.Add(4 * 24 * time.Hour) // first is now 7 days old
	e.runJob(t, j.ID)
	if fmt.Sprint(e.h.deleted) != "["+r1.ArchiveID+"]" {
		t.Fatalf("pruned %v", e.h.deleted)
	}
	// The newest archive survives even when it is older than keep_days.
	e.clock = e.clock.Add(30 * 24 * time.Hour)
	e.h.fail[rpc.ActionBackupRun] = &rpc.Error{Code: rpc.CodeIO, Message: "x"}
	e.runJob(t, j.ID)
	_, total, err := e.bk.ListRuns(ListQuery{Filter: map[string]string{"status": "ok"}, SortField: "started_at", SortDesc: true, PerPage: 20})
	if err != nil || total != 2 {
		t.Fatalf("failed run pruned archives: total=%d err=%v", total, err)
	}
}

func TestBackupFailureTokenOnly(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, nil)
	e.h.fail[rpc.ActionBackupRun] = &rpc.Error{Code: rpc.CodeNoSpace, Message: "secret detail /var/backups/lemp"}
	r := e.runJob(t, j.ID)
	if r.Status != "failed" || r.Error != "no_space" || r.ArchiveID != "" || r.FinishedAt == nil {
		t.Fatalf("run %+v", r)
	}
	e.h.fail[rpc.ActionBackupRun] = errors.New("dial unix: no such file")
	if r = e.runJob(t, j.ID); r.Error != "helper_unavailable" {
		t.Fatalf("run %+v", r)
	}
	if len(e.h.deleted) != 0 {
		t.Fatal("pruned on failure")
	}
	// Only the latest MaxFailedRuns failures are kept.
	for i := 0; i < MaxFailedRuns+3; i++ {
		e.runJob(t, j.ID)
	}
	_, total, err := e.bk.ListRuns(ListQuery{Filter: map[string]string{"status": "failed"}, SortField: "started_at", SortDesc: true, PerPage: 100})
	if err != nil || total != MaxFailedRuns {
		t.Fatalf("failed runs total=%d err=%v", total, err)
	}
}

func TestBackupBusy(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, nil)
	e.bk.SetBusy(true)
	if _, err := e.bk.RunJob(j.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy, got %v", err)
	}
	if e.bk.RunDue(context.Background()); len(e.h.runs) != 0 {
		t.Fatal("scheduler ran while busy")
	}
	e.bk.SetBusy(false)
}

func TestBackupEncryptedJob(t *testing.T) {
	e := newBkTestEnv(t)
	const pass = "correct horse battery"
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = pass
	})
	if !j.Encrypted {
		t.Fatalf("job %+v", j)
	}
	if fi, err := os.Stat(e.sealer.Path); err != nil || fi.Mode().Perm() != 0o600 || fi.Size() != 32 {
		t.Fatalf("key file %v %v", fi, err)
	}
	var secret []byte
	e.db.QueryRow(`SELECT secret FROM backup_jobs`).Scan(&secret)
	if len(secret) == 0 || strings.Contains(string(secret), pass) {
		t.Fatalf("secret column %q", secret)
	}

	r := e.runJob(t, j.ID)
	if e.h.runs[0].Passphrase != pass || !r.Encrypted {
		t.Fatalf("run args %+v run %+v", e.h.runs[0], r)
	}

	// Restore falls back to the job's stored passphrase, and prefers one in the request.
	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true}); err != nil {
		t.Fatalf("restore %v", err)
	}
	e.bk.Wait()
	if len(e.h.restore) != 1 || e.h.restore[0].Passphrase != pass {
		t.Fatalf("restore %+v", e.h.restore)
	}
	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true, Passphrase: "another passphrase!"}); err != nil {
		t.Fatalf("restore 2 %v", err)
	}
	e.bk.Wait()
	if e.h.restore[1].Passphrase != "another passphrase!" {
		t.Fatalf("restore %+v", e.h.restore)
	}

	// An update without a passphrase keeps the secret; turning encryption off drops it.
	upd := JobInput{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, Encrypted: true}
	if _, err := e.bk.UpdateJob(j.ID, upd); err != nil {
		t.Fatalf("update %v", err)
	}
	e.runJob(t, j.ID)
	if e.h.runs[1].Passphrase != pass {
		t.Fatal("secret lost on update")
	}
	upd.Encrypted = false
	if _, err := e.bk.UpdateJob(j.ID, upd); err != nil {
		t.Fatalf("disable encryption %v", err)
	}
	e.runJob(t, j.ID)
	if e.h.runs[2].Passphrase != "" {
		t.Fatal("still encrypting")
	}
	e.db.QueryRow(`SELECT secret FROM backup_jobs`).Scan(&secret)
	if len(secret) != 0 {
		t.Fatal("secret kept after disabling encryption")
	}
	// Turning it on again needs a new passphrase.
	upd.Encrypted = true
	_, err := e.bk.UpdateJob(j.ID, upd)
	requireErrKind(t, err, KindValidation, "validation_failed")
}

func TestBackupRestore(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, func(in *JobInput) { in.Databases = []string{"shop"} })
	r := e.runJob(t, j.ID)

	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{}); err == nil {
		t.Fatal("expected error for empty restore input")
	} else {
		requireErrKind(t, err, KindValidation, "validation_failed")
	}
	if _, err := e.bk.RestoreRun(999, RestoreInput{Files: true}); err == nil {
		t.Fatal("expected not found")
	} else {
		requireErrKind(t, err, KindNotFound, "not_found")
	}
	if len(e.h.restore) != 0 {
		t.Fatal("helper called")
	}

	res, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true, DB: true})
	if err != nil || res.RestoreStatus != "running" {
		t.Fatalf("restore %+v %v", res, err)
	}
	e.bk.Wait()
	if len(e.h.restore) != 1 || e.h.restore[0].ID != r.ArchiveID || !e.h.restore[0].Files || !e.h.restore[0].DB {
		t.Fatalf("args %+v", e.h.restore)
	}
	got, err := e.bk.run(r.ID)
	if err != nil || got.RestoreStatus != "ok" || got.RestoredAt == nil || got.RestoreError != "" {
		t.Fatalf("run %+v %v", got, err)
	}

	e.h.fail[rpc.ActionBackupRestore] = &rpc.Error{Code: rpc.CodeBadPassphrase, Message: "leak"}
	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true}); err != nil {
		t.Fatal(err)
	}
	e.bk.Wait()
	got, _ = e.bk.run(r.ID)
	if got.RestoreStatus != "failed" || got.RestoreError != "bad_passphrase" {
		t.Fatalf("run %+v", got)
	}

	// A db restore needs a dump in the archive; a failed run has no archive.
	j2 := e.createJob(t, nil)
	r2 := e.runJob(t, j2.ID)
	_, err = e.bk.RestoreRun(r2.ID, RestoreInput{DB: true})
	requireErrKind(t, err, KindValidation, "validation_failed")

	e.h.fail[rpc.ActionBackupRun] = errors.New("x")
	r3 := e.runJob(t, j2.ID)
	_, err = e.bk.RestoreRun(r3.ID, RestoreInput{Files: true})
	requireErrKind(t, err, KindValidation, "no_archive")

	// Encrypted archive without any passphrase available.
	e.h.fail = map[string]error{}
	je := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = "correct horse battery"
	})
	re := e.runJob(t, je.ID)
	if err := e.bk.DeleteJob(je.ID); err != nil {
		t.Fatal(err)
	}
	_, err = e.bk.RestoreRun(re.ID, RestoreInput{Files: true})
	requireErrKind(t, err, KindValidation, "validation_failed")
}

func TestBackupDeleteRun(t *testing.T) {
	e := newBkTestEnv(t)
	ctx := context.Background()
	j := e.createJob(t, nil)
	r := e.runJob(t, j.ID)
	if err := e.bk.DeleteRun(ctx, r.ID); err != nil {
		t.Fatalf("delete %v", err)
	}
	if fmt.Sprint(e.h.deleted) != "["+r.ArchiveID+"]" {
		t.Fatalf("deleted %v", e.h.deleted)
	}
	requireErrKind(t, e.bk.DeleteRun(ctx, r.ID), KindNotFound, "not_found")

	// An archive that is already gone does not block deleting its row.
	r = e.runJob(t, j.ID)
	e.h.fail[rpc.ActionBackupDelete] = &rpc.Error{Code: rpc.CodeNotFound, Message: "x"}
	if err := e.bk.DeleteRun(ctx, r.ID); err != nil {
		t.Fatalf("missing archive %v", err)
	}
	// Other helper failures keep the row.
	r = e.runJob(t, j.ID)
	e.h.fail[rpc.ActionBackupDelete] = &rpc.Error{Code: rpc.CodeIO, Message: "x"}
	if err := e.bk.DeleteRun(ctx, r.ID); err == nil {
		t.Fatal("deleted row although the archive remains")
	} else {
		requireErrKind(t, err, KindBadGateway, "helper_failed")
	}
	// A running run cannot be deleted.
	e.db.Exec(`UPDATE backup_runs SET status = 'running' WHERE id = ?`, r.ID)
	e.h.fail = map[string]error{}
	if err := e.bk.DeleteRun(ctx, r.ID); !errors.Is(err, ErrBusy) {
		t.Fatalf("expected ErrBusy, got %v", err)
	}
}

func TestBackupDeleteJobKeepsArchives(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, nil)
	e.runJob(t, j.ID)
	if err := e.bk.DeleteJob(j.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.h.deleted) != 0 {
		t.Fatalf("archives deleted: %v", e.h.deleted)
	}
	runs, total, err := e.bk.ListRuns(ListQuery{SortField: "started_at", SortDesc: true, PerPage: 20})
	if err != nil || total != 1 || runs[0].JobID != nil || runs[0].ArchiveID == "" {
		t.Fatalf("runs total=%d runs=%+v err=%v", total, runs, err)
	}
	// Runs filter by site and status.
	_, total, err = e.bk.ListRuns(ListQuery{
		Filter:    map[string]string{"site": fmt.Sprint(e.siteID), "status": "ok"},
		SortField: "started_at",
		SortDesc:  true,
		PerPage:   20,
	})
	if err != nil || total != 1 {
		t.Fatalf("filter total=%d err=%v", total, err)
	}
	for _, f := range []map[string]string{{"status": "bogus"}, {"site": "x"}} {
		_, _, err := e.bk.ListRuns(ListQuery{Filter: f, SortField: "started_at", PerPage: 20})
		requireErrKind(t, err, KindValidation, "validation_failed")
	}
}

func TestBackupScheduler(t *testing.T) {
	e := newBkTestEnv(t)
	ctx := context.Background()
	j := e.createJob(t, nil) // @daily, created 2026-03-10 12:00
	e.bk.RunDue(ctx)
	if len(e.h.runs) != 0 {
		t.Fatal("ran before due")
	}
	e.clock = time.Date(2026, 3, 11, 0, 0, 30, 0, time.UTC)
	e.bk.RunDue(ctx)
	if len(e.h.runs) != 1 {
		t.Fatalf("runs %d", len(e.h.runs))
	}
	e.bk.RunDue(ctx) // same minute: not due again
	if len(e.h.runs) != 1 {
		t.Fatalf("re-ran: %d", len(e.h.runs))
	}
	runs, _, _ := e.bk.ListRuns(ListQuery{SortField: "started_at", SortDesc: true, PerPage: 20})
	if runs[0].Source != "schedule" || runs[0].Status != "ok" {
		t.Fatalf("run %+v", runs[0])
	}
	// Missed days run once, not once per day.
	e.clock = e.clock.Add(5 * 24 * time.Hour)
	e.bk.RunDue(ctx)
	e.bk.RunDue(ctx)
	if len(e.h.runs) != 2 {
		t.Fatalf("catch-up runs %d", len(e.h.runs))
	}
	// A disabled job is skipped; re-enabling does not catch up.
	f, tr := false, true
	e.bk.UpdateJob(j.ID, JobInput{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, Enabled: &f})
	e.clock = e.clock.Add(48 * time.Hour)
	e.bk.RunDue(ctx)
	e.bk.UpdateJob(j.ID, JobInput{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, Enabled: &tr})
	e.bk.RunDue(ctx)
	if len(e.h.runs) != 2 {
		t.Fatalf("ran while disabled: %d", len(e.h.runs))
	}
	// A failing run is recorded and not retried before the next fire time.
	e.clock = e.clock.Add(24 * time.Hour)
	e.h.fail[rpc.ActionBackupRun] = errors.New("boom")
	e.bk.RunDue(ctx)
	e.bk.RunDue(ctx)
	_, total, _ := e.bk.ListRuns(ListQuery{Filter: map[string]string{"status": "failed"}, SortField: "started_at", SortDesc: true, PerPage: 20})
	if total != 1 {
		t.Fatalf("failed total=%d", total)
	}
}

func TestBackupSchedulerStopsOnCancel(t *testing.T) {
	e := newBkTestEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.bk.RunScheduler(ctx, 5*time.Millisecond); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scheduler did not stop")
	}
}

func TestBackupRecoversInterruptedRuns(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, nil)
	e.db.Exec(`INSERT INTO backup_runs (job_id, domain, source, status, started_at, restore_status) VALUES (?, 'example.com', 'manual', 'running', 1, 'running')`, j.ID)
	bk2 := NewBackups(e.db, rpc.NewClientWithCaller(e.h), nil, func() time.Time { return e.clock })
	runs, _, err := bk2.ListRuns(ListQuery{SortField: "started_at", SortDesc: true, PerPage: 20})
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" || runs[0].Error != "interrupted" || runs[0].RestoreStatus != "failed" {
		t.Fatalf("runs %+v err=%v", runs, err)
	}
}

func TestBackupTargetCRUDNeverReturnsSecrets(t *testing.T) {
	e := newBkTestEnv(t)
	tg, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatalf("CreateTarget: %v", err)
	}
	if !tg.SecretSet || tg.Type != "s3" || tg.Config.Bucket != "backups" {
		t.Fatalf("target %+v", tg)
	}
	var secret []byte
	e.db.QueryRow(`SELECT secret FROM backup_targets`).Scan(&secret)
	var cfg string
	e.db.QueryRow(`SELECT config FROM backup_targets`).Scan(&cfg)
	if len(secret) == 0 || strings.Contains(string(secret), tgSecret) || strings.Contains(cfg, tgSecret) {
		t.Fatal("secret stored in the clear")
	}

	bad := []TargetInput{
		s3Input(func(in *TargetInput) { in.Name = "" }),
		s3Input(func(in *TargetInput) { in.Type = "ftp" }),
		s3Input(func(in *TargetInput) {
			in.Config = rpc.TargetSpec{Endpoint: "https://s3.example.com", Bucket: "backups", AccessKey: "a"}
		}),
		s3Input(func(in *TargetInput) {
			in.Config = rpc.TargetSpec{Endpoint: "u:p@s3.example.com", Bucket: "backups", AccessKey: "a"}
		}),
		s3Input(func(in *TargetInput) {
			in.Config = rpc.TargetSpec{Endpoint: "s3.example.com", Bucket: "backups", Prefix: "../x", AccessKey: "a"}
		}),
		s3Input(func(in *TargetInput) {
			in.Config = rpc.TargetSpec{Endpoint: "s3.example.com", Bucket: "backups", AccessKey: "a", Host: "x.example.com"}
		}),
		s3Input(func(in *TargetInput) { in.Secrets = rpc.TargetSecrets{} }),
		{Name: "s1", Type: rpc.TargetSFTP, Config: rpc.TargetSpec{Host: "nas.example.com", User: "bk", Dir: "/x"}, Secrets: rpc.TargetSecrets{Password: "p"}},
		{Name: "s2", Type: rpc.TargetSFTP, Config: rpc.TargetSpec{Host: "nas.example.com", User: "bk", Dir: "/x", HostKey: tgPrint}, Secrets: rpc.TargetSecrets{Password: "p", PrivateKey: "-----BEGIN X"}},
	}
	for i, in := range bad {
		_, err := e.bk.CreateTarget(in)
		requireErrKind(t, err, KindValidation, "validation_failed")
		_ = i
	}
	_, err = e.bk.CreateTarget(s3Input(nil)) // duplicate name
	requireErrKind(t, err, KindValidation, "validation_failed")
	if len(e.h.tested)+len(e.h.pushed) != 0 {
		t.Fatal("helper called")
	}

	// Update with empty secrets keeps the stored one; a name/config change applies.
	upd := s3Input(func(in *TargetInput) {
		in.Name = "offsite2"
		in.Config.Bucket = "other"
		in.Secrets = rpc.TargetSecrets{}
	})
	out, err := e.bk.UpdateTarget(tg.ID, upd)
	if err != nil || out.Name != "offsite2" {
		t.Fatalf("update %+v %v", out, err)
	}
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
	})
	e.runJob(t, j.ID)
	if len(e.h.pushed) != 1 || e.h.pushed[0].Target.SecretKey != tgSecret || e.h.pushed[0].Target.Bucket != "other" || e.h.pushed[0].Target.AccessKey != "AKID" {
		t.Fatalf("push spec %+v", e.h.pushed)
	}
	// Replacing the secret works too.
	upd.Secrets = rpc.TargetSecrets{SecretKey: "new-secret"}
	if _, err := e.bk.UpdateTarget(tg.ID, upd); err != nil {
		t.Fatal(err)
	}
	e.runJob(t, j.ID)
	if e.h.pushed[1].Target.SecretKey != "new-secret" {
		t.Fatalf("secret not replaced: %+v", e.h.pushed[1].Target)
	}
	_, err = e.bk.UpdateTarget(999, upd)
	requireErrKind(t, err, KindNotFound, "not_found")
	// Type cannot change while in use; the target cannot be deleted while in use.
	_, err = e.bk.UpdateTarget(tg.ID, sftpInput(nil))
	requireErrKind(t, err, KindValidation, "validation_failed")
	err = e.bk.DeleteTarget(tg.ID)
	requireErrKind(t, err, KindConflict, "in_use")

	free, err := e.bk.CreateTarget(sftpInput(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.bk.DeleteTarget(free.ID); err != nil {
		t.Fatalf("delete free: %v", err)
	}
}

func TestBackupTargetTest(t *testing.T) {
	e := newBkTestEnv(t)
	ctx := context.Background()
	testInput := func(in TargetInput) TargetTestInput {
		return TargetTestInput{Type: in.Type, Config: in.Config, Secrets: in.Secrets}
	}

	// unsaved s3
	d, err := e.bk.TestTarget(ctx, testInput(s3Input(nil)))
	if err != nil || !d.OK || len(e.h.tested) != 1 || e.h.tested[0].Target.SecretKey != tgSecret {
		t.Fatalf("%+v %+v %v", d, e.h.tested, err)
	}
	// unpinned sftp: fingerprint comes back for trust-on-first-use
	sf := sftpInput(func(in *TargetInput) { in.Config.HostKey = "" })
	d, err = e.bk.TestTarget(ctx, testInput(sf))
	if err != nil || d.Fingerprint != tgPrint || d.OK || d.Pinned {
		t.Fatalf("%+v %v", d, err)
	}
	// pinned
	d, err = e.bk.TestTarget(ctx, testInput(sftpInput(nil)))
	if err != nil || !d.OK || !d.Pinned {
		t.Fatalf("%+v %v", d, err)
	}
	// saved target supplies its secrets
	tg, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	ti := testInput(s3Input(func(in *TargetInput) { in.Secrets = rpc.TargetSecrets{} }))
	ti.ID = &tg.ID
	d, err = e.bk.TestTarget(ctx, ti)
	if err != nil || !d.OK || e.h.tested[len(e.h.tested)-1].Target.SecretKey != tgSecret {
		t.Fatalf("%+v %v", d, err)
	}
	// helper failure surfaces as a token only
	e.h.fail[rpc.ActionBackupTargetTest] = &rpc.Error{Code: rpc.CodeAuthFailed, Message: "AKID rejected by 10.0.0.1"}
	d, err = e.bk.TestTarget(ctx, testInput(s3Input(nil)))
	if err != nil || d.OK || d.Error != "auth_failed" {
		t.Fatalf("%+v %v", d, err)
	}
	e.h.fail[rpc.ActionBackupTargetTest] = errors.New("socket gone")
	d, err = e.bk.TestTarget(ctx, testInput(s3Input(nil)))
	if err != nil || d.Error != "helper_unavailable" {
		t.Fatalf("%+v %v", d, err)
	}
	// invalid specs are rejected before the helper
	n := len(e.h.tested)
	_, err = e.bk.TestTarget(ctx, testInput(s3Input(func(in *TargetInput) {
		in.Config = rpc.TargetSpec{Endpoint: "http://x", Bucket: "backups", AccessKey: "a"}
	})))
	requireErrKind(t, err, KindValidation, "validation_failed")
	if len(e.h.tested) != n {
		t.Fatal("helper called for invalid spec")
	}
}

func TestBackupJobTargetRules(t *testing.T) {
	e := newBkTestEnv(t)
	tg, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	f := false
	var missing int64 = 999
	for _, in := range []JobInput{
		{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, TargetID: &tg.ID},
		{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, TargetID: &missing, Encrypted: true, Passphrase: tgPass},
		{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, KeepLocal: &f},
		{SiteID: e.siteID, Schedule: "@daily", KeepLast: 3, TargetID: &tg.ID, Encrypted: false, KeepLocal: &f},
	} {
		_, err := e.bk.CreateJob(in)
		requireErrKind(t, err, KindValidation, "validation_failed")
	}
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
		in.KeepLocal = &f
	})
	if j.TargetName != "offsite" || j.KeepLocal || j.TargetID == nil || *j.TargetID != tg.ID {
		t.Fatalf("job %+v", j)
	}
	j2 := e.createJob(t, nil)
	if j2.TargetID != nil || !j2.KeepLocal {
		t.Fatalf("plain job %+v", j2)
	}
}

func TestBackupPushKeepLocalFalseAndRetention(t *testing.T) {
	e := newBkTestEnv(t)
	tg, _ := e.bk.CreateTarget(s3Input(nil))
	f := false
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
		in.KeepLocal = &f
		in.KeepLast = 2
	})

	r1 := e.runJob(t, j.ID)
	if r1.RemoteStatus != "ok" || r1.RemoteError != "" || r1.LocalPresent || r1.TargetName != "offsite" {
		t.Fatalf("run %+v", r1)
	}
	if len(e.h.pushed) != 1 || e.h.pushed[0].ID != r1.ArchiveID || e.h.pushed[0].Target.SecretKey != tgSecret || e.h.pushed[0].Target.Type != "s3" {
		t.Fatalf("push %+v", e.h.pushed)
	}
	if len(e.h.deleted) != 1 || e.h.deleted[0] != r1.ArchiveID {
		t.Fatalf("local delete after verified push: %v", e.h.deleted)
	}
	if i := indexOf(e.h.order, rpc.ActionBackupPush); i < indexOf(e.h.order, rpc.ActionBackupRun) || i > indexOf(e.h.order, rpc.ActionBackupDelete) {
		t.Fatalf("order %v", e.h.order)
	}

	e.runJob(t, j.ID)
	e.h.deleted = nil
	r3 := e.runJob(t, j.ID) // keep_last 2: the oldest goes, remotely only (local is already gone)
	if len(e.h.rdel) != 1 || e.h.rdel[0].ID != r1.ArchiveID || e.h.rdel[0].Target.SecretKey != tgSecret {
		t.Fatalf("remote delete %+v", e.h.rdel)
	}
	for _, d := range e.h.deleted {
		if d == r1.ArchiveID {
			t.Fatal("deleted a local archive that was already removed")
		}
	}
	runs, _, _ := e.bk.ListRuns(ListQuery{SortField: "started_at", SortDesc: true, PerPage: 100})
	if len(runs) != 2 || r3.RemoteStatus != "ok" {
		t.Fatalf("runs %d", len(runs))
	}
}

func TestBackupPushFailureKeepsLocal(t *testing.T) {
	e := newBkTestEnv(t)
	tg, _ := e.bk.CreateTarget(s3Input(nil))
	f := false
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
		in.KeepLocal = &f
	})

	e.h.fail[rpc.ActionBackupPush] = &rpc.Error{Code: rpc.CodeAuthFailed, Message: "AKID bad at 10.0.0.1"}
	r := e.runJob(t, j.ID)
	if r.Status != "ok" || r.RemoteStatus != "failed" || r.RemoteError != "auth_failed" || !r.LocalPresent {
		t.Fatalf("run %+v", r)
	}
	if len(e.h.deleted) != 0 {
		t.Fatal("local archive removed without a verified push")
	}

	// A checksum mismatch counts as a failed push too.
	delete(e.h.fail, rpc.ActionBackupPush)
	e.h.pushSum = "different"
	r = e.runJob(t, j.ID)
	if r.RemoteStatus != "failed" || r.RemoteError != rpc.CodeUploadUnverified || r.archive().remote != remoteUnconfirmed || len(e.h.deleted) != 0 {
		t.Fatalf("run %+v deleted %v", r, e.h.deleted)
	}
	if err := e.bk.DeleteRun(t.Context(), r.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.h.rdel) != 1 || e.h.rdel[0].Encrypted == nil || !*e.h.rdel[0].Encrypted {
		t.Fatalf("cleanup should select the encrypted archive: %+v", e.h.rdel)
	}
	// Jobs without a target never push.
	n := len(e.h.pushed)
	plain := e.createJob(t, nil)
	if r = e.runJob(t, plain.ID); r.RemoteStatus != "" || len(e.h.pushed) != n {
		t.Fatalf("plain run %+v", r)
	}
}

func TestBackupRestorePullsMissingArchive(t *testing.T) {
	e := newBkTestEnv(t)
	tg, _ := e.bk.CreateTarget(s3Input(nil))
	f := false
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
		in.KeepLocal = &f
	})
	r := e.runJob(t, j.ID)
	e.h.order, e.h.deleted = nil, nil

	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true}); err != nil {
		t.Fatalf("restore %v", err)
	}
	e.bk.Wait()
	if len(e.h.pulled) != 1 || e.h.pulled[0].ID != r.ArchiveID || e.h.pulled[0].SHA256 != "abc" || e.h.pulled[0].Target.SecretKey != tgSecret {
		t.Fatalf("pull %+v", e.h.pulled)
	}
	if len(e.h.restore) != 1 || e.h.restore[0].Passphrase != tgPass {
		t.Fatalf("restore %+v", e.h.restore)
	}
	if strings.Join(e.h.order, ",") != "backup.pull,backup.restore,backup.delete" || len(e.h.deleted) != 1 {
		t.Fatalf("order %v deleted %v", e.h.order, e.h.deleted)
	}
	got, _ := e.bk.run(r.ID)
	if got.RestoreStatus != "ok" || got.LocalPresent {
		t.Fatalf("run %+v", got)
	}

	// pull failure is a token on the run, restore never starts
	e.h.fail[rpc.ActionBackupPull] = &rpc.Error{Code: rpc.CodeUnreachable, Message: "dial 10.0.0.1"}
	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true}); err != nil {
		t.Fatal(err)
	}
	e.bk.Wait()
	got, _ = e.bk.run(r.ID)
	if got.RestoreStatus != "failed" || got.RestoreError != "unreachable" || len(e.h.restore) != 1 {
		t.Fatalf("run %+v", got)
	}

	// A run whose local copy is gone and which has no remote copy cannot be restored.
	e.db.Exec(`UPDATE backup_runs SET remote_status = 'failed' WHERE id = ?`, r.ID)
	_, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true})
	requireErrKind(t, err, KindValidation, "no_archive")
}

func TestBackupRestoreFallsBackToPullWhenLocalVanished(t *testing.T) {
	e := newBkTestEnv(t)
	tg, _ := e.bk.CreateTarget(s3Input(nil))
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
	})
	r := e.runJob(t, j.ID)
	if !r.LocalPresent {
		t.Fatalf("run %+v", r)
	}
	e.h.order = nil
	e.h.fail[rpc.ActionBackupRestore] = &rpc.Error{Code: rpc.CodeNotFound, Message: "backup not found"}
	e.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionBackupPull {
			delete(e.h.fail, rpc.ActionBackupRestore)
		}
		return nil, false
	}
	if _, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true}); err != nil {
		t.Fatal(err)
	}
	e.bk.Wait()
	if strings.Join(e.h.order, ",") != "backup.restore,backup.pull,backup.restore" {
		t.Fatalf("order %v", e.h.order)
	}
	got, _ := e.bk.run(r.ID)
	if got.RestoreStatus != "ok" {
		t.Fatalf("run %+v", got)
	}
}

func TestBackupDeleteRunDeletesRemoteCopy(t *testing.T) {
	e := newBkTestEnv(t)
	ctx := context.Background()
	tg, _ := e.bk.CreateTarget(s3Input(nil))
	f := false
	j := e.createJob(t, func(in *JobInput) {
		in.Encrypted = true
		in.Passphrase = tgPass
		in.TargetID = &tg.ID
		in.KeepLocal = &f
	})
	r := e.runJob(t, j.ID)
	if err := e.bk.DeleteRun(ctx, r.ID); err != nil {
		t.Fatalf("DeleteRun: %v", err)
	}
	if len(e.h.rdel) != 1 || e.h.rdel[0].ID != r.ArchiveID {
		t.Fatalf("remote delete %+v", e.h.rdel)
	}
	// A failing remote delete keeps the run so it can be retried.
	r = e.runJob(t, j.ID)
	e.h.fail[rpc.ActionBackupRemoteDelete] = &rpc.Error{Code: rpc.CodeUnreachable}
	err := e.bk.DeleteRun(ctx, r.ID)
	requireErrKind(t, err, KindBadGateway, "helper_failed")
	runs, _, _ := e.bk.ListRuns(ListQuery{SortField: "started_at", SortDesc: true, PerPage: 20})
	if len(runs) != 1 {
		t.Fatal("run removed although the remote copy is still there")
	}
}

func TestListSortValidation(t *testing.T) {
	e := newBkTestEnv(t)

	for _, f := range []string{"", "domain", "schedule", "enabled", "created_at"} {
		if _, _, err := e.bk.ListJobs(ListQuery{SortField: f, SortDesc: true}); err != nil {
			t.Fatalf("ListJobs(%q): %v", f, err)
		}
	}
	for _, f := range []string{"", "started_at", "domain", "status", "size"} {
		if _, _, err := e.bk.ListRuns(ListQuery{SortField: f, SortDesc: true}); err != nil {
			t.Fatalf("ListRuns(%q): %v", f, err)
		}
	}
	for _, f := range []string{"", "name", "type", "created_at"} {
		if _, _, err := e.bk.ListTargets(ListQuery{SortField: f, SortDesc: true}); err != nil {
			t.Fatalf("ListTargets(%q): %v", f, err)
		}
	}

	assertInvalid := func(name string, err error) {
		t.Helper()
		requireErrKind(t, err, KindValidation, "validation_failed")
		var be *Error
		if !errors.As(err, &be) || len(be.Fields) != 1 || be.Fields[0].Field != "sort" {
			t.Fatalf("%s: expected sort field error, got %v", name, err)
		}
	}

	for _, bad := range []string{"bogus", "name; DROP TABLE backup_jobs--"} {
		_, _, err := e.bk.ListJobs(ListQuery{SortField: bad})
		assertInvalid("ListJobs/"+bad, err)
		_, _, err = e.bk.ListRuns(ListQuery{SortField: bad})
		assertInvalid("ListRuns/"+bad, err)
		_, _, err = e.bk.ListTargets(ListQuery{SortField: bad})
		assertInvalid("ListTargets/"+bad, err)
	}
}

func TestBackupAdmissionRollsBackUnreadableRun(t *testing.T) {
	e := newBkTestEnv(t)
	j := e.createJob(t, nil)
	if _, err := e.db.Exec(`CREATE TRIGGER unreadable_run AFTER INSERT ON backup_runs
		BEGIN UPDATE backup_runs SET size = 'unreadable' WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.bk.RunJob(j.ID); err == nil {
		t.Fatal("RunJob accepted an unreadable row")
	}
	var runs int
	var lastRun int64
	if err := e.db.QueryRow(`SELECT COUNT(*) FROM backup_runs`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(`SELECT last_run_at FROM backup_jobs WHERE id = ?`, j.ID).Scan(&lastRun); err != nil {
		t.Fatal(err)
	}
	if runs != 0 || lastRun != 0 {
		t.Errorf("failed admission left %d runs and last_run_at=%d", runs, lastRun)
	}
	if _, err := e.db.Exec(`DROP TRIGGER unreadable_run`); err != nil {
		t.Fatal(err)
	}
	if r := e.runJob(t, j.ID); r.Status != "ok" || len(e.h.runs) != 1 {
		t.Fatalf("run after retry: %+v, helper runs: %d", r, len(e.h.runs))
	}
}

func TestBackupRestoreRequiresDurableAdmission(t *testing.T) {
	e := newBkTestEnv(t)
	r := e.runJob(t, e.createJob(t, nil).ID)
	if _, err := e.db.Exec(`CREATE TRIGGER deny_restore BEFORE UPDATE OF restore_status ON backup_runs
		WHEN NEW.restore_status = 'running' BEGIN SELECT RAISE(ABORT, 'deny restore'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true})
	e.bk.Wait()
	if err == nil || len(e.h.restore) != 0 {
		t.Fatalf("restore after failed admission: error=%v, helper calls=%d", err, len(e.h.restore))
	}
	if _, err := e.db.Exec(`DROP TRIGGER deny_restore`); err != nil {
		t.Fatal(err)
	}
	admitted, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true})
	e.bk.Wait()
	if err != nil || admitted.RestoreStatus != "running" || len(e.h.restore) != 1 {
		t.Fatalf("restore after retry: %+v, error=%v, helper calls=%d", admitted, err, len(e.h.restore))
	}
}

func TestBackupPushRequiresDurableSuccessBeforeDeletingLocal(t *testing.T) {
	e := newBkTestEnv(t)
	tg, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	keepLocal := false
	j := e.createJob(t, func(in *JobInput) {
		in.TargetID = &tg.ID
		in.KeepLocal = &keepLocal
		in.Encrypted = true
		in.Passphrase = tgPass
		in.KeepLast = 1
	})
	if _, err := e.db.Exec(`CREATE TRIGGER deny_remote_success BEFORE UPDATE OF remote_status ON backup_runs
		WHEN NEW.remote_status = 'ok' BEGIN SELECT RAISE(ABORT, 'deny remote success'); END`); err != nil {
		t.Fatal(err)
	}
	r := e.runJob(t, j.ID)
	if len(e.h.pushed) != 1 || len(e.h.deleted) != 0 || !r.LocalPresent {
		t.Fatalf("run %+v, pushes=%d, deletes=%v", r, len(e.h.pushed), e.h.deleted)
	}
	if _, err := e.db.Exec(`DROP TRIGGER deny_remote_success`); err != nil {
		t.Fatal(err)
	}
	next := e.runJob(t, j.ID)
	if next.RemoteStatus != "ok" {
		t.Fatalf("next run: %+v", next)
	}
	if _, err := e.bk.run(r.ID); err != nil {
		t.Fatalf("retention removed a run with an unrecorded remote outcome: %v", err)
	}
	if slices.Contains(e.h.deleted, r.ArchiveID) {
		t.Fatalf("retention removed the local copy of a run with an unrecorded remote outcome: %v", e.h.deleted)
	}
	e.bk = NewBackups(e.db, rpc.NewClientWithCaller(e.h), e.sealer, func() time.Time { return e.clock })
	recovered, err := e.bk.run(r.ID)
	if err != nil || recovered.RemoteStatus != "failed" || recovered.RemoteError != "interrupted" {
		t.Fatalf("recovered run: %+v, error=%v", recovered, err)
	}
	e.runJob(t, j.ID)
	if _, err := e.bk.run(r.ID); err != nil || slices.Contains(e.h.deleted, r.ArchiveID) {
		t.Fatalf("retention after restart lost the interrupted run or archive: error=%v, deletions=%v", err, e.h.deleted)
	}
	if err := e.bk.DeleteRun(context.Background(), r.ID); err != nil {
		t.Fatalf("delete interrupted run: %v", err)
	}
	if len(e.h.rdel) == 0 || e.h.rdel[len(e.h.rdel)-1].ID != r.ArchiveID {
		t.Fatalf("explicit deletion missed ambiguous remote copy: %v", e.h.rdel)
	}

}

func TestBackupRecoveryBeforeUploadDispatch(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "queued intent"
		if legacy {
			name = "legacy local success"
		}
		t.Run(name, func(t *testing.T) {
			e := newBkTestEnv(t)
			target, err := e.bk.CreateTarget(s3Input(nil))
			if err != nil {
				t.Fatal(err)
			}
			job := e.createJob(t, func(in *JobInput) {
				in.TargetID, in.KeepLocal = &target.ID, new(false)
				in.Encrypted, in.Passphrase = true, tgPass
			})
			if _, err := e.db.Exec(`CREATE TRIGGER deny_dispatch BEFORE UPDATE OF remote_status ON backup_runs
				WHEN NEW.remote_status = 'running' BEGIN SELECT RAISE(ABORT, 'deny dispatch'); END`); err != nil {
				t.Fatal(err)
			}
			run := e.runJob(t, job.ID)
			if run.Status != "ok" || run.RemoteStatus != "running" || !run.uploadQueued ||
				!run.LocalPresent || run.CanRestore || run.archive().remote != remoteAbsent ||
				len(e.h.pushed) != 0 || len(e.h.deleted) != 0 {
				t.Fatalf("local success with a queued upload: %+v, pushed=%v deleted=%v", run, e.h.pushed, e.h.deleted)
			}
			if legacy {
				if _, err := e.db.Exec(`UPDATE backup_runs SET remote_status = '' WHERE id = ?`, run.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.bk.DeleteJob(job.ID); err != nil {
				t.Fatal(err)
			}
			moved := s3Input(func(in *TargetInput) { in.Config.Bucket = "different" })
			_, err = e.bk.UpdateTarget(target.ID, moved)
			requireErrKind(t, err, KindConflict, "in_use")

			e.bk = NewBackups(e.db, rpc.NewClientWithCaller(e.h), e.sealer, func() time.Time { return e.clock })
			recovered, err := e.bk.run(run.ID)
			if err != nil || recovered.Status != "ok" || recovered.RemoteStatus != "failed" ||
				recovered.RemoteError != uploadNotStartedError || !recovered.CanRestore || !recovered.LocalPresent {
				t.Fatalf("recovered local copy: %+v, error=%v", recovered, err)
			}
			if _, err := e.bk.UpdateTarget(target.ID, moved); err != nil {
				t.Fatalf("an upload that did not start still blocked the old destination: %v", err)
			}
			if _, err := e.bk.RestoreRun(run.ID, RestoreInput{Files: true, Passphrase: tgPass}); err != nil {
				t.Fatal(err)
			}
			e.bk.Wait()
			if len(e.h.restore) != 1 || len(e.h.pulled) != 0 {
				t.Fatalf("restore did not use the local copy: restores=%v pulls=%v", e.h.restore, e.h.pulled)
			}
			if err := e.bk.DeleteRun(t.Context(), run.ID); err != nil {
				t.Fatal(err)
			}
			if len(e.h.rdel) != 0 {
				t.Fatalf("an upload that never started attempted remote cleanup: %v", e.h.rdel)
			}
		})
	}
}

func TestBackupLostUploadReplyKeepsCopyAndDestination(t *testing.T) {
	e := newBkTestEnv(t)
	target, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	job := e.createJob(t, func(in *JobInput) {
		in.TargetID, in.KeepLocal = &target.ID, new(false)
		in.Encrypted, in.Passphrase = true, tgPass
		in.KeepLast = 1
	})
	e.h.fail[rpc.ActionBackupPush] = io.ErrUnexpectedEOF
	run := e.runJob(t, job.ID)
	if !slices.Contains(e.h.order, rpc.ActionBackupPush) || run.Status != "ok" || run.RemoteStatus != "failed" ||
		run.RemoteError != uploadUnconfirmedError || !run.CanRestore || !run.LocalPresent || len(e.h.deleted) != 0 {
		t.Fatalf("lost upload reply: %+v, helper calls=%v", run, e.h.order)
	}
	e.bk = NewBackups(e.db, rpc.NewClientWithCaller(e.h), e.sealer, func() time.Time { return e.clock })
	delete(e.h.fail, rpc.ActionBackupPush)
	next := e.runJob(t, job.ID)
	if _, err := e.bk.run(run.ID); err != nil || slices.Contains(e.h.deleted, run.ArchiveID) {
		t.Fatalf("rotation removed the fallback copy: err=%v deletes=%v", err, e.h.deleted)
	}
	if err := e.bk.DeleteRun(t.Context(), next.ID); err != nil {
		t.Fatal(err)
	}
	remoteDeletionsBefore := len(e.h.rdel)
	if err := e.bk.DeleteJob(job.ID); err != nil {
		t.Fatal(err)
	}
	moved := s3Input(func(in *TargetInput) { in.Config.Bucket = "different" })
	_, err = e.bk.UpdateTarget(target.ID, moved)
	requireErrKind(t, err, KindConflict, "in_use")
	if err := e.bk.DeleteRun(t.Context(), run.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.h.rdel) != remoteDeletionsBefore+1 || e.h.rdel[remoteDeletionsBefore].ID != run.ArchiveID {
		t.Fatalf("possible remote copy was not included in cleanup: %v", e.h.rdel)
	}
	if _, err := e.bk.UpdateTarget(target.ID, moved); err != nil {
		t.Fatalf("cleaned destination still blocked target updates: %v", err)
	}
}

func TestBackupRestoreCannotStartDuringArchiveDeletion(t *testing.T) {
	e := newBkTestEnv(t)
	r := e.runJob(t, e.createJob(t, nil).ID)
	deleting, release := make(chan struct{}), make(chan struct{})
	e.h.on = func(action string, _ any) (any, bool) {
		if action == rpc.ActionBackupDelete {
			close(deleting)
			<-release
		}
		return nil, false
	}
	deleted := make(chan error, 1)
	go func() { deleted <- e.bk.DeleteRun(context.Background(), r.ID) }()
	<-deleting
	_, err := e.bk.RestoreRun(r.ID, RestoreInput{Files: true})
	e.bk.Wait()
	close(release)
	if deleteErr := <-deleted; deleteErr != nil {
		t.Fatal(deleteErr)
	}
	if !errors.Is(err, ErrBusy) || len(e.h.restore) != 0 {
		t.Fatalf("restore during deletion: error=%v, helper calls=%d", err, len(e.h.restore))
	}
}

func TestBackupDeletePreservesDatabaseFailure(t *testing.T) {
	e := newBkTestEnv(t)
	r := e.runJob(t, e.createJob(t, nil).ID)
	if _, err := e.db.Exec(`CREATE TRIGGER deny_local_state BEFORE UPDATE OF local_present ON backup_runs
		BEGIN SELECT RAISE(ABORT, 'deny local state'); END`); err != nil {
		t.Fatal(err)
	}
	err := e.bk.DeleteRun(context.Background(), r.ID)
	if err == nil || !strings.Contains(err.Error(), "deny local state") {
		t.Fatalf("expected database failure, got %v", err)
	}
	if _, err := e.bk.run(r.ID); err != nil {
		t.Fatalf("expected run to remain retryable: %v", err)
	}
}

func TestRotationProtectsLastVerifiedRemoteAndRetriesCleanup(t *testing.T) {
	for _, input := range []TargetInput{s3Input(nil), sftpInput(nil)} {
		t.Run(input.Type, func(t *testing.T) {
			e := newBkTestEnv(t)
			target, err := e.bk.CreateTarget(input)
			if err != nil {
				t.Fatal(err)
			}
			job := e.createJob(t, func(in *JobInput) {
				in.KeepLast = 1
				in.Encrypted = true
				in.Passphrase = tgPass
				in.TargetID = &target.ID
				in.KeepLocal = new(false)
			})
			verified := e.runJob(t, job.ID)
			e.h.fail[rpc.ActionBackupPush] = &rpc.Error{Code: rpc.CodeUnreachable}
			fallback := e.runJob(t, job.ID)
			if _, err := e.bk.run(verified.ID); err != nil || !fallback.LocalPresent || len(e.h.rdel) != 0 {
				t.Fatalf("lost remote or fallback: err=%v fallback=%+v deletes=%+v", err, fallback, e.h.rdel)
			}

			delete(e.h.fail, rpc.ActionBackupPush)
			e.h.fail[rpc.ActionBackupRemoteDelete] = &rpc.Error{Code: rpc.CodeUnreachable}
			e.runJob(t, job.ID)
			job, err = e.bk.job(job.ID)
			if err != nil || job.RotationAt == nil || job.RotationError != "cleanup_failed" || job.RotationRemoved != 1 {
				t.Fatalf("cleanup status: %+v %v", job, err)
			}
			if _, err := e.bk.run(verified.ID); err != nil {
				t.Fatalf("failed deletion lost the run: %v", err)
			}

			delete(e.h.fail, rpc.ActionBackupRemoteDelete)
			e.runJob(t, job.ID)
			job, err = e.bk.job(job.ID)
			if err != nil || job.RotationError != "" || job.RotationRemoved != 2 {
				t.Fatalf("rotation retry result: %+v %v", job, err)
			}
		})
	}
}

func TestInterruptedArchiveCleanupDoesNotAdvertiseRestore(t *testing.T) {
	e := newBkTestEnv(t)
	target, err := e.bk.CreateTarget(s3Input(nil))
	if err != nil {
		t.Fatal(err)
	}
	f := false
	job := e.createJob(t, func(in *JobInput) {
		in.TargetID, in.KeepLocal = &target.ID, &f
		in.Encrypted, in.Passphrase = true, tgPass
	})
	run := e.runJob(t, job.ID)
	if !run.CanRestore || run.LocalPresent {
		t.Fatalf("expected a verified remote-only run: %+v", run)
	}
	if _, err := e.db.Exec(`CREATE TRIGGER block_run_delete BEFORE DELETE ON backup_runs BEGIN SELECT RAISE(FAIL, 'test interruption'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.bk.DeleteRun(t.Context(), run.ID); err == nil {
		t.Fatal("expected the final row delete to fail")
	}
	row, err := e.bk.run(run.ID)
	if err != nil || row.CanRestore || !row.CleanupPending || len(e.h.rdel) != 1 {
		t.Fatalf("interrupted delete: row=%+v err=%v remote deletions=%d", row, err, len(e.h.rdel))
	}
	if _, err := e.db.Exec(`DROP TRIGGER block_run_delete`); err != nil {
		t.Fatal(err)
	}
	e.runJob(t, job.ID) // below the retention limit, but the pending cleanup still retries
	if _, err := e.bk.run(run.ID); err == nil || len(e.h.rdel) != 2 {
		t.Fatalf("pending delete not retried: err=%v remote deletions=%d", err, len(e.h.rdel))
	}
}
