package monitoring

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"meow/internal/core/secrets"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
	"meow/internal/panel/store"
)

type stubHelper struct{}

func (stubHelper) Call(context.Context, string, any, any) error { return nil }

type stubNotifier struct {
	mu     sync.Mutex
	events []Event
}

func (s *stubNotifier) Notify(_ context.Context, ev Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
	return true
}

func TestNotifyLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	sealer := &secrets.Sealer{Path: filepath.Join(dir, "backup.key")}
	ntf := NewNotifier(db, sealer, time.Now)

	sealed, err := sealer.Seal([]byte(`{"password":"legacy-smtp-pw"}`))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ntf.openSecrets(&Channel{secret: sealed})
	if err != nil || got.Password != "legacy-smtp-pw" {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestMonitorGlobalRateLimit(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	clock := time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	stub := &stubNotifier{}
	mon := NewMonitor(db, rpc.NewClientWithCaller(stubHelper{}), &state.Env{}, stub, func() time.Time { return clock })

	for i := 0; i < globalAlertLimit+5; i++ {
		mon.deliver(context.Background(), Event{Event: "opened", Key: "x", Status: "failing", Message: "m", TS: clock})
	}
	if n := len(stub.events); n != globalAlertLimit {
		t.Fatalf("sent %d", n)
	}
	clock = clock.Add(61 * time.Minute)
	if !mon.deliver(context.Background(), Event{Event: "opened", Key: "x", Message: "m", TS: clock}) {
		t.Fatal("window did not reset")
	}
}
