package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/buildinfo"
	"meow/internal/core/update"
	"meow/internal/panel/api"
	"meow/internal/panel/helper/rpc"
)

func TestReleaseCheckScheduleAndFailure(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := newReleaseCheck()
	r.status.Current = "v0.9.0"
	r.now = func() time.Time { return now }
	calls := 0
	r.lookup = func(context.Context) (string, error) {
		calls++
		switch calls {
		case 1:
			return "v0.10.0", nil
		case 2:
			return "", errors.New("offline")
		default:
			return "v0.11.0", nil
		}
	}
	ctx := context.Background()
	first, err := r.refresh(ctx, false)
	if err != nil || first.Latest != "v0.10.0" || first.Status != "update_available" || !first.NextCheckAt.Equal(now.Add(12*time.Hour)) {
		t.Fatalf("first check: %+v, %v", first, err)
	}

	now = now.Add(time.Hour)
	cached, err := r.refresh(ctx, false)
	if err != nil || calls != 1 || cached != first {
		t.Fatalf("cached check: %+v, calls %d, %v", cached, calls, err)
	}
	failed, err := r.refresh(ctx, true)
	if err != nil || calls != 2 || !failed.CheckFailed || failed.Latest != first.Latest || !failed.CheckedAt.Equal(first.CheckedAt) {
		t.Fatalf("manual check failed: %+v, calls %d, %v", failed, calls, err)
	}

	now = now.Add(12 * time.Hour)
	recovered, err := r.refresh(ctx, false)
	if err != nil || calls != 3 || recovered.CheckFailed || recovered.Latest != "v0.11.0" || !recovered.CheckedAt.Equal(now) {
		t.Fatalf("due check recovered: %+v, calls %d, %v", recovered, calls, err)
	}
}

func TestReleaseCheckShared(t *testing.T) {
	r := newReleaseCheck()
	started := make(chan struct{})
	finish := make(chan struct{})
	var calls atomic.Int32
	r.lookup = func(ctx context.Context) (string, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-finish:
			return "v0.10.0", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	var wg sync.WaitGroup
	check := func() {
		defer wg.Done()
		got, err := r.refresh(context.Background(), false)
		if err != nil || got.Latest != "v0.10.0" {
			t.Errorf("shared check: %+v, %v", got, err)
		}
	}
	wg.Add(1)
	go check()
	<-started
	wg.Add(1)
	go check()
	close(finish)
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("lookup count = %d, want 1", got)
	}
}

func TestVersionRoutes(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/system/version", nil)
	data, _ := out["data"].(map[string]any)
	if code != 200 || data["current"] != buildinfo.Version || data["latest"] != nil || data["check_failed"] != false {
		t.Fatalf("local version: %d %v", code, out)
	}
	if code, _ := se.req(t, "POST", "/api/v1/system/version/check", map[string]string{"mode": "invalid"}); code != 422 {
		t.Fatalf("unsupported mode: %d", code)
	}
	if res, _ := do(t, se.app, "GET", "/api/v1/system/version", "", "", false); res.StatusCode != 401 {
		t.Fatalf("version without session: %d", res.StatusCode)
	}
	if res, _ := do(t, se.app, "POST", "/api/v1/system/version/check", `{"mode":"force"}`, se.tok, false); res.StatusCode != 403 {
		t.Fatalf("check without CSRF header: %d", res.StatusCode)
	}
}

