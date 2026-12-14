package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"meow/internal/panel/auth"
)

type httpsPhase string

const (
	httpsIdle          httpsPhase = "idle"
	httpsWaitingForApp httpsPhase = "waiting_for_app"
	httpsQueued        httpsPhase = "queued"
	httpsIssuing       httpsPhase = "issuing"
	httpsActivating    httpsPhase = "activating"
	httpsReady         httpsPhase = "ready"
	httpsFailed        httpsPhase = "failed"

	httpsRunning    = "state IN ('" + string(httpsQueued) + "', '" + string(httpsIssuing) + "', '" + string(httpsActivating) + "')"
	httpsCurrentJob = "id = ? AND generation = ?"
)

var errHTTPSJobGone = errors.New("HTTPS setup request no longer current")

type httpsJob struct {
	id         int64
	siteID     int64
	tool       string
	domain     string
	email      string
	phase      httpsPhase
	generation string
}

// httpsRequests owns durable enrollment, status snapshots, and changes guarded
// by the request generation. The worker owns when to activate serving.
type httpsRequests struct {
	db *sql.DB
}

func (r httpsRequests) queueForSite(ctx context.Context, siteID int64, domain, email string) error {
	return enqueueHTTPS(ctx, r.db, &siteID, nil, domain, email, true)
}

func enqueueHTTPS(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, siteID *int64, tool *string, domain, email string, replaceInactive bool) error {
	phase := httpsQueued
	if siteID == nil {
		phase = httpsWaitingForApp
	}
	query := `INSERT INTO site_https_setup (site_id, tool_job, domain, email, state, generation) VALUES (?, ?, ?, ?, ?, ?)`
	if replaceInactive {
		query += ` ON CONFLICT(site_id) DO UPDATE SET state = excluded.state, email = excluded.email, error = '', www_skipped = 0, generation = excluded.generation
			WHERE NOT (` + httpsRunning + `)`
	}
	_, err := db.ExecContext(ctx, query, siteID, tool, domain, email, phase, rand.Text())
	return err
}

func (r httpsRequests) toolStatus(ctx context.Context, tool string) (*toolHTTPSStatus, error) {
	var status toolHTTPSStatus
	err := r.db.QueryRowContext(ctx, `SELECT COALESCE(site_id, 0), state, error, www_skipped FROM site_https_setup WHERE tool_job = ?
		UNION ALL SELECT 0, ?, '', 0 FROM app_site_creations WHERE job_id = ? AND state = ? AND (enable_https = 1 OR https_email <> '')`,
		tool, httpsWaitingForApp, tool, appCreationPending).
		Scan(&status.SiteID, &status.State, &status.Error, &status.WWWSkipped)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &status, nil
}

type httpsSiteSnapshot struct {
	domain     string
	phase      httpsPhase
	message    string
	running    bool
	wwwSkipped bool
}

// siteStatus reads the site's serving flag and its request phase in the
// same snapshot. A site that is not there (for u) is notFound.
func (r httpsRequests) siteStatus(ctx context.Context, records *siteRecords, u *auth.User, id int64) (httpsSiteSnapshot, error) {
	var status httpsSiteSnapshot
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return status, err
	}
	defer tx.Rollback()
	st, err := records.findTx(ctx, tx, u, id)
	if err != nil {
		return status, err
	}
	status.domain = st.Domain
	err = tx.QueryRowContext(ctx, `SELECT state, error, `+httpsRunning+`, www_skipped
		FROM site_https_setup WHERE site_id = ?`, id).Scan(&status.phase, &status.message, &status.running, &status.wwwSkipped)
	if errors.Is(err, sql.ErrNoRows) {
		status.phase, err = httpsIdle, nil
	}
	if err != nil {
		return status, err
	}
	if !st.SSL && status.phase == httpsReady {
		status.phase = httpsIdle
	}
	return status, tx.Commit()
}

func (r httpsRequests) isRunning(ctx context.Context, siteID int64) (bool, error) {
	var pending bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM site_https_setup WHERE site_id = ?
		AND `+httpsRunning+`)`, siteID).Scan(&pending)
	return pending, err
}

func (r httpsRequests) clear(ctx context.Context, siteID int64) error {
	_, err := r.db.ExecContext(ctx, `UPDATE site_https_setup SET state = ?, error = '', www_skipped = 0 WHERE site_id = ?`, httpsIdle, siteID)
	return err
}

// markWWWSkipped records that the certificate left out www.<domain>.
func (r httpsRequests) markWWWSkipped(ctx context.Context, j httpsJob) error {
	return checkHTTPSJobWrite(r.db.ExecContext(ctx, `UPDATE site_https_setup SET www_skipped = 1 WHERE `+httpsCurrentJob, j.id, j.generation))
}

func (r httpsRequests) pending(ctx context.Context) ([]httpsJob, error) {
	return r.findJobs(ctx, httpsRunning)
}

func (r httpsRequests) waitingForApp(ctx context.Context) ([]httpsJob, error) {
	return r.findJobs(ctx, "state = ?", httpsWaitingForApp)
}

func (r httpsRequests) findJobs(ctx context.Context, where string, args ...any) ([]httpsJob, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, COALESCE(site_id, 0), COALESCE(tool_job, ''), domain, email, state, generation
		FROM site_https_setup WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []httpsJob
	for rows.Next() {
		var j httpsJob
		if err := rows.Scan(&j.id, &j.siteID, &j.tool, &j.domain, &j.email, &j.phase, &j.generation); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func (r httpsRequests) setPhase(ctx context.Context, j httpsJob, phase httpsPhase, message string) error {
	clearEmail := phase == httpsReady || phase == httpsFailed
	return checkHTTPSJobWrite(r.db.ExecContext(ctx, `UPDATE site_https_setup SET state = ?, error = ?,
		email = CASE WHEN ? THEN '' ELSE email END WHERE `+httpsCurrentJob, phase, message, clearEmail, j.id, j.generation))
}

func checkHTTPSJobWrite(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return errHTTPSJobGone
	}
	return err
}

func (r httpsRequests) checkCurrent(ctx context.Context, j httpsJob) error {
	var exists bool
	err := r.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM site_https_setup WHERE `+httpsCurrentJob+`)`, j.id, j.generation).Scan(&exists)
	if err == nil && !exists {
		return errHTTPSJobGone
	}
	return err
}

// attachInstalled replaces a site-only request with the application request in
// one transaction, preserving the tool job's identity for its status endpoint.
func (r httpsRequests) attachInstalled(ctx context.Context, j httpsJob, siteID int64) (httpsJob, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return httpsJob{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM site_https_setup WHERE site_id = ? AND tool_job IS NULL`, siteID); err != nil {
		return httpsJob{}, err
	}
	if err := checkHTTPSJobWrite(tx.ExecContext(ctx, `UPDATE site_https_setup SET site_id = ?, state = ? WHERE `+httpsCurrentJob,
		siteID, httpsQueued, j.id, j.generation)); err != nil {
		return httpsJob{}, err
	}
	if err := tx.Commit(); err != nil {
		return httpsJob{}, err
	}
	j.siteID = siteID
	j.phase = httpsQueued
	return j, nil
}
