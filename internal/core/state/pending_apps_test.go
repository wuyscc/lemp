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

// A record written before the WordPress and Laravel choices existed still loads.
func TestPendingAppsLoadsOldFormatRecord(t *testing.T) {
	s := newStore(t)
	lockedInstall(t, s)
	old := `[{"name":"wp","domain":"blog.example.com"},{"name":"laravel","domain":"app.example.com"},{"name":"composer"}]`
	if err := os.WriteFile(s.PendingAppsFile(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadPendingApps()
	want := []PendingApp{{Name: "wp", Domain: "blog.example.com"}, {Name: "laravel", Domain: "app.example.com"}, {Name: "composer"}}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("old record = %+v, %v; want %+v", got, err, want)
	}
}

func TestPendingAppsKeepWordPressAndLaravelChoices(t *testing.T) {
	s := newStore(t)
	ctx := lockedInstall(t, s)
	scheduler := true
	want := []PendingApp{
		{Name: "wp", Domain: "blog.example.com", WordPress: &PendingWordPress{Core: true, AdminUser: "editor", AdminEmail: "e@example.com", Title: "Blog"}},
		{Name: "laravel", Domain: "app.example.com", LaravelScheduler: &scheduler},
	}
	if err := s.WritePendingApps(ctx, want); err != nil {
		t.Fatal(err)
	}
	got, err := s.LoadPendingApps()
	if err != nil || len(got) != 2 || got[0].WordPress == nil || *got[0].WordPress != *want[0].WordPress ||
		got[1].LaravelScheduler == nil || !*got[1].LaravelScheduler {
		t.Fatalf("pending apps = %+v, %v", got, err)
	}
}
