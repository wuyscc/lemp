package server

import (
	"context"
	"runtime"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/buildinfo"
	"meow/internal/core/update"
	"meow/internal/panel/api"
)

const releaseCheckInterval = 12 * time.Hour

type releaseStatus struct {
	Current     string    `json:"current"`
	Latest      string    `json:"latest,omitempty"`
	ReleaseURL  string    `json:"release_url,omitempty"`
	Status      string    `json:"status,omitempty"`
	CheckedAt   time.Time `json:"checked_at,omitzero"`
	NextCheckAt time.Time `json:"next_check_at,omitzero"`
	CheckFailed bool      `json:"check_failed"`
	ServerTime  time.Time `json:"server_time"`
}

type releaseCheck struct {
	mu     sync.Mutex
	flight chan struct{}
	status releaseStatus
	now    func() time.Time
	lookup func(context.Context) (string, error)
}

func newReleaseCheck() *releaseCheck {
	return &releaseCheck{
		status: releaseStatus{Current: buildinfo.Version},
		now:    time.Now,
		lookup: func(ctx context.Context) (string, error) {
			return update.LatestRelease(ctx, nil, runtime.GOARCH)
		},
	}
}

func (r *releaseCheck) snapshot() releaseStatus {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

func (r *releaseCheck) refresh(ctx context.Context, force bool) (releaseStatus, error) {
	r.mu.Lock()
	if flight := r.flight; flight != nil {
		r.mu.Unlock()
		select {
		case <-flight:
			return r.snapshot(), nil
		case <-ctx.Done():
			return releaseStatus{}, ctx.Err()
		}
	}
	if !force && r.now().Before(r.status.NextCheckAt) {
		status := r.status
		r.mu.Unlock()
		return status, nil
	}
	r.flight = make(chan struct{})
	r.mu.Unlock()

	// The result is shared by all sessions, even if the initiating tab closes.
	checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tag, err := r.lookup(checkCtx)

	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	r.status.NextCheckAt = now.Add(releaseCheckInterval)
	r.status.CheckFailed = err != nil
	if err == nil {
		r.status.Latest = tag
		r.status.ReleaseURL = update.DefaultBaseURL + "/tag/" + tag
		r.status.CheckedAt = now
		order, comparable := update.CompareStableReleases(r.status.Current, tag)
		switch {
		case !comparable:
			r.status.Status = "development"
		case order < 0:
			r.status.Status = "update_available"
		case order > 0:
			r.status.Status = "ahead"
		default:
			r.status.Status = "up_to_date"
		}
	}
	close(r.flight)
	r.flight = nil
	return r.status, nil
}

func (r *releaseCheck) reply(c fiber.Ctx, status releaseStatus) error {
	status.ServerTime = r.now().UTC()
	return api.OK(c, status)
}

func (r *releaseCheck) show(c fiber.Ctx) error {
	return r.reply(c, r.snapshot())
}

func (r *releaseCheck) check(c fiber.Ctx) error {
	var req struct {
		Mode string `json:"mode"`
	}
	if err := c.Bind().JSON(&req); err != nil {
		return api.FieldErr("mode", "must be if_due or force")
	}
	if req.Mode != "if_due" && req.Mode != "force" {
		return api.FieldErr("mode", "must be if_due or force")
	}
	status, err := r.refresh(c.Context(), req.Mode == "force")
	if err != nil {
		return err
	}
	return r.reply(c, status)
}
