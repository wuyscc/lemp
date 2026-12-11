package state

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"meow/internal/core/hostlock"
)

// A second install fails fast with the existing prefix and names the holder.
func TestLockInstallFailsFastAndNamesTheHolder(t *testing.T) {
	st := Store{Root: t.TempDir()}
	ctx, release, err := st.LockInstall(hostlock.WithOp(context.Background(), "meow install"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, _, err = st.LockInstall(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "another stack installation is in progress (") ||
		!strings.Contains(err.Error(), `"meow install"`) || !errors.Is(err, hostlock.ErrBusy) {
		t.Fatalf("LockInstall while held = %v", err)
	}
	if _, _, err := st.LockInstallResume(context.Background()); err == nil ||
		!strings.HasPrefix(err.Error(), "another stack installation is in progress (") {
		t.Fatalf("LockInstallResume while held = %v", err)
	}

	// The holder's ctx re-enters.
	inner, innerRelease, err := st.LockInstallResume(ctx)
	if err != nil {
		t.Fatalf("re-entry = %v", err)
	}
	innerRelease()
	if !hostlock.Held(inner, st.installDir()) {
		t.Fatal("the re-entered ctx does not carry the install lock")
	}
}

func TestLockInstallResumeWithoutAStateDir(t *testing.T) {
	st := Store{Root: t.TempDir()}
	if _, _, err := st.LockInstallResume(context.Background()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("LockInstallResume = %v, want ErrNotExist", err)
	}
}

func TestLockInstallReleaseFreesTheLock(t *testing.T) {
	st := Store{Root: t.TempDir()}
	_, release, err := st.LockInstall(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release()
	_, release, err = st.LockInstall(context.Background())
	if err != nil {
		t.Fatalf("LockInstall after release = %v", err)
	}
	release()
}
