package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/core/secrets"
	"meow/internal/panel/helper"
)

// backupHelperTimeout bounds one helper backup call; it is a little longer
// than the helper's own BackupTimeout (2h) so the helper's error wins.
const backupHelperTimeout = 2*time.Hour + 5*time.Minute

const (
	maxFailedRuns = 20 // failed runs kept per job
	secretSize    = 32
)

func init() {
	api.Register("backup_passphrase", func(s string) bool { return s == "" || helper.ValidBackupPassphrase(s) },
		fmt.Sprintf("must be %d-%d characters without control characters", helper.MinPassphrase, helper.MaxPassphrase))
}

// BackupRun is one backup execution (and, after a restore, its outcome).
// Error and RestoreError are fixed tokens (helper error codes), never helper text.
type BackupRun struct {
	ID            int64      `json:"id"`
	JobID         *int64     `json:"job_id"`
	SiteID        *int64     `json:"site_id"`
	Domain        string     `json:"domain"`
	Source        string     `json:"source"` // manual | schedule
	Status        string     `json:"status"` // running | ok | failed
	ArchiveID     string     `json:"archive_id"`
	Size          int64      `json:"size"`
	SHA256        string     `json:"sha256"`
	Encrypted     bool       `json:"encrypted"`
	Databases     []string   `json:"databases"`
	Error         string     `json:"error"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at"`
	DurationMS    int64      `json:"duration_ms"`
	RestoreStatus string     `json:"restore_status"` // "" | running | ok | failed
	RestoreError  string     `json:"restore_error"`
	RestoredAt    *time.Time `json:"restored_at"`

	TargetID     *int64 `json:"target_id"`
	TargetName   string `json:"target_name"`
	RemoteStatus string `json:"remote_status"` // "" (no target) | running | ok | failed
	RemoteError  string `json:"remote_error"`  // fixed token
	LocalPresent bool   `json:"local_present"` // false once the local archive was removed after a verified push
}

type BackupJob struct {
	ID         int64      `json:"id"`
	SiteID     int64      `json:"site_id"`
	Domain     string     `json:"domain"`
	Schedule   string     `json:"schedule"`
	KeepLast   int        `json:"keep_last"`
	KeepDays   int        `json:"keep_days"`
	Databases  []string   `json:"databases"`
	Encrypted  bool       `json:"encrypted"`
	TargetID   *int64     `json:"target_id"`
	TargetName string     `json:"target_name"`
	KeepLocal  bool       `json:"keep_local"`
	Enabled    bool       `json:"enabled"`
	NextRun    *time.Time `json:"next_run"` // nil when disabled
	LastRun    *BackupRun `json:"last_run"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`

	secret  []byte
	lastRun int64
}

// Backups schedules and records backups. The helper does the work; archives
// never pass through this process.
//
// Encrypted jobs need the passphrase unattended, so it is stored per job,
// sealed with AES-256-GCM under a random key kept in a 0600 file in the panel
// data dir (outside the database, so a DB copy alone does not reveal it). The
// API never returns it. A restore uses a passphrase from the request, or the
// job's stored one when the request has none.
type Backups struct {
	db     *sql.DB
	h      Helper
	now    func() time.Time
	sealer *secrets.Sealer

	mu   sync.Mutex     // serialises job mutations
	busy atomic.Bool    // a run or restore started by this process is in flight
	wg   sync.WaitGroup // background manual runs and restores
}

// NewBackups marks runs and restores left "running" by a previous process as
// failed and returns the service.
func NewBackups(db *sql.DB, h Helper, sealer *secrets.Sealer, now func() time.Time) *Backups {
	if sealer == nil {
		sealer = &secrets.Sealer{}
	}
	b := &Backups{db: db, h: h, now: now, sealer: sealer}
	t := now().Unix()
	for _, q := range []string{
		`UPDATE backup_runs SET status = 'failed', error = 'interrupted', finished_at = ? WHERE status = 'running'`,
		`UPDATE backup_runs SET restore_status = 'failed', restore_error = 'interrupted', restored_at = ? WHERE restore_status = 'running'`,
	} {
		if _, err := db.Exec(q, t); err != nil {
			log.Printf("backups: recover: %v", err)
		}
	}
	if _, err := db.Exec(`UPDATE backup_runs SET remote_status = 'failed', remote_error = 'interrupted' WHERE remote_status = 'running'`); err != nil {
		log.Printf("backups: recover: %v", err)
	}
	return b
}

