package server

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"meow/internal/core/buildinfo"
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
