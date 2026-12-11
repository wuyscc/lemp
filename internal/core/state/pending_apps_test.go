package state

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
)

// lockedInstall holds the install lock for the test and returns its ctx.
func lockedInstall(t *testing.T, s Store) context.Context {
	t.Helper()
	ctx, release, err := s.LockInstall(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return ctx
}

func TestPendingAppsRoundTripAndClear(t *testing.T) {
	s := newStore(t)
	ctx := lockedInstall(t, s)
	if apps, err := s.LoadPendingApps(); err != nil || apps != nil {
		t.Fatalf("missing record = %v, %v", apps, err)
	}
	want := []PendingApp{{Name: "pma", Domain: "db.example.com"}, {Name: "composer"}}
	if err := s.WritePendingApps(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadPendingApps()
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("pending apps = %v, %v", got, err)
	}
	if err := s.WritePendingApps(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if exists(s.PendingAppsFile()) {
		t.Fatal("an empty list kept the record")
	}
	if err := s.WritePendingApps(ctx, nil); err != nil {
		t.Fatalf("clearing a missing record: %v", err)
	}
}

// Only the install that holds the lock may change the record.
func TestPendingAppsWriteRequiresTheInstallLock(t *testing.T) {
	s := newStore(t)
	ctx := lockedInstall(t, s)
	if err := s.WritePendingApps(ctx, []PendingApp{{Name: "composer"}}); err != nil {
		t.Fatal(err)
	}
	for _, apps := range [][]PendingApp{{{Name: "certbot"}}, nil} {
		err := s.WritePendingApps(context.Background(), apps)
		if err == nil || !strings.Contains(err.Error(), "install lock") {
			t.Fatalf("WritePendingApps(%v) without the lock = %v", apps, err)
		}
	}
	if got, err := s.LoadPendingApps(); err != nil || !slices.Equal(got, []PendingApp{{Name: "composer"}}) {
		t.Fatalf("an unlocked write changed the record: %v, %v", got, err)
	}
}

func TestPendingAppsRejectsWritableRecord(t *testing.T) {
	s := newStore(t)
	if err := s.WritePendingApps(lockedInstall(t, s), []PendingApp{{Name: "composer"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.PendingAppsFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := s.LoadPendingApps()
	if err == nil {
		t.Fatal("a world-writable record was trusted")
	}
	if !strings.Contains(err.Error(), s.PendingAppsFile()) || !strings.Contains(err.Error(), "remove it to start fresh") {
		t.Fatalf("error gives no recovery path: %v", err)
	}
}