// Wait blocks until background runs and restores finish (tests, shutdown).
func (b *Backups) Wait() { b.wg.Wait() }

// ---- secrets ----

var errNoKey = secrets.ErrNoKey

func (b *Backups) seal(pass string) ([]byte, error) {
	return b.sealer.SealCtx("backup-target", []byte(pass))
}

func (b *Backups) open(sealed []byte) (string, error) {
	p, err := b.sealer.OpenCtxOrLegacy("backup-target", sealed)
	return string(p), err
}

// ---- store ----

const runCols = `id, job_id, site_id, domain, source, status, archive_id, size, sha256, encrypted, databases, error,
	started_at, finished_at, restore_status, restore_error, restored_at,
	target_id, COALESCE((SELECT name FROM backup_targets t WHERE t.id = backup_runs.target_id), ''), remote_status, remote_error, local_present`

type scanner interface{ Scan(...any) error }

func scanRun(r scanner) (*BackupRun, error) {
	var x BackupRun
	var job, site sql.NullInt64
	var enc, local int
	var dbs string
	var started, finished, restored int64
	var target sql.NullInt64
	if err := r.Scan(&x.ID, &job, &site, &x.Domain, &x.Source, &x.Status, &x.ArchiveID, &x.Size, &x.SHA256, &enc, &dbs, &x.Error,
		&started, &finished, &x.RestoreStatus, &x.RestoreError, &restored,
		&target, &x.TargetName, &x.RemoteStatus, &x.RemoteError, &local); err != nil {
		return nil, err
	}
	if target.Valid {
		x.TargetID = &target.Int64
	}
	x.LocalPresent = local != 0
	if job.Valid {
		x.JobID = &job.Int64
	}
	if site.Valid {
		x.SiteID = &site.Int64
	}
	x.Encrypted = enc != 0
	x.Databases = []string{}
	json.Unmarshal([]byte(dbs), &x.Databases)
	x.StartedAt = time.Unix(started, 0).UTC()
	if finished > 0 {
		t := time.Unix(finished, 0).UTC()
		x.FinishedAt = &t
		x.DurationMS = (finished - started) * 1000
	}
	if restored > 0 {
		t := time.Unix(restored, 0).UTC()
		x.RestoredAt = &t
	}
	return &x, nil
}

