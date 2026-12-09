package server

import (
	"context"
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

func (q *httpsSetup) requests() httpsRequests {
	return httpsRequests{db: q.sites.db}
}

func (q *httpsSetup) status(c fiber.Ctx) error {
	id, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return notFound()
	}
	snapshot, err := q.requests().siteStatus(c.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound()
	}
	if err != nil {
		return err
	}
	status := httpsStatus{State: snapshot.phase, Error: snapshot.message}
	if !snapshot.running {
		info, err := callHelper(toolHelperTimeout, certErr, func(ctx context.Context) (rpc.CertGetResult, error) {
			return q.sites.h.CertGet(ctx, snapshot.domain)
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
		return q.requests().queueForSite(ctx, st.ID, st.Domain, in.Email)
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{Data: httpsStatus{State: httpsQueued}})
}

func (q *httpsSetup) disable(c fiber.Ctx) error {
	requests := q.requests()
	err := mutate(&q.sites.mu, func(ctx context.Context) error {
		st, err := q.sites.get(c.Params("id"))
		if err != nil {
			return err
		}
		pending, err := requests.isRunning(ctx, st.ID)
		if err != nil {
			return err
		}
		if pending {
			return api.Err(fiber.StatusConflict, "busy", "Wait for HTTPS setup to finish before turning it off.")
		}
		if err := q.sites.setSiteHTTPS(ctx, st, false); err != nil {
			return err
		}
		return requests.clear(ctx, st.ID)
	})
	if err != nil {
		return err
	}
	return api.OK(c, httpsStatus{State: httpsIdle})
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
	jobs, err := q.requests().pending(ctx)
	if err != nil {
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
		var err error
		j, err = q.linkInstalledSite(ctx, j)
		if err != nil || j.siteID == 0 {
			return err
		}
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
		return q.requests().setPhase(ctx, j, httpsReady, "")
	}
	var ae *api.Error
	message := "HTTPS setup failed. Try again from the site’s Network & HTTPS tab."
	if errors.As(err, &ae) {
		message = ae.Message
		if len(ae.Fields) > 0 {
			message = ae.Fields[0].Message
		}
	}
	return q.requests().setPhase(ctx, j, httpsFailed, message)
}

func (q *httpsSetup) linkInstalledSite(ctx context.Context, j httpsJob) (httpsJob, error) {
	s := q.sites
	requests := q.requests()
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

func (q *httpsSetup) activate(ctx context.Context, j httpsJob) error {
	requests := q.requests()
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
		if err := requests.setPhase(ctx, j, httpsIssuing, ""); err != nil {
			return err
		}
		if _, err := q.sites.h.CertIssue(call, rpc.CertIssueArgs{Domain: j.domain, Email: j.email}); err != nil {
			return q.finish(ctx, j, certErr(err))
		}
	}
	if err := requests.setPhase(ctx, j, httpsActivating, ""); err != nil {
		return err
	}
	err = mutate(&q.sites.mu, func(ctx context.Context) error {
		// The site may have been deleted while the worker was checking or
		// issuing a certificate, and SQLite can reuse both numeric IDs.
		if err := requests.checkCurrent(ctx, j); err != nil {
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
