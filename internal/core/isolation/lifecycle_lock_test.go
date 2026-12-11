package isolation

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
)

func TestLockLifecycleTimeoutNamesTheHolder(t *testing.T) {
	root := t.TempDir()
	defer func(w time.Duration) { lifecycleWait = w }(lifecycleWait)
	lifecycleWait = 100 * time.Millisecond

	ctx, release, err := LockLifecycle(hostlock.WithOp(context.Background(), "meow site add a.com"), root, "a.com")
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	_, _, err = LockLifecycle(context.Background(), root, "a.com")
	if !errors.Is(err, hostlock.ErrBusy) || !strings.Contains(err.Error(), `"meow site add a.com"`) ||
		!strings.Contains(err.Error(), "a.com") || !strings.Contains(err.Error(), "gave up after") {
		t.Fatalf("LockLifecycle while held = %v", err)
	}

	// Another domain is independent; the holder's own ctx re-enters.
	if _, r, err := LockLifecycle(context.Background(), root, "b.com"); err != nil {
		t.Fatalf("other domain = %v", err)
	} else {
		r()
	}
	if _, r, err := LockLifecycle(ctx, root, "a.com"); err != nil {
		t.Fatalf("re-entry = %v", err)
	} else {
		r()
	}
}

func TestLockLifecycleRejectsAnInvalidDomain(t *testing.T) {
	if _, _, err := LockLifecycle(context.Background(), t.TempDir(), "../x"); err == nil {
		t.Fatal("LockLifecycle accepted an invalid domain")
	}
}