func (b *Backups) run(id int64) (*BackupRun, error) {
	x, err := scanRun(b.db.QueryRow(`SELECT `+runCols+` FROM backup_runs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.Err(fiber.StatusNotFound, "not_found", "backup run not found")
	}
	return x, err
}

const jobCols = `j.id, j.site_id, s.domain, j.schedule, j.keep_last, j.keep_days, j.databases, j.encrypted, j.secret,
	j.enabled, j.last_run_at, j.created_at, j.updated_at,
	j.target_id, COALESCE((SELECT name FROM backup_targets t WHERE t.id = j.target_id), ''), j.keep_local`

func (b *Backups) scanJob(r scanner) (*BackupJob, error) {
	var j BackupJob
	var dbs string
	var enc, en, keepLocal int
	var created, updated int64
	var target sql.NullInt64
	if err := r.Scan(&j.ID, &j.SiteID, &j.Domain, &j.Schedule, &j.KeepLast, &j.KeepDays, &dbs, &enc, &j.secret, &en,
		&j.lastRun, &created, &updated, &target, &j.TargetName, &keepLocal); err != nil {
		return nil, err
	}
	if target.Valid {
		j.TargetID = &target.Int64
	}
	j.KeepLocal = keepLocal != 0
	j.Databases = []string{}
	json.Unmarshal([]byte(dbs), &j.Databases)
	j.Encrypted, j.Enabled = enc != 0, en != 0
	j.CreatedAt, j.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	if j.Enabled {
		ref := time.Unix(max(j.lastRun, updated), 0)
		if n, ok := nextRun(j.Schedule, ref.In(b.now().Location())); ok {
			n = n.UTC()
			j.NextRun = &n
		}
	}
	return &j, nil
}

// withLastRun fills j.LastRun; it queries, so call it after any open rows are closed.
func (b *Backups) withLastRun(j *BackupJob) *BackupJob {
	if x, err := scanRun(b.db.QueryRow(`SELECT `+runCols+` FROM backup_runs WHERE job_id = ? ORDER BY id DESC LIMIT 1`, j.ID)); err == nil {
		j.LastRun = x
	}
	return j
}

func (b *Backups) job(id int64) (*BackupJob, error) {
	j, err := b.scanJob(b.db.QueryRow(`SELECT `+jobCols+` FROM backup_jobs j JOIN sites s ON s.id = j.site_id WHERE j.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, api.Err(fiber.StatusNotFound, "not_found", "backup job not found")
	}
	if err != nil {
		return nil, err
	}
	return b.withLastRun(j), nil
}

// ---- execution ----

var errBusy = api.Err(fiber.StatusConflict, "busy", "another backup operation is still running; try again shortly")

// errToken reduces a helper failure to a fixed token for the run history.
func errToken(err error) string {
	if errors.Is(err, errNoKey) {
		return "no_key"
	}
	return helper.ErrorToken(err, "helper_unavailable")
}

// begin records a running run for job and takes the single-flight slot; the
// caller must call finish (which releases it).
func (b *Backups) begin(j *BackupJob, source string) (*BackupRun, error) {
	if !b.busy.CompareAndSwap(false, true) {
		return nil, errBusy
	}
	t := b.now().Unix()
	dbs, _ := json.Marshal(j.Databases)
	res, err := b.db.Exec(`INSERT INTO backup_runs (job_id, site_id, domain, source, status, encrypted, databases, started_at, target_id)
		VALUES (?, ?, ?, ?, 'running', ?, ?, ?, ?)`, j.ID, j.SiteID, j.Domain, source, j.Encrypted, string(dbs), t, j.TargetID)
	if err != nil {
		b.busy.Store(false)
		return nil, err
	}
	b.db.Exec(`UPDATE backup_jobs SET last_run_at = ? WHERE id = ?`, t, j.ID)
	id, _ := res.LastInsertId()
	return b.run(id)
}

// finish runs the helper backup for a run created by begin, records the
// outcome and prunes old archives on success.
func (b *Backups) finish(ctx context.Context, j *BackupJob, r *BackupRun) {
	defer b.busy.Store(false)
	args := helper.BackupRunArgs{Domain: j.Domain, DBs: j.Databases}
	var info helper.BackupInfo
	var err error
	if j.Encrypted {
		args.Passphrase, err = b.open(j.secret)
	}
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, backupHelperTimeout)
		err = b.h.Call(cctx, helper.ActionBackupRun, args, &info)
		cancel()
	}
	t := b.now().Unix()
	if err != nil {
		log.Printf("backups: %s: run failed: %v", j.Domain, err)
		b.db.Exec(`UPDATE backup_runs SET status = 'failed', error = ?, finished_at = ? WHERE id = ?`, errToken(err), t, r.ID)
		b.pruneFailed(j.ID)
		return
	}
	b.db.Exec(`UPDATE backup_runs SET status = 'ok', archive_id = ?, size = ?, sha256 = ?, finished_at = ? WHERE id = ?`,
		info.ID, info.Size, info.SHA256, t, r.ID)
	if j.TargetID != nil {
		b.push(ctx, j, r, info)
	}
	b.prune(ctx, j)
}

// push uploads the archive of a successful run. A failed push is recorded on
// the run (the local backup itself succeeded) and the local copy is only
// removed after the helper verified the stored size and the sent checksum.
func (b *Backups) push(ctx context.Context, j *BackupJob, r *BackupRun, info helper.BackupInfo) {
	b.db.Exec(`UPDATE backup_runs SET remote_status = 'running', remote_error = '' WHERE id = ?`, r.ID)
	spec, err := b.targetSpec(*j.TargetID)
	var res helper.BackupPushResult
	if err == nil {
		cctx, cancel := context.WithTimeout(ctx, backupHelperTimeout)
		err = b.h.Call(cctx, helper.ActionBackupPush, helper.BackupPushArgs{ID: info.ID, Target: spec}, &res)
		cancel()
	}
	if err == nil && (res.SHA256 != info.SHA256 || res.Size != info.Size) {
		err = &helper.Error{Code: helper.CodeChecksum, Message: helper.CodeChecksum}
	}
	if err != nil {
		log.Printf("backups: %s: push failed: %v", j.Domain, err)
		b.db.Exec(`UPDATE backup_runs SET remote_status = 'failed', remote_error = ? WHERE id = ?`, errToken(err), r.ID)
		return
	}
	b.db.Exec(`UPDATE backup_runs SET remote_status = 'ok' WHERE id = ?`, r.ID)
	if !j.KeepLocal {
		if err := b.deleteArchive(ctx, info.ID); err != nil {
			log.Printf("backups: %s: remove local copy: %v", j.Domain, err)
			return
		}
		b.db.Exec(`UPDATE backup_runs SET local_present = 0 WHERE id = ?`, r.ID)
	}
}

