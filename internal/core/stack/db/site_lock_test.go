package db

import (
	"context"
	"testing"
	"time"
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
