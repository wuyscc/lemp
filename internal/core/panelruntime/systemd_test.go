package panelruntime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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
	if err := waitReady(ctx, server.URL); err != nil {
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
	if err := waitReady(ctx, server.URL); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "panel did not become ready") {
		t.Fatalf("expected startup timeout with context, got %v", err)
	}
}