func (b *Backups) pruneFailed(jobID int64) {
	b.db.Exec(`DELETE FROM backup_runs WHERE job_id = ? AND status = 'failed'
		AND id NOT IN (SELECT id FROM backup_runs WHERE job_id = ? AND status = 'failed' ORDER BY id DESC LIMIT ?)`, jobID, jobID, maxFailedRuns)
}

// prune applies keep_last and keep_days to the job's successful runs. The
// newest archive is always kept.
func (b *Backups) prune(ctx context.Context, j *BackupJob) {
	b.pruneFailed(j.ID)
	rows, err := b.db.Query(`SELECT `+runCols+` FROM backup_runs
		WHERE job_id = ? AND status = 'ok' AND archive_id != '' ORDER BY started_at DESC, id DESC`, j.ID)
	if err != nil {
		log.Printf("backups: prune: %v", err)
		return
	}
	var drop []*BackupRun
	cutoff := b.now().Add(-time.Duration(j.KeepDays) * 24 * time.Hour).Unix()
	for i := 0; rows.Next(); i++ {
		o, err := scanRun(rows)
		if err != nil {
			break
		}
		if i > 0 && ((j.KeepLast > 0 && i >= j.KeepLast) || (j.KeepDays > 0 && o.StartedAt.Unix() < cutoff)) {
			drop = append(drop, o)
		}
	}
	rows.Close()
	for _, o := range drop {
		if err := b.removeCopies(ctx, o); err != nil {
			log.Printf("backups: prune %s: %v", o.ArchiveID, err)
			continue
		}
		b.db.Exec(`DELETE FROM backup_runs WHERE id = ?`, o.ID)
	}
}

// removeCopies deletes the local archive (if still there) and the remote copy
// of r. Anything already gone counts as deleted; on failure the run is kept
// so a later prune retries.
func (b *Backups) removeCopies(ctx context.Context, r *BackupRun) error {
	if r.LocalPresent {
		if err := b.deleteArchive(ctx, r.ArchiveID); err != nil {
			return err
		}
		b.db.Exec(`UPDATE backup_runs SET local_present = 0 WHERE id = ?`, r.ID)
		r.LocalPresent = false
	}
	if r.RemoteStatus != "ok" || r.TargetID == nil {
		return nil
	}
	spec, err := b.targetSpec(*r.TargetID)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	err = b.h.Call(cctx, helper.ActionBackupRemoteDelete, helper.BackupRemoteDeleteArgs{ID: r.ArchiveID, Target: spec}, nil)
	var he *helper.Error
	if errors.As(err, &he) && he.Code == helper.CodeNotFound {
		return nil
	}
	return err
}

// deleteArchive removes the archive; one that is already gone counts as deleted.
func (b *Backups) deleteArchive(ctx context.Context, id string) error {
	cctx, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	err := b.h.Call(cctx, helper.ActionBackupDelete, helper.BackupIDArgs{ID: id}, nil)
	var he *helper.Error
	if errors.As(err, &he) && he.Code == helper.CodeNotFound {
		return nil
	}
	return err
}

// RunScheduler checks for due jobs every interval until ctx ends.
func (b *Backups) RunScheduler(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		b.runDue(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// runDue runs, one after another, every enabled job whose next fire time
// (after its last run or last edit) has passed. A job missed while the panel
// was down runs once on the next check.
func (b *Backups) runDue(ctx context.Context) {
	rows, err := b.db.Query(`SELECT j.id FROM backup_jobs j WHERE j.enabled = 1 ORDER BY j.id`)
	if err != nil {
		log.Printf("backups: scheduler: %v", err)
		return
	}
	var ids []int64
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		j, err := b.job(id)
		if err != nil || j.NextRun == nil || j.NextRun.After(b.now()) {
			continue
		}
		r, err := b.begin(j, "schedule")
		if err != nil {
			log.Printf("backups: %s skipped: %v", j.Domain, err)
			continue // busy: due again at the next check
		}
		b.finish(ctx, j, r)
	}
}

// spawn runs f in the background (detached from any request).
func (b *Backups) spawn(f func()) {
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		f()
	}()
}

