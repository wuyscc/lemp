package helper

import (
	"context"
	"errors"
	"fmt"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/panel/helper/rpc"
)

// This file is the helper's lock policy (docs/adr/0001-locking.md): which
// requests take a site lock, how long a panel request waits for each lock,
// and how a lock that stays busy is answered.

// lockKind names a lock a panel request takes.
type lockKind int

const (
	// siteLock is a site's lifecycle lock; the target is the domain.
	siteLock lockKind = iota + 1
	// configLock is the nginx/PHP configuration lock; it has no target.
	configLock
	// siteDBLock is the site database lock; the target is the credentials
	// store path.
	siteDBLock
)

const (
	// lockWaitMargin is left before a request's deadline so the busy error
	// still reaches the panel.
	lockWaitMargin = 5 * time.Second
	// mutexLockWait caps the wait for a lock taken under s.mu.
	mutexLockWait = 20 * time.Second
)

// domainLocked actions change one site's serving or account state. Handle
// takes that site's lifecycle lock for them before s.mu, and the code they
// reach re-enters it through the ctx. TestLockDecisionForEveryAction lists
// every other action with the reason it takes no site lock here.
var domainLocked = map[string]bool{
	rpc.ActionNginxWriteVhost:    true,
	rpc.ActionNginxDeleteVhost:   true,
	rpc.ActionNginxSnippetApply:  true,
	rpc.ActionNginxSnippetRemove: true,
	rpc.ActionSiteServing:        true,
	rpc.ActionPHPWritePool:       true,
	rpc.ActionPHPDeletePool:      true,
	rpc.ActionCertIssue:          true,
	rpc.ActionCertRenew:          true,
	rpc.ActionCertUpload:         true,
	rpc.ActionCertRemove:         true,
	rpc.ActionCronWrite:          true,
	rpc.ActionSiteCreate:         true,
	rpc.ActionSiteRemove:         true,
	rpc.ActionSiteDatabase:       true,
}

// lockWait is how long a panel request waits for a lock of kind.
//
// A site lock is taken before s.mu, so a long wait stalls no other site: it
// waits until 5s before the deadline, but never past the default request
// budget (cfg.Timeout) less 5s. cert.issue and backup.restore get longer
// deadlines for their work, not for the wait; the panel calls them with a
// shorter timeout and must still get the busy error naming the holder.
//
// The config and site DB locks are taken under s.mu, so they wait at most
// 20s, and never into the last 5s before the deadline.
func (s *Server) lockWait(ctx context.Context, kind lockKind) time.Duration {
	deadline, hasDeadline := ctx.Deadline()
	if kind == siteLock {
		budget := s.cfg.Timeout
		if hasDeadline {
			budget = min(budget, time.Until(deadline))
		}
		return max(budget-lockWaitMargin, 0)
	}
	wait := mutexLockWait
	if hasDeadline {
		wait = min(wait, time.Until(deadline)-lockWaitMargin)
	}
	return max(wait, 0)
}

// lock takes the lock of kind on target for a panel request, waiting for
// lockWait. It returns the ctx that carries the lock and its release, or one
// error: rpc.CodeBusy naming the holder, rpc.CodeTimeout when the request's
// own deadline ran out, rpc.CodeInternal otherwise.
func (s *Server) lock(ctx context.Context, kind lockKind, target string) (context.Context, func(), *rpc.Error) {
	wait := s.lockWait(ctx, kind)
	var (
		lockCtx context.Context
		release func()
		err     error
		name    string
	)
	switch kind {
	case siteLock:
		name = "site lock"
		lockCtx, release, err = isolation.LockLifecycleWithin(ctx, s.cfg.Root, target, wait)
	case configLock:
		name = "configuration lock"
		lockCtx, release, err = hostlock.Acquire(ctx, hostlock.Config(s.cfg.Root), hostlock.Options{Wait: wait})
	case siteDBLock:
		name = "site database lock"
		lockCtx, release, err = db.LockSiteCredentialsWithin(ctx, target, wait)
	default:
		return nil, nil, errf(rpc.CodeInternal, fmt.Sprintf("unknown lock kind %d", kind))
	}
	if err == nil {
		return lockCtx, release, nil
	}
	if busy, ok := errors.AsType[*hostlock.BusyError](err); ok && kind == siteLock {
		return nil, nil, errf(rpc.CodeBusy, fmt.Sprintf("site %s is being changed by %s", target, busy.HeldBy()))
	}
	if he, ok := busyError(err); ok {
		return nil, nil, he
	}
	if ctx.Err() != nil {
		return nil, nil, errf(rpc.CodeTimeout, name+": "+ctx.Err().Error())
	}
	return nil, nil, errf(rpc.CodeInternal, err.Error())
}

// busyError maps a lock that code below the helper took and found busy (a
// transaction's config lock, the db module's site DB lock) to rpc.CodeBusy,
// naming the holder.
func busyError(err error) (*rpc.Error, bool) {
	busy, ok := errors.AsType[*hostlock.BusyError](err)
	if !ok {
		return nil, false
	}
	return errf(rpc.CodeBusy, busy.Error()), true
}
