package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

type httpsRequest struct {
	Email string `json:"email" validate:"omitempty,acme_email"`
}

// httpsSetup owns the persisted request from enqueue through activation. Site
// import and changes to Serving configuration are delegated to sites.
type httpsSetup struct {
	sites *sites
}

type httpsPhase string

const (
	httpsIdle          httpsPhase = "idle"
	httpsWaitingForApp httpsPhase = "waiting_for_app"
	httpsQueued        httpsPhase = "queued"
	httpsIssuing       httpsPhase = "issuing"
	httpsActivating    httpsPhase = "activating"
	httpsReady         httpsPhase = "ready"
	httpsFailed        httpsPhase = "failed"

	httpsRunning = "state IN ('" + string(httpsQueued) + "', '" + string(httpsIssuing) + "', '" + string(httpsActivating) + "')"
)

var errHTTPSJobGone = errors.New("HTTPS setup request no longer current")

type httpsStatus struct {
	State       httpsPhase `json:"state"`
	Error       string     `json:"error,omitempty"`
	Certificate *Cert      `json:"certificate"`
	CanActivate bool       `json:"can_activate"`
}

type toolHTTPSStatus struct {
	SiteID int64      `json:"site_id,omitempty"`
	State  httpsPhase `json:"state"`
	Error  string     `json:"error,omitempty"`
}

// queueNewSiteHTTPS records the request in the transaction that creates the
// site, so the worker can only see a request whose site has been recorded.
func queueNewSiteHTTPS(ctx context.Context, tx *sql.Tx, siteID int64, domain string, request *httpsRequest) error {
	if request == nil {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO site_https_setup (site_id, domain, email, state, generation) VALUES (?, ?, ?, ?, ?)`,
		siteID, domain, request.Email, httpsQueued, rand.Text())
	return err
}

func (q *httpsSetup) queueForTool(tool, domain, email string) error {
	_, err := q.sites.db.Exec(`INSERT INTO site_https_setup (tool_job, domain, email, state, generation) VALUES (?, ?, ?, ?, ?)`,
		tool, domain, email, httpsWaitingForApp, rand.Text())
	return err
}

func (q *httpsSetup) statusForTool(ctx context.Context, tool string) (*toolHTTPSStatus, error) {
	var status toolHTTPSStatus
	err := q.sites.db.QueryRowContext(ctx, `SELECT COALESCE(site_id, 0), state, error FROM site_https_setup WHERE tool_job = ?`, tool).
		Scan(&status.SiteID, &status.State, &status.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &status, nil
}

func (q *httpsSetup) status(c fiber.Ctx) error {
	id, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return notFound()
	}
	var status httpsStatus
	var domain string
	var ssl, running bool
	// Read the served state and request from the same snapshot so a completed
	// activation cannot be mistaken for a stale "ready" state.
	err = q.sites.db.QueryRowContext(c.Context(), `SELECT sites.domain, sites.ssl, COALESCE(state, ?),
		COALESCE(error, ''), COALESCE(`+httpsRunning+`, 0)
		FROM sites LEFT JOIN site_https_setup ON sites.id = site_https_setup.site_id
		WHERE sites.id = ?`, httpsIdle, id).Scan(&domain, &ssl, &status.State, &status.Error, &running)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound()
	}
	if err != nil {
		return err
	}
	if !ssl && status.State == httpsReady {
		status.State = httpsIdle
	}
	if !running {
		info, err := callHelper(toolHelperTimeout, certErr, func(ctx context.Context) (rpc.CertGetResult, error) {
			return q.sites.h.CertGet(ctx, domain)
		})
		if err != nil {
			return err
		}
		if info.Certificate != nil {
			decorated := (&certs{now: time.Now}).decorate(*info.Certificate)
			status.CanActivate = info.CoversSite && isCurrentCert(*info.Certificate)
			status.Certificate = &decorated
		}
	}
	return api.OK(c, status)
}

func (q *httpsSetup) queue(c fiber.Ctx) error {
	in, err := api.Bind[httpsRequest](c)
	if err != nil {
		return err
	}
	err = mutate(&q.sites.mu, func(ctx context.Context) error {
		st, err := q.activeSite(c.Params("id"))
		if err != nil {
			return err
		}
		_, err = q.sites.db.ExecContext(ctx, `INSERT INTO site_https_setup (site_id, domain, email, state, generation) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(site_id) DO UPDATE SET state = excluded.state, email = excluded.email, error = '', generation = excluded.generation
			WHERE NOT (`+httpsRunning+`)`, st.ID, st.Domain, in.Email, httpsQueued, rand.Text())
		return err
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: httpsStatus{State: httpsQueued}})
}

func (q *httpsSetup) disable(c fiber.Ctx) error {
	err := mutate(&q.sites.mu, func(ctx context.Context) error {
		st, err := q.sites.get(c.Params("id"))
		if err != nil {
			return err
		}
		var pending bool
		err = q.sites.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM site_https_setup WHERE site_id = ?
			AND `+httpsRunning+`)`, st.ID).Scan(&pending)
		if err != nil {
			return err
		}
		if pending {
			return api.Err(fiber.StatusConflict, "busy", "Wait for HTTPS setup to finish before turning it off.")
		}
		if err := q.sites.setSiteHTTPS(ctx, st, false); err != nil {
			return err
		}
		_, err = q.sites.db.ExecContext(ctx, `UPDATE site_https_setup SET state = ?, error = '' WHERE site_id = ?`, httpsIdle, st.ID)
		return err
	})
	if err != nil {
		return err
	}
	return api.OK(c, httpsStatus{State: httpsIdle})
}