// ---- domain operations ----

type jobReq struct {
	SiteID     int64    `json:"site_id" validate:"required,min=1"`
	Schedule   string   `json:"schedule" validate:"required,cron_schedule"`
	KeepLast   int      `json:"keep_last"`
	KeepDays   int      `json:"keep_days"`
	Databases  []string `json:"databases" validate:"dive,db_name"`
	Encrypted  bool     `json:"encrypted"`
	Passphrase string   `json:"passphrase" validate:"backup_passphrase"` // empty on update keeps the stored one
	TargetID   *int64   `json:"target_id" validate:"omitempty,min=1"`
	KeepLocal  *bool    `json:"keep_local"` // default true; false needs a target
	Enabled    *bool    `json:"enabled"`
}

type restoreReq struct {
	Files      bool   `json:"files"`
	DB         bool   `json:"db"`
	Passphrase string `json:"passphrase" validate:"backup_passphrase"`
}

var (
	jobSort   = []string{"domain", "schedule", "enabled", "created_at"}
	jobFilter = []string{"site", "enabled"}
	runSort   = []string{"started_at", "domain", "status", "size"}
	runFilter = []string{"site", "job", "status", "source"}
	runStatus = []string{"running", "ok", "failed"}
)

func likeEscape(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(q) + "%"
}

