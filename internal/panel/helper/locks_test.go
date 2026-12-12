package helper

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// TestLockDecisionForEveryAction makes each action's site lock an explicit
// decision: a declaration either takes the site lock in Handle or states the
// reason it does not.
func TestLockDecisionForEveryAction(t *testing.T) {
	s, _ := newTestServer(t)
	for action, d := range s.actions {
		if strings.TrimSpace(string(d.site)) == "" {
			t.Errorf("action %q has no site lock decision; declare takesSiteLock if it changes one site, else the reason it does not", action)
		}
	}
}

// TestActionPolicyFollowsADR0001 runs representative actions through Handle,
// with the deadline serveConn gives them, and checks the policy their
// declarations give them against the wait table in docs/adr/0001-locking.md:
// which locks they hold when their handler runs, their deadline, and how
// long they would wait for the site and config locks.
func TestActionPolicyFollowsADR0001(t *testing.T) {
	const domain = "a.com"
	for _, c := range []struct {
		action   string
		site     bool          // Handle holds the site lock, taken before s.mu
		mutex    bool          // the handler runs under s.mu
		deadline time.Duration // serveConn's timeout for it
		siteWait time.Duration // min(deadline, cfg.Timeout) - 5s
	}{
		// Long-running: no s.mu, the backup budget, but the site lock it takes
		// itself still waits within the default budget.
		{rpc.ActionBackupRestore, false, false, 2 * time.Hour, 55 * time.Second},
		// Network-only: no s.mu and the default budget.
		{rpc.ActionToolsStatus, false, false, time.Minute, 55 * time.Second},
		{rpc.ActionPackageCheck, false, false, 4 * time.Minute, 55 * time.Second},
		// Site-locked: the site lock, then s.mu. cert.issue's ACME deadline
		// does not stretch the site wait.
		{rpc.ActionCertIssue, true, true, 150*time.Second + time.Minute, 55 * time.Second},
		{rpc.ActionNginxWriteVhost, true, true, time.Minute, 55 * time.Second},
		// Default: s.mu only.
		{rpc.ActionFSList, false, true, time.Minute, 55 * time.Second},
	} {
		t.Run(c.action, func(t *testing.T) {
			s, _ := newTestServer(t) // Timeout 60s, ACMETimeout 150s, BackupTimeout 2h
			var (
				deadline           time.Duration
				siteWait, cfgWait  time.Duration
				holder             string
				mutexHeld, mutexOK bool
			)
			d := s.actions[c.action]
			d.run = func(ctx context.Context, _ json.RawMessage) (any, error) {
				dl, _ := ctx.Deadline()
				deadline = time.Until(dl)
				siteWait, cfgWait = s.lockWait(ctx, siteLock), s.lockWait(ctx, configLock)
				holder = siteHolder(t, s.cfg.Root, domain)
				if mutexOK = s.mu.TryLock(); mutexOK {
					s.mu.Unlock()
				}
				mutexHeld = !mutexOK
				return struct{}{}, nil
			}
			s.actions[c.action] = d

			wantCode(t, doFor(s, s.timeout(c.action), c.action, rpc.DomainArgs{Domain: domain}), "")
			if got := deadline.Round(time.Second); got != c.deadline {
				t.Errorf("deadline %v, want %v", got, c.deadline)
			}
			if mutexHeld != c.mutex {
				t.Errorf("handler ran under s.mu: %v, want %v", mutexHeld, c.mutex)
			}
			if want := "panel: " + c.action + " " + domain; (holder == want) != c.site || (!c.site && holder != "") {
				t.Errorf("site lock held by %q during the handler, want held: %v", holder, c.site)
			}
			if got := siteWait.Round(time.Second); got != c.siteWait {
				t.Errorf("site wait %v, want %v", got, c.siteWait)
			}
			if cfgWait != mutexLockWait {
				t.Errorf("config wait %v, want %v", cfgWait, mutexLockWait)
			}
		})
	}
}

