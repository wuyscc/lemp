package state

import (
	"os"
	"slices"
	"testing"
)

func TestPendingAppsRoundTripAndClear(t *testing.T) {
	s := newStore(t)
	if apps, err := s.LoadPendingApps(); err != nil || apps != nil {
		t.Fatalf("missing record = %v, %v", apps, err)
	}
	want := []PendingApp{{Name: "pma", Domain: "db.example.com"}, {Name: "composer"}}
	if err := s.WritePendingApps(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadPendingApps()
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("pending apps = %v, %v", got, err)
	}
	if err := s.WritePendingApps(nil); err != nil {
		t.Fatal(err)
	}
	if exists(s.pendingAppsFile()) {
		t.Fatal("an empty list kept the record")
	}
	if err := s.WritePendingApps(nil); err != nil {
		t.Fatalf("clearing a missing record: %v", err)
	}
}

func TestPendingAppsRejectsWritableRecord(t *testing.T) {
	s := newStore(t)
	if err := s.WritePendingApps([]PendingApp{{Name: "composer"}}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.pendingAppsFile(), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadPendingApps(); err == nil {
		t.Fatal("a world-writable record was trusted")
	}
}