// ListJobs returns a paginated, filtered list of backup jobs and the total count.
func (b *Backups) ListJobs(q api.ListQuery) ([]*BackupJob, int, error) {
	where, args := []string{"1=1"}, []any{}
	if q.Q != "" {
		where, args = append(where, `s.domain LIKE ? ESCAPE '\'`), append(args, likeEscape(q.Q))
	}
	if v, ok := q.Filter["site"]; ok {
		where, args = append(where, "j.site_id = ?"), append(args, v)
	}
	if v, ok := q.Filter["enabled"]; ok {
		where, args = append(where, "j.enabled = ?"), append(args, v == "true" || v == "1")
	}
	w := strings.Join(where, " AND ")
	var total int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM backup_jobs j JOIN sites s ON s.id = j.site_id WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	col := map[string]string{"domain": "s.domain", "schedule": "j.schedule", "enabled": "j.enabled", "created_at": "j.created_at"}[q.Sort.Field]
	if q.Sort.Desc {
		col += " DESC"
	}
	rows, err := b.db.Query(`SELECT `+jobCols+` FROM backup_jobs j JOIN sites s ON s.id = j.site_id WHERE `+w+
		` ORDER BY `+col+`, j.id LIMIT ? OFFSET ?`, append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return nil, 0, err
	}
	var jobs []*BackupJob
	for rows.Next() {
		j, err := b.scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if jobs == nil {
		jobs = []*BackupJob{}
	}
	for _, j := range jobs {
		b.withLastRun(j)
	}
	return jobs, total, nil
}

// build validates what tags cannot. prev is the stored job on update.
func (b *Backups) build(in jobReq, prev *BackupJob) (secret []byte, dbs string, err error) {
	var bad []api.FieldError
	var n int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM sites WHERE id = ?`, in.SiteID).Scan(&n); err != nil {
		return nil, "", err
	}
	if n == 0 {
		bad = append(bad, api.FieldError{Field: "site_id", Message: "does not exist"})
	}
	if prev != nil && prev.SiteID != in.SiteID {
		bad = append(bad, api.FieldError{Field: "site_id", Message: "cannot be changed"})
	}
	if !keepLastBounds.Contains(in.KeepLast) {
		bad = append(bad, api.FieldError{Field: "keep_last", Message: fmt.Sprintf("must be between %d and %d", keepLastBounds.Min, keepLastBounds.Max)})
	}
	if !keepDaysBounds.Contains(in.KeepDays) {
		bad = append(bad, api.FieldError{Field: "keep_days", Message: fmt.Sprintf("must be between %d and %d", keepDaysBounds.Min, keepDaysBounds.Max)})
	}
	if in.KeepLast == 0 && in.KeepDays == 0 {
		bad = append(bad, api.FieldError{Field: "keep_last", Message: "set keep_last or keep_days so old archives are pruned"})
	}
	if len(in.Databases) > maxBackupDatabases {
		bad = append(bad, api.FieldError{Field: "databases", Message: fmt.Sprintf("must have at most %d databases", maxBackupDatabases)})
	}
	for i, d := range in.Databases {
		var one int
		if slices.Contains(in.Databases[:i], d) {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("databases[%d]", i), Message: "is duplicated"})
		} else if err := b.db.QueryRow(`SELECT 1 FROM databases WHERE name = ?`, d).Scan(&one); err != nil {
			bad = append(bad, api.FieldError{Field: fmt.Sprintf("databases[%d]", i), Message: "is not a registered database"})
		}
	}
	if in.TargetID != nil {
		var one int
		if err := b.db.QueryRow(`SELECT 1 FROM backup_targets WHERE id = ?`, *in.TargetID).Scan(&one); err != nil {
			bad = append(bad, api.FieldError{Field: "target_id", Message: "does not exist"})
		}
		if !in.Encrypted {
			bad = append(bad, api.FieldError{Field: "encrypted", Message: "is required when archives go to a remote target"})
		}
	} else if in.KeepLocal != nil && !*in.KeepLocal {
		bad = append(bad, api.FieldError{Field: "keep_local", Message: "can only be turned off when a target is set"})
	}
	switch {
	case !in.Encrypted && in.Passphrase != "":
		bad = append(bad, api.FieldError{Field: "passphrase", Message: "is only used when encryption is on"})
	case in.Encrypted && in.Passphrase != "":
		if secret, err = b.seal(in.Passphrase); err != nil {
			if errors.Is(err, errNoKey) {
				return nil, "", api.Err(fiber.StatusServiceUnavailable, "no_key", "backup encryption is not available: no key file is configured")
			}
			log.Printf("backups: seal: %v", err)
			return nil, "", err
		}
	case in.Encrypted && (prev == nil || len(prev.secret) == 0):
		bad = append(bad, api.FieldError{Field: "passphrase", Message: "is required when encryption is on"})
	case in.Encrypted:
		secret = prev.secret
	}
	if len(bad) > 0 {
		return nil, "", &api.Error{Status: fiber.StatusUnprocessableEntity, Code: "validation_failed", Message: "validation failed", Fields: bad}
	}
	raw, _ := json.Marshal(append([]string{}, in.Databases...))
	return secret, string(raw), nil
}

// CreateJob validates and persists a new backup job.
func (b *Backups) CreateJob(in jobReq) (*BackupJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	secret, dbs, err := b.build(in, nil)
	if err != nil {
		return nil, err
	}
	t := b.now().Unix()
	res, err := b.db.Exec(`INSERT INTO backup_jobs (site_id, schedule, keep_last, keep_days, databases, encrypted, secret, enabled, created_at, updated_at, target_id, keep_local)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, in.SiteID, in.Schedule, in.KeepLast, in.KeepDays, dbs, in.Encrypted, secret,
		in.Enabled == nil || *in.Enabled, t, t, in.TargetID, in.KeepLocal == nil || *in.KeepLocal)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return b.job(id)
}

// UpdateJob validates and updates an existing backup job.
func (b *Backups) UpdateJob(id int64, in jobReq) (*BackupJob, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	prev, err := b.job(id)
	if err != nil {
		return nil, err
	}
	secret, dbs, err := b.build(in, prev)
	if err != nil {
		return nil, err
	}
	if _, err := b.db.Exec(`UPDATE backup_jobs SET schedule = ?, keep_last = ?, keep_days = ?, databases = ?, encrypted = ?, secret = ?,
		enabled = ?, updated_at = ?, target_id = ?, keep_local = ? WHERE id = ?`, in.Schedule, in.KeepLast, in.KeepDays, dbs, in.Encrypted, secret,
		in.Enabled == nil || *in.Enabled, b.now().Unix(), in.TargetID, in.KeepLocal == nil || *in.KeepLocal, id); err != nil {
		return nil, err
	}
	return b.job(id)
}

