package server

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/buildinfo"
	"meow/internal/core/update"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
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

type releaseNotes struct {
	Version          string `json:"version"`
	SHA256           string `json:"sha256,omitempty"`
	ReleaseURL       string `json:"release_url,omitempty"`
	Notes            string `json:"notes"`
	NotesUnavailable bool   `json:"notes_unavailable,omitempty"`
}

type selfUpdateStart struct {
	ID            string `json:"id"`
	Unit          string `json:"unit"`
	FromVersion   string `json:"from_version"`
	TargetVersion string `json:"target_version"`
}

type releaseCheck struct {
	mu             sync.Mutex
	flight         chan struct{}
	status         releaseStatus
	now            func() time.Time
	lookup         func(context.Context) (string, error)
	notesLookup    func(context.Context, string) (string, error)
	approvalLookup func(context.Context, string) (update.ReleaseApproval, error)
	notesTag       string
	notesBody      string
	h              *rpc.Client
}

func newReleaseCheck(h ...*rpc.Client) *releaseCheck {
	var client *rpc.Client
	if len(h) > 0 {
		client = h[0]
	}
	return &releaseCheck{
		status: releaseStatus{Current: buildinfo.Version},
		now:    time.Now,
		h:      client,
		lookup: func(ctx context.Context) (string, error) {
			return update.LatestRelease(ctx, nil, runtime.GOARCH)
		},
		notesLookup: func(ctx context.Context, tag string) (string, error) {
			return update.ReleaseNotes(ctx, nil, tag)
		},
		approvalLookup: func(ctx context.Context, tag string) (update.ReleaseApproval, error) {
			return update.CheckReleaseApproval(ctx, nil, tag, runtime.GOARCH)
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

func (r *releaseCheck) notes(c fiber.Ctx) error {
	status := r.snapshot()
	if status.Latest == "" {
		refreshed, err := r.refresh(c.Context(), false)
		if err != nil {
			return err
		}
		status = refreshed
	}
	if status.Latest == "" {
		return api.OK(c, releaseNotes{Version: "", NotesUnavailable: true})
	}

	notes := releaseNotes{Version: status.Latest, ReleaseURL: status.ReleaseURL}
	approvalCtx, cancelApproval := context.WithTimeout(c.Context(), 5*time.Second)
	approval, err := r.approvalLookup(approvalCtx, status.Latest)
	cancelApproval()
	if err == nil {
		notes.SHA256 = approval.SHA256
	}

	r.mu.Lock()
	cached := r.notesTag == status.Latest && r.notesBody != ""
	body := r.notesBody
	r.mu.Unlock()
	if cached {
		notes.Notes = body
		return api.OK(c, notes)
	}

	noteCtx, cancel := context.WithTimeout(context.WithoutCancel(c.Context()), 5*time.Second)
	defer cancel()
	fetched, err := r.notesLookup(noteCtx, status.Latest)
	if err != nil {
		notes.NotesUnavailable = true
		return api.OK(c, notes)
	}

	r.mu.Lock()
	r.notesTag = status.Latest
	r.notesBody = fetched
	r.mu.Unlock()
	notes.Notes = fetched
	return api.OK(c, notes)
}

func (r *releaseCheck) startUpdate(c fiber.Ctx) error {
	approval, err := api.Bind[update.ReleaseApproval](c)
	if err != nil {
		return err
	}
	if !update.IsStableRelease(approval.Version) {
		return api.FieldErr("version", "must be a stable release tag")
	}
	status := r.snapshot()
	if order, comparable := update.CompareStableReleases(status.Current, approval.Version); !comparable || order >= 0 {
		return api.Err(fiber.StatusUnprocessableEntity, "not_updatable", "no stable meow update is available")
	}
	res, err := callHelper(helperTimeout, helperErr, func(ctx context.Context) (rpc.SelfUpdateResult, error) {
		return r.h.SystemSelfUpdate(ctx, rpc.SelfUpdateArgs(approval))
	})
	if err != nil {
		return err
	}
	return c.Status(fiber.StatusAccepted).JSON(api.Envelope{
		Data: selfUpdateStart{
			ID:            res.ID,
			Unit:          res.Unit,
			FromVersion:   status.Current,
			TargetVersion: approval.Version,
		},
	})
}

func (r *releaseCheck) updateStatus(c fiber.Ctx) error {
	id := c.Params("id")
	if !rpc.ValidJobID(id) {
		return api.FieldErr("id", "must be a release attempt ID")
	}
	result, err := callHelper(toolHelperTimeout, selfUpdateStatusErr, func(ctx context.Context) (rpc.SelfUpdateStatus, error) {
		return r.h.SystemSelfUpdateStatus(ctx, rpc.SelfUpdateStatusArgs{ID: id})
	})
	if err != nil {
		return err
	}
	return api.OK(c, result)
}

func selfUpdateStatusErr(err error) error {
	var he *rpc.Error
	if errors.As(err, &he) && he.Code == rpc.CodeNotFound {
		return api.Err(fiber.StatusNotFound, "not_found", "release attempt not found")
	}
	return helperErr(err)
}
