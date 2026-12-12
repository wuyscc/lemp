package server

import (
	"context"
	"errors"
	"log"
	"strconv"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/helper/rpc"
)

type httpsRequest struct {
	Email string `json:"email" validate:"omitempty,acme_email"`
}

// httpsSetup owns the persisted request from enqueue through activation. Changes
// to Serving configuration are delegated to sites.
type httpsSetup struct {
	sites *sites
}

// httpsStatus.WWWSkipped: the certificate this setup requested left out
// www.<domain> because it had no DNS record, so the site no longer serves it.
type httpsStatus struct {
	State       httpsPhase `json:"state"`
	Error       string     `json:"error,omitempty"`
	Certificate *Cert      `json:"certificate"`
	CanActivate bool       `json:"can_activate"`
	WWWSkipped  bool       `json:"www_skipped"`
}

type toolHTTPSStatus struct {
	SiteID     int64      `json:"site_id,omitempty"`
	State      httpsPhase `json:"state"`
	Error      string     `json:"error,omitempty"`
	WWWSkipped bool       `json:"www_skipped"`
}

func (q *httpsSetup) requests() httpsRequests {
	return httpsRequests{db: q.sites.db}
}

func (q *httpsSetup) status(c fiber.Ctx) error {
	id, err := strconv.ParseInt(c.Params("id"), 10, 64)
	if err != nil {
		return notFound()
	}
	snapshot, err := q.requests().siteStatus(c.Context(), q.sites.records, actingUser(c), id)
	if err != nil {
		return err
	}
	status := httpsStatus{State: snapshot.phase, Error: snapshot.message, WWWSkipped: snapshot.wwwSkipped}
	if !snapshot.running {
		info, err := callHelper(toolHelperTimeout, certErr, func(ctx context.Context) (rpc.CertGetResult, error) {
			return q.sites.h.CertGet(ctx, snapshot.domain)
		})
		if err != nil {
			return err
		}
		if info.Certificate != nil {
			now := time.Now()
			decorated := (&certs{now: func() time.Time { return now }}).decorate(*info.Certificate)
			status.CanActivate = info.CheckActivation(now) == nil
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
	u := actingUser(c)
	err = q.sites.records.mutate(func(ctx context.Context) error {
		st, err := q.activeSite(u, c.Params("id"))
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
	u := actingUser(c)
	err := q.sites.records.mutate(func(ctx context.Context) error {
		st, err := q.sites.records.find(u, c.Params("id"))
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
		if err := q.activate(ctx, j); err != nil && !errors.Is(err, errHTTPSJobGone) {
			log.Printf("HTTPS setup for %s: %v", j.domain, err)
		}
	}
	return nil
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

func (q *httpsSetup) activeSite(u *auth.User, id string) (*Site, error) {
	st, err := q.sites.records.find(u, id)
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
	st, err := q.activeSite(nil, id)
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
	if problem := cert.CheckActivation(time.Now()); problem != nil {
		if cert.Certificate != nil && cert.Certificate.Source != rpc.SourceACME {
			return q.finish(ctx, j, certErr(problem))
		}
		if !rpc.ValidEmail(j.email) {
			return q.finish(ctx, j, api.Err(fiber.StatusUnprocessableEntity, "email_required", "Enter an email address to request a Let’s Encrypt certificate."))
		}
		if err := requests.setPhase(ctx, j, httpsIssuing, ""); err != nil {
			return err
		}
		issued, err := q.sites.h.CertIssue(call, rpc.CertIssueArgs{Domain: j.domain, Email: j.email})
		if err != nil {
			return q.finish(ctx, j, certErr(err))
		}
		if issued.WWWSkipped {
			if err := requests.markWWWSkipped(ctx, j); err != nil {
				return err
			}
		}
	}
	if err := requests.setPhase(ctx, j, httpsActivating, ""); err != nil {
		return err
	}
	err = q.sites.records.mutate(func(ctx context.Context) error {
		// The site may have been deleted while the worker was checking or
		// issuing a certificate, and SQLite can reuse both numeric IDs.
		if err := requests.checkCurrent(ctx, j); err != nil {
			return err
		}
		current, err := q.activeSite(nil, id)
		if err != nil {
			return err
		}
		return q.sites.setSiteHTTPS(ctx, current, true)
	})
	return q.finish(ctx, j, err)
}