// DeleteJob removes the job only: its archives and run history stay.
func (b *Backups) DeleteJob(id int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	res, err := b.db.Exec(`DELETE FROM backup_jobs WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return api.Err(fiber.StatusNotFound, "not_found", "backup job not found")
	}
	return nil
}

// RunJob starts a manual run in the background and returns the running row.
func (b *Backups) RunJob(id int64) (*BackupRun, error) {
	j, err := b.job(id)
	if err != nil {
		return nil, err
	}
	r, err := b.begin(j, "manual")
	if err != nil {
		return nil, err
	}
	b.spawn(func() { b.finish(context.Background(), j, r) })
	return r, nil
}

// ListRuns returns a paginated, filtered list of backup runs and the total count.
func (b *Backups) ListRuns(q api.ListQuery) ([]*BackupRun, int, error) {
	where, args := []string{"1=1"}, []any{}
	if q.Q != "" {
		where, args = append(where, `domain LIKE ? ESCAPE '\'`), append(args, likeEscape(q.Q))
	}
	for k, col := range map[string]string{"site": "site_id", "job": "job_id"} {
		if v, ok := q.Filter[k]; ok {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return nil, 0, queryErr("filter["+k+"]", "must be a number")
			}
			where, args = append(where, col+" = ?"), append(args, n)
		}
	}
	if v, ok := q.Filter["status"]; ok {
		if !slices.Contains(runStatus, v) {
			return nil, 0, queryErr("filter[status]", "must be running, ok or failed")
		}
		where, args = append(where, "status = ?"), append(args, v)
	}
	if v, ok := q.Filter["source"]; ok {
		where, args = append(where, "source = ?"), append(args, v)
	}
	w := strings.Join(where, " AND ")
	var total int
	if err := b.db.QueryRow(`SELECT COUNT(*) FROM backup_runs WHERE `+w, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := q.Sort.Field // allowlisted by ParseList
	if q.Sort.Desc {
		order += " DESC"
	}
	rows, err := b.db.Query(`SELECT `+runCols+` FROM backup_runs WHERE `+w+` ORDER BY `+order+`, id DESC LIMIT ? OFFSET ?`,
		append(args, q.PerPage, q.Offset())...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*BackupRun{}
	for rows.Next() {
		x, err := scanRun(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// RestoreRun starts a background restore of run id and returns the updated run.
func (b *Backups) RestoreRun(id int64, in restoreReq) (*BackupRun, error) {
	r, err := b.run(id)
	if err != nil {
		return nil, err
	}
	switch {
	case !in.Files && !in.DB:
		return nil, queryErr("files", "choose files, the database or both")
	case r.Status != "ok" || r.ArchiveID == "" || (!r.LocalPresent && (r.RemoteStatus != "ok" || r.TargetID == nil)):
		return nil, api.Err(fiber.StatusUnprocessableEntity, "no_archive", "this run has no archive to restore")
	case in.DB && len(r.Databases) == 0:
		return nil, queryErr("db", "the archive contains no database dump")
	case r.RestoreStatus == "running" || r.RemoteStatus == "running":
		return nil, errBusy
	}
	pass := in.Passphrase
	if r.Encrypted && pass == "" && r.JobID != nil {
		if j, err := b.job(*r.JobID); err == nil && j.Encrypted {
			if pass, err = b.open(j.secret); err != nil {
				pass = ""
			}
		}
	}
	if r.Encrypted && pass == "" {
		return nil, queryErr("passphrase", "is required to restore an encrypted backup")
	}
	if !b.busy.CompareAndSwap(false, true) {
		return nil, errBusy
	}
	b.db.Exec(`UPDATE backup_runs SET restore_status = 'running', restore_error = '', restored_at = 0 WHERE id = ?`, id)
	b.spawn(func() {
		defer b.busy.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), backupHelperTimeout)
		defer cancel()
		err := b.restoreArchive(ctx, r, helper.BackupRestoreArgs{ID: r.ArchiveID, Files: in.Files, DB: in.DB, Passphrase: pass})
		status, tok := "ok", ""
		if err != nil {
			log.Printf("backups: restore %s: %v", r.Domain, err)
			status, tok = "failed", errToken(err)
		}
		b.db.Exec(`UPDATE backup_runs SET restore_status = ?, restore_error = ?, restored_at = ? WHERE id = ?`, status, tok, b.now().Unix(), id)
	})
	return b.run(id)
}

// restoreArchive restores r, first pulling the archive from its target when
// the local copy is gone. A copy pulled only for this restore is removed again.
func (b *Backups) restoreArchive(ctx context.Context, r *BackupRun, args helper.BackupRestoreArgs) error {
	pull := func() error {
		spec, err := b.targetSpec(*r.TargetID)
		if err != nil {
			return err
		}
		return b.h.Call(ctx, helper.ActionBackupPull, helper.BackupPullArgs{ID: r.ArchiveID, SHA256: r.SHA256, Target: spec}, nil)
	}
	pulled := false
	if !r.LocalPresent {
		if err := pull(); err != nil {
			return err
		}
		pulled = true
		defer func() {
			if err := b.deleteArchive(context.Background(), r.ArchiveID); err != nil {
				log.Printf("backups: remove pulled %s: %v", r.ArchiveID, err)
			}
		}()
	}
	var res helper.BackupRestoreResult
	err := b.h.Call(ctx, helper.ActionBackupRestore, args, &res)
	var he *helper.Error
	if errors.As(err, &he) && he.Code == helper.CodeNotFound && !pulled && r.RemoteStatus == "ok" && r.TargetID != nil {
		if err = pull(); err == nil { // the local file vanished: the pulled copy stays
			err = b.h.Call(ctx, helper.ActionBackupRestore, args, &res)
		}
	}
	return err
}

// DeleteRun removes the run's local and remote archives and deletes its row.
func (b *Backups) DeleteRun(ctx context.Context, id int64) error {
	r, err := b.run(id)
	if err != nil {
		return err
	}
	if r.Status == "running" || r.RestoreStatus == "running" || r.RemoteStatus == "running" {
		return errBusy
	}
	if r.ArchiveID != "" {
		cctx, cancel := context.WithTimeout(ctx, helperTimeout)
		defer cancel()
		if err := b.removeCopies(cctx, r); err != nil {
			return helperErr(err)
		}
	}
	if _, err := b.db.Exec(`DELETE FROM backup_runs WHERE id = ?`, id); err != nil {
		return err
	}
	return nil
}

// ---- HTTP handlers ----

type backupHandler struct {
	bk *Backups
}

func idParam(c fiber.Ctx, what string) (int64, error) {
	n, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return 0, api.Err(fiber.StatusNotFound, "not_found", what+" not found")
	}
	return n, nil
}

func (h *backupHandler) listJobs(c fiber.Ctx) error {
	q, err := api.ParseList(c, jobSort, jobFilter, "domain")
	if err != nil {
		return err
	}
	jobs, total, err := h.bk.ListJobs(q)
	if err != nil {
		return err
	}
	return api.List(c, jobs, q, total)
}

func (h *backupHandler) createJob(c fiber.Ctx) error {
	in, err := api.Bind[jobReq](c)
	if err != nil {
		return err
	}
	j, err := h.bk.CreateJob(in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusCreated).JSON(api.Envelope{Data: j})
}

func (h *backupHandler) updateJob(c fiber.Ctx) error {
	id, err := idParam(c, "backup job")
	if err != nil {
		return err
	}
	in, err := api.Bind[jobReq](c)
	if err != nil {
		return err
	}
	j, err := h.bk.UpdateJob(id, in)
	if err != nil {
		return err
	}
	return api.OK(c, j)
}

func (h *backupHandler) deleteJob(c fiber.Ctx) error {
	id, err := idParam(c, "backup job")
	if err != nil {
		return err
	}
	if err := h.bk.DeleteJob(id); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}

func (h *backupHandler) runJob(c fiber.Ctx) error {
	id, err := idParam(c, "backup job")
	if err != nil {
		return err
	}
	r, err := h.bk.RunJob(id)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: r})
}

func (h *backupHandler) listRuns(c fiber.Ctx) error {
	q, err := api.ParseList(c, runSort, runFilter, "-started_at")
	if err != nil {
		return err
	}
	out, total, err := h.bk.ListRuns(q)
	if err != nil {
		return err
	}
	return api.List(c, out, q, total)
}

func (h *backupHandler) restore(c fiber.Ctx) error {
	id, err := idParam(c, "backup run")
	if err != nil {
		return err
	}
	in, err := api.Bind[restoreReq](c)
	if err != nil {
		return err
	}
	r, err := h.bk.RestoreRun(id, in)
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: r})
}

func (h *backupHandler) deleteRun(c fiber.Ctx) error {
	id, err := idParam(c, "backup run")
	if err != nil {
		return err
	}
	if err := h.bk.DeleteRun(context.Background(), id); err != nil {
		return err
	}
	return api.OK(c, fiber.Map{})
}
