package db

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
)

// Provision waits for a site credentials lock held elsewhere, then runs.
func TestProvisionBlocksWhileTheSiteCredentialsLockIsHeld(t *testing.T) {
	x := newFix(t, false)
	_, release, err := LockSiteCredentials(context.Background(), x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := x.server("mariadb").Provision(context.Background(), "a.com")
		done <- err
	}()
	select {
	case err := <-done:
		release()
		t.Fatalf("Provision ran while the lock was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Provision after release = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Provision did not run after the lock was released")
	}
}

// A ctx that already holds the lock re-enters it.
func TestProvisionReentersAHeldSiteCredentialsLock(t *testing.T) {
	x := newFix(t, false)
	ctx, release, err := LockSiteCredentials(context.Background(), x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := x.server("mariadb").Provision(ctx, "a.com"); err != nil {
		t.Fatalf("Provision with the lock in ctx = %v", err)
	}
}

// RotatePassword gives up on a held site credentials lock, names the holder
// and never changes the password.
func TestRotatePasswordTimesOutWhileTheSiteCredentialsLockIsHeld(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	held := hostlock.WithOp(context.Background(), "meow site add a.com")
	_, release, err := LockSiteCredentials(held, x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	old := siteCredentialsWait
	siteCredentialsWait = 200 * time.Millisecond
	t.Cleanup(func() { siteCredentialsWait = old })

	_, err = s.RotatePassword(context.Background(), "app", "localhost", x.creds)
	var busy *hostlock.BusyError
	if !errors.As(err, &busy) {
		t.Fatalf("RotatePassword with the lock held = %v, want a BusyError", err)
	}
	if !strings.Contains(busy.HeldBy(), "meow site add a.com") {
		t.Errorf("holder = %q, want it to name the holding operation", busy.HeldBy())
	}
	for _, in := range x.f.Stdins() {
		if strings.Contains(string(in), "ALTER USER") {
			t.Fatalf("ALTER USER ran while the lock was held: %q", in)
		}
	}
	if _, ok, _ := x.creds.Get("app_db_password"); ok {
		t.Error("the store was updated while the lock was held")
	}
}

// RotatePassword changes the account password and stores the same value.
func TestRotatePasswordChangesAndStoresThePassword(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	pw, err := s.RotatePassword(context.Background(), "app", "localhost", x.creds)
	if err != nil {
		t.Fatal(err)
	}
	stdins := x.f.Stdins()
	if len(stdins) != 1 || string(stdins[0]) != "ALTER USER 'app'@'localhost' IDENTIFIED BY '"+pw+"';\n" {
		t.Fatalf("stdin = %q", stdins)
	}
	if got, ok, err := x.creds.Get("app_db_password"); err != nil || !ok || got != pw {
		t.Fatalf("stored = %q %v %v, want the new password", got, ok, err)
	}
}

// In dry-run RotatePassword runs no ALTER USER and leaves the store as it was.
func TestRotatePasswordInDryRunChangesNothing(t *testing.T) {
	x := newFix(t, true)
	if err := x.creds.Set("app_db_password", "old"); err != nil {
		t.Fatal(err)
	}
	s, _ := mgmt(t, x, "mariadb")
	pw, err := s.RotatePassword(context.Background(), "app", "localhost", x.creds)
	if err != nil || pw != "" {
		t.Fatalf("dry-run RotatePassword = %q, %v; want \"\", nil", pw, err)
	}
	for _, in := range x.f.Stdins() {
		if strings.Contains(string(in), "ALTER USER") {
			t.Fatalf("ALTER USER ran in dry-run: %q", in)
		}
	}
	if got, ok, err := x.creds.Get("app_db_password"); err != nil || !ok || got != "old" {
		t.Fatalf("stored = %q %v %v, want the old password", got, ok, err)
	}
}

// LockSiteCredentialsWithin gives up after its own wait and names the holder.
func TestLockSiteCredentialsWithinHonoursItsWait(t *testing.T) {
	x := newFix(t, false)
	held := hostlock.WithOp(context.Background(), "meow site add a.com")
	_, release, err := LockSiteCredentials(held, x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	start := time.Now()
	ctx, rel, err := LockSiteCredentialsWithin(context.Background(), x.creds.Path, 100*time.Millisecond)
	var busy *hostlock.BusyError
	if !errors.As(err, &busy) || ctx != nil || rel != nil {
		t.Fatalf("LockSiteCredentialsWithin = %v, %v; want a BusyError", ctx, err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("waited %v, want about 100ms", time.Since(start))
	}
	if !strings.Contains(busy.HeldBy(), "meow site add a.com") {
		t.Errorf("holder = %q", busy.HeldBy())
	}
}

func ranAlterUser(x fix) bool {
	for _, in := range x.f.Stdins() {
		if strings.Contains(string(in), "ALTER USER") {
			return true
		}
	}
	return false
}

// SetPassword takes the site credentials lock itself: it gives up on a held
// lock, names the holder and never runs ALTER USER.
func TestSetPasswordTimesOutWhileTheSiteCredentialsLockIsHeld(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	s.CredsWait = 200 * time.Millisecond
	held := hostlock.WithOp(context.Background(), "meow site add a.com")
	_, release, err := LockSiteCredentials(held, x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	err = s.SetPassword(context.Background(), "app", "localhost", testPass)
	var busy *hostlock.BusyError
	if !errors.As(err, &busy) {
		t.Fatalf("SetPassword with the lock held = %v, want a BusyError", err)
	}
	if !strings.Contains(busy.HeldBy(), "meow site add a.com") {
		t.Errorf("holder = %q, want it to name the holding operation", busy.HeldBy())
	}
	if ranAlterUser(x) {
		t.Fatal("ALTER USER ran while the lock was held")
	}
}

// A ctx that already holds the lock re-enters it.
func TestSetPasswordReentersAHeldSiteCredentialsLock(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	ctx, release, err := LockSiteCredentials(context.Background(), x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := s.SetPassword(ctx, "app", "localhost", testPass); err != nil {
		t.Fatalf("SetPassword with the lock in ctx = %v", err)
	}
	if !ranAlterUser(x) {
		t.Fatal("ALTER USER did not run")
	}
}

// A dry run takes no lock and changes nothing.
func TestSetPasswordDryRunTakesNoLock(t *testing.T) {
	x := newFix(t, true)
	s, _ := mgmt(t, x, "mariadb")
	s.CredsWait = 100 * time.Millisecond
	_, release, err := LockSiteCredentials(context.Background(), x.creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := s.SetPassword(context.Background(), "app", "localhost", testPass); err != nil {
		t.Fatalf("dry-run SetPassword with the lock held = %v", err)
	}
	if ranAlterUser(x) {
		t.Fatal("dry run executed ALTER USER")
	}
}