func TestVersionNotesAndUpdateRoutes(t *testing.T) {
	checksum := strings.Repeat("a", 64)
	t.Run("notes caches per tag and falls back gracefully on error", func(t *testing.T) {
		var calls atomic.Int32
		r := newReleaseCheck()
		r.status = releaseStatus{
			Current:    "v0.15.1",
			Latest:     "v0.16.0",
			ReleaseURL: "https://github.com/wuyscc/lemp/releases/tag/v0.16.0",
			Status:     "update_available",
		}
		r.notesLookup = func(_ context.Context, tag string) (string, error) {
			if calls.Add(1) == 1 {
				return "## Features\n- Self-update from panel", nil
			}
			return "", errors.New("boom")
		}
		r.approvalLookup = func(_ context.Context, tag string) (update.ReleaseApproval, error) {
			return update.ReleaseApproval{Version: tag, SHA256: checksum}, nil
		}

		app := fiber.New(fiber.Config{ErrorHandler: api.ErrorHandler})
		app.Get("/notes", r.notes)

		for i := 0; i < 2; i++ {
			res, err := app.Test(httptest.NewRequest("GET", "/notes", nil))
			if err != nil || res.StatusCode != 200 {
				t.Fatalf("GET /notes (%d) = %v, err=%v", i, res, err)
			}
			var env struct {
				Data releaseNotes `json:"data"`
			}
			if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
				t.Fatal(err)
			}
			if env.Data.Version != "v0.16.0" || env.Data.SHA256 != checksum || env.Data.Notes != "## Features\n- Self-update from panel" || env.Data.NotesUnavailable {
				t.Fatalf("unexpected notes payload: %+v", env.Data)
			}
		}
		if calls.Load() != 1 {
			t.Fatalf("notesLookup calls = %d, want 1", calls.Load())
		}

		r.mu.Lock()
		r.status.Latest = "v0.17.0"
		r.mu.Unlock()
		res, err := app.Test(httptest.NewRequest("GET", "/notes", nil))
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("GET /notes fallback = %v, err=%v", res, err)
		}
		var env struct {
			Data releaseNotes `json:"data"`
		}
		if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		if !env.Data.NotesUnavailable || env.Data.Version != "v0.17.0" {
			t.Fatalf("expected NotesUnavailable, got %+v", env.Data)
		}
	})

	t.Run("startUpdate validates status, handles nil helper and calls SystemSelfUpdate", func(t *testing.T) {
		r := newReleaseCheck()
		r.status = releaseStatus{Current: "v0.15.1", Latest: "v0.15.1", Status: "up_to_date"}
		app := fiber.New(fiber.Config{ErrorHandler: api.ErrorHandler})
		app.Post("/update", r.startUpdate)
		app.Get("/update/:id", r.updateStatus)
		const id = "0123456789abcdef"
		post := func(version string) *http.Request {
			req := httptest.NewRequest("POST", "/update", strings.NewReader(`{"version":"`+version+`","sha256":"`+checksum+`"}`))
			req.Header.Set("Content-Type", "application/json")
			return req
		}

		res, _ := app.Test(post("v0.15.1"))
		if res.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("up_to_date status = %d, want 422", res.StatusCode)
		}

		r.mu.Lock()
		r.status = releaseStatus{Current: "v0.15.1", Latest: "v0.17.0", Status: "update_available"}
		r.mu.Unlock()

		res, _ = app.Test(post("v0.16.0"))
		if res.StatusCode != http.StatusBadGateway {
			t.Fatalf("nil helper status = %d, want 502", res.StatusCode)
		}

		r.h = rpc.NewClientWithCaller(&fakeHelper{
			on: func(action string, args any) (any, bool) {
				switch action {
				case rpc.ActionSystemSelfUpdate:
					if args != (rpc.SelfUpdateArgs{Version: "v0.16.0", SHA256: checksum}) {
						t.Errorf("unexpected approval forwarded: %+v", args)
					}
					return rpc.SelfUpdateResult{ID: id, Unit: "meow-self-update-" + id + ".service"}, true
				case rpc.ActionSystemSelfUpdateStatus:
					if args != (rpc.SelfUpdateStatusArgs{ID: id}) {
						t.Errorf("unexpected attempt status requested: %+v", args)
					}
					return rpc.SelfUpdateStatus{Version: "v0.16.0", State: "completed"}, true
				}
				return nil, false
			},
		})
		res, err := app.Test(post("v0.16.0"))
		if err != nil || res.StatusCode != http.StatusAccepted {
			t.Fatalf("update status = %v, err=%v, want 202", res, err)
		}
		var env struct {
			Data selfUpdateStart `json:"data"`
		}
		if err := json.NewDecoder(res.Body).Decode(&env); err != nil {
			t.Fatal(err)
		}
		if env.Data.ID != id || env.Data.Unit != "meow-self-update-"+id+".service" || env.Data.FromVersion != "v0.15.1" || env.Data.TargetVersion != "v0.16.0" {
			t.Fatalf("unexpected startUpdate payload: %+v", env.Data)
		}
		res, err = app.Test(httptest.NewRequest("GET", "/update/"+id, nil))
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("update attempt status = %v, err=%v, want 200", res, err)
		}
		r.h = rpc.NewClientWithCaller(&fakeHelper{
			fail: map[string]error{rpc.ActionSystemSelfUpdateStatus: &rpc.Error{Code: rpc.CodeNotFound}},
		})
		res, err = app.Test(httptest.NewRequest("GET", "/update/"+id, nil))
		if err != nil || res.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown attempt status = %v, err=%v, want 404", res, err)
		}
	})

	t.Run("admin role required on notes and update routes", func(t *testing.T) {
		app := roleApp(t)
		opTok := roleLogin(t, app, "operator")
		if res, _ := do(t, app, "GET", "/api/v1/system/version/notes", "", opTok, false); res.StatusCode != 403 {
			t.Fatalf("operator notes status = %d, want 403", res.StatusCode)
		}
		if res, _ := do(t, app, "POST", "/api/v1/system/version/update", "", opTok, true); res.StatusCode != 403 {
			t.Fatalf("operator update status = %d, want 403", res.StatusCode)
		}
		if res, _ := do(t, app, "GET", "/api/v1/system/version/update/0123456789abcdef", "", opTok, false); res.StatusCode != 403 {
			t.Fatalf("operator update status lookup = %d, want 403", res.StatusCode)
		}
	})
}
