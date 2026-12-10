package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"log"
	"net"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

const (
	appCreationPending = "pending"
	appCreationReady   = "ready"
	appCreationFailed  = "failed"
	// Allow time for the helper's 30-minute tool timeout and a final scan.
	appCreationExpiry = 35 * time.Minute
)

type appSiteCreations struct {
	sites *sites
}

type appSiteCreation struct {
	jobID, key, tool, domain, email string
	startedAt                       int64
}

type appSiteStatus struct {
	SiteID int64  `json:"site_id,omitempty"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
}

func isAppInstall(tool string) bool {
	return tool == rpc.ToolWPInstall || tool == rpc.ToolLaravelNew
}

// start reserves the domain and records the job before the helper can begin
// installing. Only the data needed to finish registration is persisted.
func (a *appSiteCreations) start(args rpc.ToolRunArgs, https *httpsRequest) (rpc.ToolRunResult, error) {
	s := a.sites
	s.mu.Lock()
	defer s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), toolHelperTimeout)
	defer cancel()
	args.CreationKey = rand.Text()
	if err := rpc.CheckToolRunArgs(args); err != nil {
		return rpc.ToolRunResult{}, asyncJobErr(err)
	}
	jobID := rpc.AppJobID(args.CreationKey)
	var exists bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sites WHERE domain = ?
		UNION ALL SELECT 1 FROM site_creations WHERE domain = ?
		UNION ALL SELECT 1 FROM app_site_creations WHERE domain = ? AND state = ?)`,
		args.Domain, args.Domain, args.Domain, appCreationPending).Scan(&exists)
	if err != nil {
		return rpc.ToolRunResult{}, err
	}
	if exists {
		return rpc.ToolRunResult{}, api.Err(fiber.StatusConflict, "site_exists", "A site or a creation attempt for this domain already exists.")
	}

	email := ""
	if https != nil {
		email = https.Email
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO app_site_creations (job_id, creation_key, tool, domain, https_email, started_at)
		VALUES (?, ?, ?, ?, ?, ?)`, jobID, args.CreationKey, args.Tool, args.Domain, email, time.Now().Unix()); err != nil {
		return rpc.ToolRunResult{}, err
	}
	result, err := s.h.ToolsRun(ctx, args)
	if err == nil && result.Job == jobID {
		return result, nil
	}
	if err == nil {
		log.Printf("application creation %s: helper returned a different job ID", jobID)
		return rpc.ToolRunResult{}, api.Err(fiber.StatusBadGateway, "helper_unavailable", "The helper returned an unexpected job identity.")
	}
	var rejected *rpc.Error
	var dial *net.OpError
	if errors.As(err, &rejected) || errors.As(err, &dial) && dial.Op == "dial" {
		// The helper rejected the request or no request reached it.
		cleanup, stop := context.WithTimeout(context.Background(), toolHelperTimeout)
		defer stop()
		if _, removeErr := s.db.ExecContext(cleanup, `DELETE FROM app_site_creations WHERE job_id = ?`, jobID); removeErr != nil {
			log.Printf("remove rejected application creation %s: %v", jobID, removeErr)
		}
		return rpc.ToolRunResult{}, asyncJobErr(err)
	}
	// The reply may have been lost after the helper started. Keep the reservation
	// and observe the preassigned job rather than asking the user to dispatch it again.
	log.Printf("application creation %s: helper start reply unavailable: %v", jobID, err)
	return rpc.ToolRunResult{Job: jobID}, nil
}

func (a *appSiteCreations) status(ctx context.Context, jobID string) (*appSiteStatus, error) {
	var status appSiteStatus
	err := a.sites.db.QueryRowContext(ctx, `SELECT COALESCE(site_id, 0), state, error
		FROM app_site_creations WHERE job_id = ?`, jobID).Scan(&status.SiteID, &status.State, &status.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &status, nil
}

func (a *appSiteCreations) run(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := a.processJobs(ctx); err != nil && ctx.Err() == nil {
			log.Printf("application site creation worker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *appSiteCreations) pending(ctx context.Context) ([]appSiteCreation, error) {
	rows, err := a.sites.db.QueryContext(ctx, `SELECT job_id, creation_key, tool, domain, https_email, started_at
		FROM app_site_creations WHERE state = ? ORDER BY started_at, job_id`, appCreationPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []appSiteCreation
	for rows.Next() {
		var job appSiteCreation
		if err := rows.Scan(&job.jobID, &job.key, &job.tool, &job.domain, &job.email, &job.startedAt); err != nil {
			return nil, err
		}
		pending = append(pending, job)
	}
	return pending, rows.Err()
}

func (a *appSiteCreations) processJobs(ctx context.Context) error {
	pending, err := a.pending(ctx)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return a.processLegacyJobs(ctx)
	}
	call, cancel := context.WithTimeout(ctx, toolHelperTimeout)
	defer cancel()
	summaries, err := a.sites.h.ToolsList(call)
	if err != nil {
		return err
	}
	jobs := make(map[string]rpc.ToolJob, len(summaries.Jobs))
	for _, j := range summaries.Jobs {
		jobs[j.ID] = j
	}
	for _, job := range pending {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.processJob(ctx, job, jobs[job.jobID]); err != nil && ctx.Err() == nil {
			log.Printf("finish application site creation %s: %v", job.jobID, err)
		}
	}
	return a.processLegacyJobs(ctx)
}

func (a *appSiteCreations) processJob(ctx context.Context, job appSiteCreation, summary rpc.ToolJob) error {
	s := a.sites
	s.mu.Lock()
	defer s.mu.Unlock()
	if summary.ID != "" && summary.Domain == job.domain && summary.Tool == job.tool {
		switch summary.State {
		case rpc.ToolRunning:
			return nil
		case rpc.ToolOK:
		default:
			return a.fail(ctx, job, "The application install failed. Check the job output.")
		}
	}
	call, cancel := context.WithTimeout(ctx, helperTimeout)
	defer cancel()
	// After a helper restart, the active account and a panel vhost with this
	// creation identity are sufficient evidence that the application was installed.
	result, err := s.h.ScanAppSite(call, job.domain, job.key)
	if err != nil {
		return err
	}
	if len(result.Sites) == 0 {
		if time.Since(time.Unix(job.startedAt, 0)) >= appCreationExpiry {
			return a.fail(ctx, job, "The application install did not leave a completed site.")
		}
		return nil
	}
	c := result.Sites[0]
	wantType := "wordpress"
	if job.tool == rpc.ToolLaravelNew {
		wantType = "laravel"
	}
	if c.Domain != job.domain || c.Type != wantType {
		return errors.New("application site does not match the creation request")
	}
	if !c.Importable {
		// Host prerequisites may become valid again, for example after restoring PHP.
		return errors.New(c.Reason)
	}
	return a.register(ctx, job, c)
}

func (a *appSiteCreations) fail(ctx context.Context, job appSiteCreation, message string) error {
	_, err := a.sites.db.ExecContext(ctx, `UPDATE app_site_creations SET state = ?, error = ?, https_email = ''
		WHERE job_id = ? AND state = ?`, appCreationFailed, message, job.jobID, appCreationPending)
	return err
}

func (a *appSiteCreations) register(ctx context.Context, job appSiteCreation, discovered rpc.ScannedSite) error {
	s := a.sites
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var pending bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM app_site_creations WHERE job_id = ? AND state = ?)`,
		job.jobID, appCreationPending).Scan(&pending); err != nil || !pending {
		return err
	}
	st := scannedSite(discovered, false)
	id, err := s.insertSite(ctx, tx, st)
	if err != nil {
		return err
	}
	if job.email != "" {
		if err := enqueueHTTPS(ctx, tx, &id, &job.jobID, st.Domain, job.email, false); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE app_site_creations SET site_id = ?, state = ?, https_email = ''
		WHERE job_id = ?`, id, appCreationReady, job.jobID); err != nil {
		return err
	}
	return tx.Commit()
}

// Requests created by earlier versions did not record an application identity.
// Preserve their import behavior while handing attached sites to the HTTPS worker.
func (a *appSiteCreations) processLegacyJobs(ctx context.Context) error {
	requests := httpsRequests{db: a.sites.db}
	jobs, err := requests.waitingForApp(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if _, err := a.linkLegacySite(ctx, requests, job); err != nil && !errors.Is(err, errHTTPSJobGone) {
			log.Printf("register legacy application site %s: %v", job.domain, err)
		}
	}
	return ctx.Err()
}

func (a *appSiteCreations) linkLegacySite(ctx context.Context, requests httpsRequests, j httpsJob) (httpsJob, error) {
	s := a.sites
	call, cancel := context.WithTimeout(ctx, toolHelperTimeout)
	defer cancel()
	jobs, err := s.h.ToolsList(call) // Reading job summaries does not consume installer credentials.
	if err != nil {
		return httpsJob{}, err
	}
	for _, job := range jobs.Jobs {
		if job.ID != j.tool || job.Domain != j.domain {
			continue
		}
		if job.State == rpc.ToolRunning {
			return httpsJob{}, nil
		}
		if job.State != rpc.ToolOK {
			return httpsJob{}, requests.setPhase(ctx, j, httpsFailed, "The application install failed. Check the job output.")
		}
		break
	}
	// The helper can forget completed jobs on restart. Recover from the installer
	// vhost, which is written only after the application hook succeeds.
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := requests.checkCurrent(ctx, j); err != nil {
		return httpsJob{}, err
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
				return httpsJob{}, requests.setPhase(ctx, j, httpsFailed, "The installed site could not be imported. Check the job output and import the site before setting up HTTPS.")
			}
			return httpsJob{}, importErr
		}
		id, err = sites[0].ID, nil
	}
	if err != nil {
		return httpsJob{}, err
	}
	return requests.attachInstalled(ctx, j, id)
}