func TestLockWaitFollowsTheWaitTable(t *testing.T) {
	s, _ := newTestServer(t) // default Timeout: 60s
	within := func(kind lockKind, d time.Duration) time.Duration {
		ctx, cancel := context.WithTimeout(context.Background(), d)
		defer cancel()
		return s.lockWait(ctx, kind)
	}

	// Site: min(deadline, cfg.Timeout) - 5s.
	if got := s.lockWait(context.Background(), siteLock); got != 55*time.Second {
		t.Fatalf("site, no deadline: %v, want 55s", got)
	}
	if got := within(siteLock, time.Minute); got <= 54*time.Second || got > 55*time.Second {
		t.Fatalf("site, 60s deadline: %v, want just under 55s", got)
	}
	if got := within(siteLock, 10*time.Second); got <= 4*time.Second || got > 5*time.Second {
		t.Fatalf("site, 10s deadline: %v, want just under 5s", got)
	}
	if got := within(siteLock, 2*time.Second); got != 0 {
		t.Fatalf("site, 2s deadline: %v, want 0", got)
	}

	// Config and site DB: min(20s, deadline - 5s).
	for _, kind := range []lockKind{configLock, siteDBLock} {
		if got := s.lockWait(context.Background(), kind); got != 20*time.Second {
			t.Fatalf("kind %d, no deadline: %v, want 20s", kind, got)
		}
		if got := within(kind, time.Minute); got != 20*time.Second {
			t.Fatalf("kind %d, 60s deadline: %v, want 20s", kind, got)
		}
		if got := within(kind, 10*time.Second); got <= 4*time.Second || got > 5*time.Second {
			t.Fatalf("kind %d, 10s deadline: %v, want just under 5s", kind, got)
		}
		if got := within(kind, 2*time.Second); got != 0 {
			t.Fatalf("kind %d, 2s deadline: %v, want 0", kind, got)
		}
	}
}

func TestLockAnswersBusyNamingTheHolder(t *testing.T) {
	s, _ := newTestServer(t)
	creds := filepath.Join(t.TempDir(), "creds")
	const holder = "meow site add a.com"
	holdSite(t, s.cfg.Root, "a.com", holder)
	holdConfig(t, s.cfg.Root, holder)
	if _, release, err := db.LockSiteCredentials(hostlock.WithOp(context.Background(), holder), creds); err != nil {
		t.Fatal(err)
	} else {
		t.Cleanup(release)
	}

	for _, c := range []struct {
		kind   lockKind
		target string
		prefix string
	}{
		{siteLock, "a.com", "site a.com is being changed by "},
		// The holder is this test process, so hostlock says "held by this process".
		{configLock, "", "the nginx/PHP configuration is "},
		{siteDBLock, creds, "site database provisioning is "},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second) // no time to wait
		_, _, he := s.lock(ctx, c.kind, c.target)
		cancel()
		if he == nil || he.Code != rpc.CodeBusy {
			t.Fatalf("kind %d: %v, want busy", c.kind, he)
		}
		if !strings.HasPrefix(he.Message, c.prefix) || !strings.Contains(he.Message, `"`+holder+`"`) {
			t.Fatalf("kind %d: busy message %q, want prefix %q naming %q", c.kind, he.Message, c.prefix, holder)
		}
	}
}

func TestLockAnswersTimeoutWhenTheRequestIsDone(t *testing.T) {
	s, _ := newTestServer(t)
	creds := filepath.Join(t.TempDir(), "creds")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		kind   lockKind
		target string
		prefix string
	}{
		{siteLock, "a.com", "site lock: "},
		{configLock, "", "configuration lock: "},
		{siteDBLock, creds, "site database lock: "},
	} {
		_, _, he := s.lock(ctx, c.kind, c.target)
		if he == nil || he.Code != rpc.CodeTimeout || !strings.HasPrefix(he.Message, c.prefix) {
			t.Fatalf("kind %d: %v, want timeout with prefix %q", c.kind, he, c.prefix)
		}
	}
}

func TestLockReturnsTheLockedCtxAndRelease(t *testing.T) {
	s, _ := newTestServer(t)
	ctx := hostlock.WithOp(context.Background(), "panel: test a.com")
	lockCtx, release, he := s.lock(ctx, siteLock, "a.com")
	if he != nil {
		t.Fatal(he)
	}
	if h := siteHolder(t, s.cfg.Root, "a.com"); h != "panel: test a.com" {
		t.Fatalf("site lock held by %q", h)
	}
	// The ctx carries the lock, so code below re-enters it.
	if _, again, he := s.lock(lockCtx, siteLock, "a.com"); he != nil {
		t.Fatalf("re-entry: %v", he)
	} else {
		again()
	}
	release()
	if h := siteHolder(t, s.cfg.Root, "a.com"); h != "" {
		t.Fatalf("site lock still held by %q after release", h)
	}
}
