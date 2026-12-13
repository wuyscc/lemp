package panelruntime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"meow/internal/core/hostdb"
	"meow/internal/core/sys"
)

func TestWaitReadyRequiresPanelHealthResponse(t *testing.T) {
	var checks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch checks.Add(1) {
		case 1:
			http.Error(w, "panel is starting", http.StatusServiceUnavailable)
		case 2:
			fmt.Fprint(w, "another process is listening")
		default:
			fmt.Fprint(w, `{"data":{"status":"ok"}}`)
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := waitReady(ctx, server.URL, nil); err != nil {
		t.Fatal(err)
	}
	if checks.Load() != 3 {
		t.Fatalf("startup succeeded before a valid health response, checks=%d", checks.Load())
	}
}

func TestWaitReadyReportsFailedStartup(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "panel startup failed", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := waitReady(ctx, server.URL, nil); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "panel did not become ready") {
		t.Fatalf("expected startup timeout with context, got %v", err)
	}
}

func TestWaitReadyReportsElapsedTime(t *testing.T) {
	old := readyReportEvery
	readyReportEvery = 300 * time.Millisecond
	defer func() { readyReportEvery = old }()
	start := time.Now()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if time.Since(start) < 700*time.Millisecond {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"data":{"status":"ok"}}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var lines []string
	progress := func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	if err := waitReady(ctx, server.URL, progress); err != nil {
		t.Fatal(err)
	}
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "Still waiting for the panel (") || !strings.HasPrefix(lines[len(lines)-1], "Panel ready after ") {
		t.Fatalf("progress lines: %q", lines)
	}
}

func TestRestartReportsSteps(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, hostdb.DatabaseService), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	runner := sys.NewFake()
	var lines []string
	s := Systemd{Root: sys.NewRoot(dir), Dir: dir, Runner: runner, Progress: func(format string, a ...any) {
		lines = append(lines, fmt.Sprintf(format, a...))
	}}
	if err := s.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []string{"Restarting the panel database (meow-db.service)", "Restarting meow-helper and meow-panel"}
	if !slices.Equal(lines, want) {
		t.Fatalf("progress lines: %q, want %q", lines, want)
	}
	// Without Progress the restart stays silent.
	s.Progress = nil
	if err := s.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
}