type httpsJob struct {
	id         int64
	siteID     int64
	tool       string
	domain     string
	email      string
	phase      httpsPhase
	generation string
}

func (q *httpsSetup) run(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for ctx.Err() == nil {
		if err := q.processJobs(ctx); err != nil && ctx.Err() == nil {
			log.Printf("site HTTPS worker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (q *httpsSetup) processJobs(ctx context.Context) error {
	rows, err := q.sites.db.QueryContext(ctx, `SELECT id, COALESCE(site_id, 0), COALESCE(tool_job, ''), domain, email, state, generation
		FROM site_https_setup WHERE state = ? OR `+httpsRunning+` ORDER BY id`, httpsWaitingForApp)
	if err != nil {
		return err
	}
	var jobs []httpsJob
	for rows.Next() {
		var j httpsJob
		if err := rows.Scan(&j.id, &j.siteID, &j.tool, &j.domain, &j.email, &j.phase, &j.generation); err != nil {
			rows.Close()
			return err
		}
		jobs = append(jobs, j)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, j := range jobs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := q.processJob(ctx, j); err != nil && !errors.Is(err, errHTTPSJobGone) {
			log.Printf("HTTPS setup for %s: %v", j.domain, err)
		}
	}
	return nil
}

func (q *httpsSetup) processJob(ctx context.Context, j httpsJob) error {
	if j.siteID == 0 {
		id, done, err := q.linkInstalledSite(ctx, j)
		if err != nil || !done {
			return err
		}
		j.siteID = id
		j.phase = httpsQueued
	}
	return q.activate(ctx, j)
}

func (q *httpsSetup) finish(ctx context.Context, j httpsJob, err error) error {
	if errors.Is(err, errHTTPSJobGone) {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err() // Retry an interrupted request on startup.
	}
	if err == nil {
		return q.setPhase(ctx, j, httpsReady, "")
	}
	var ae *api.Error
	message := "HTTPS setup failed. Try again from the site’s Network & HTTPS tab."
	if errors.As(err, &ae) {
		message = ae.Message
		if len(ae.Fields) > 0 {
			message = ae.Fields[0].Message
		}
	}
	return q.setPhase(ctx, j, httpsFailed, message)
}

func (q *httpsSetup) setPhase(ctx context.Context, j httpsJob, phase httpsPhase, message string) error {
	clearEmail := phase == httpsReady || phase == httpsFailed
	res, err := q.sites.db.ExecContext(ctx, `UPDATE site_https_setup SET state = ?, error = ?,
		email = CASE WHEN ? THEN '' ELSE email END WHERE id = ? AND generation = ?`, phase, message, clearEmail, j.id, j.generation)
	return checkHTTPSJobWrite(res, err)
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

func (q *httpsSetup) linkInstalledSite(ctx context.Context, j httpsJob) (int64, bool, error) {
	s := q.sites
	call, cancel := context.WithTimeout(ctx, toolHelperTimeout)
	defer cancel()
	jobs, err := s.h.ToolsList(call) // Reading job summaries does not consume installer credentials.
	if err != nil {
		return 0, false, err
	}
	for _, job := range jobs.Jobs {
		if job.ID != j.tool || job.Domain != j.domain {
			continue
		}
		if job.State == rpc.ToolRunning {
			return 0, false, nil
		}
		if job.State != rpc.ToolOK {
			return 0, false, q.setPhase(ctx, j, httpsFailed, "The application install failed. Check the job output.")
		}
		break
	}
	// The helper can forget completed jobs on restart. Recover from the installer
	// vhost, which is written only after the application hook succeeds.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := q.checkCurrent(ctx, j); err != nil {
		return 0, false, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `SELECT id FROM sites WHERE domain = ?`, j.domain).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		importCtx, stop := context.WithTimeout(ctx, helperTimeout)
		defer stop()
		sites, importErr := s.importScannedLocked(importCtx, []string{j.domain})
		if importErr != nil {
			var ae *api.Error
			if errors.As(importErr, &ae) && ae.Code == "validation_failed" {
				return 0, false, q.setPhase(ctx, j, httpsFailed, "The installed site could not be imported. Check the job output and import the site before setting up HTTPS.")
			}
			return 0, false, importErr
		}
		id, err = sites[0].ID, nil
	}
	if err != nil {
		return 0, false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM site_https_setup WHERE site_id = ? AND tool_job IS NULL`, id); err != nil {
		return 0, false, err
	}
	res, err := tx.ExecContext(ctx, `UPDATE site_https_setup SET site_id = ?, state = ? WHERE id = ? AND generation = ?`,
		id, httpsQueued, j.id, j.generation)
	if err := checkHTTPSJobWrite(res, err); err != nil {
		return 0, false, err
	}
	err = tx.Commit()
	return id, err == nil, err
}

func (q *httpsSetup) activeSite(id string) (*Site, error) {
	st, err := q.sites.get(id)
	if err != nil {
		return nil, err
	}
	if st.Status != "active" {
		return nil, api.Err(fiber.StatusUnprocessableEntity, "no_site", "Enable the site before setting up HTTPS.")
	}
	return st, nil
}

func (q *httpsSetup) checkCurrent(ctx context.Context, j httpsJob) error {
	var exists bool
	err := q.sites.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM site_https_setup WHERE id = ? AND generation = ?)`, j.id, j.generation).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		return errHTTPSJobGone
	}
	return nil
}

func (q *httpsSetup) activate(ctx context.Context, j httpsJob) error {
	id := strconv.FormatInt(j.siteID, 10)
	st, err := q.activeSite(id)
	if err != nil {
		return q.finish(ctx, j, err)
	}
	if j.phase == httpsActivating && st.SSL {
		// The previous worker saved the site but could not publish completion.
		return q.finish(ctx, j, nil)
	}
	call, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	cert, err := q.sites.h.CertGet(call, j.domain)
	if err != nil {
		return q.finish(ctx, j, certErr(err))
	}
	if cert.Certificate == nil || cert.Certificate.Source == rpc.SourceACME && (!cert.CoversSite || !isCurrentCert(*cert.Certificate)) {
		if !rpc.ValidEmail(j.email) {
			return q.finish(ctx, j, api.Err(fiber.StatusUnprocessableEntity, "email_required", "Enter an email address to request a Let’s Encrypt certificate."))
		}
		if err := q.setPhase(ctx, j, httpsIssuing, ""); err != nil {
			return err
		}
		if _, err := q.sites.h.CertIssue(call, rpc.CertIssueArgs{Domain: j.domain, Email: j.email}); err != nil {
			return q.finish(ctx, j, certErr(err))
		}
	}
	if err := q.setPhase(ctx, j, httpsActivating, ""); err != nil {
		return err
	}
	err = mutate(&q.sites.mu, func(ctx context.Context) error {
		// The site may have been deleted while the worker was checking or
		// issuing a certificate, and SQLite can reuse both numeric IDs.
		if err := q.checkCurrent(ctx, j); err != nil {
			return err
		}
		current, err := q.activeSite(id)
		if err != nil {
			return err
		}
		return q.sites.setSiteHTTPS(ctx, current, true)
	})
	return q.finish(ctx, j, err)
}

func isCurrentCert(cert rpc.CertInfo) bool {
	now := time.Now()
	return !now.Before(cert.NotBefore) && now.Before(cert.NotAfter)
}
