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

// Allow time for the helper's 30-minute tool timeout and a final scan.
const appCreationExpiry = 35 * time.Minute

func isAppInstall(tool string) bool {
	return tool == rpc.ToolWPInstall || tool == rpc.ToolLaravelNew
}

// startApp reserves the domain and records the job before the helper can begin
// installing. Only the data needed to finish registration is persisted.
func (r siteCreations) startApp(args rpc.ToolRunArgs, https *httpsRequest) (rpc.ToolRunResult, error) {
	s := r.sites
	s.mu.Lock()
	defer s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), toolHelperTimeout)
	defer cancel()
	args.CreationKey = rand.Text()
	if err := rpc.CheckToolRunArgs(args); err != nil {
		return rpc.ToolRunResult{}, asyncJobErr(err)
	}
	jobID := rpc.AppJobID(args.CreationKey)
	attempt := siteCreation{domain: args.Domain, key: args.CreationKey, jobID: jobID, tool: args.Tool}
	if https != nil {
		attempt.httpsEmail = https.Email
	}
	attempt, err := r.reserve(ctx, attempt)
	if err != nil {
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
		if removeErr := r.cancelApp(cleanup, attempt); removeErr != nil {
			log.Printf("remove rejected application creation %s: %v", jobID, removeErr)
		}
		return rpc.ToolRunResult{}, asyncJobErr(err)
	}
	// The reply may have been lost after the helper started. Keep the reservation
	// and observe the preassigned job rather than asking the user to dispatch it again.
	log.Printf("application creation %s: helper start reply unavailable: %v", jobID, err)
	return rpc.ToolRunResult{Job: jobID}, nil
}

func (r siteCreations) runApps(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := r.processAppJobs(ctx); err != nil && ctx.Err() == nil {
			log.Printf("application site creation worker: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (r siteCreations) processAppJobs(ctx context.Context) error {
	pending, err := r.pendingApps(ctx)
	if err != nil {
		return err
	}
	if len(pending) == 0 {
		return r.processLegacyJobs(ctx)
	}
	call, cancel := context.WithTimeout(ctx, toolHelperTimeout)
	defer cancel()
	summaries, err := r.sites.h.ToolsList(call)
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
		if err := r.recoverApp(ctx, job, jobs[job.jobID]); err != nil && ctx.Err() == nil {
			log.Printf("finish application site creation %s: %v", job.jobID, err)
		}
	}
	return r.processLegacyJobs(ctx)
}

func (r siteCreations) recoverApp(ctx context.Context, job siteCreation, summary rpc.ToolJob) error {
	s := r.sites
	s.mu.Lock()
	defer s.mu.Unlock()
	if summary.ID != "" && summary.Domain == job.domain && summary.Tool == job.tool {
		switch summary.State {
		case rpc.ToolRunning:
			return nil
		case rpc.ToolOK:
		default:
			return r.failApp(ctx, job, "The application install failed. Check the job output.")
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
			return r.failApp(ctx, job, "The application install did not leave a completed site.")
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
	_, err = r.complete(ctx, job, scannedSite(c, false))
	return err
}

// Requests created by earlier versions did not record an application identity.
// Preserve their import behavior while handing attached sites to the HTTPS worker.
func (r siteCreations) processLegacyJobs(ctx context.Context) error {
	requests := httpsRequests{db: r.sites.db}
	jobs, err := requests.waitingForApp(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if _, err := r.linkLegacySite(ctx, requests, job); err != nil && !errors.Is(err, errHTTPSJobGone) {
			log.Printf("register legacy application site %s: %v", job.domain, err)
		}
	}
	return ctx.Err()
}

func (r siteCreations) linkLegacySite(ctx context.Context, requests httpsRequests, j httpsJob) (httpsJob, error) {
	s := r.sites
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
