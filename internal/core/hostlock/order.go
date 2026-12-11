package hostlock

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
)

// Rank is a lock's place in the lock order of ADR 0001. A ctx may take a lock
// only when its rank is higher than every lock the ctx already holds.
type Rank int

// The lock order, lowest first. The gaps leave room for new locks.
const (
	RankInstall     Rank = 10  // flock on the install state dir, fail fast
	RankRelease     Rank = 20  // flock on the bin dir during a release install, fail fast
	RankSite        Rank = 30  // site lifecycle lock; at most one per ctx
	RankHelperMutex Rank = 40  // the helper's in-process Server.mu, a marker only
	RankAccount     Rank = 50  // site account lock, taken by a subprocess
	RankCronDir     Rank = 60  // /etc/cron.d
	RankConfig      Rank = 70  // nginx/PHP configuration transactions
	RankSiteDB      Rank = 80  // a site's database journal
	RankState       Rank = 90  // env.json and the state store
	RankLeaf        Rank = 100 // secrets, package cache, hostdb backups, statecutover, dpkg
)

// ErrLockOrder reports an acquisition that would break the lock order.
var ErrLockOrder = errors.New("lock order violation")

type tokenKey struct{}

// token is one lock held through a ctx. Tokens form a chain from the newest
// acquisition back to the first.
type token struct {
	path     string // "" for a marker such as the helper mutex
	label    string
	rank     Rank
	parent   *token
	released atomic.Bool
}

func tokens(ctx context.Context) *token {
	t, _ := ctx.Value(tokenKey{}).(*token)
	return t
}

func withToken(ctx context.Context, t *token) context.Context {
	t.parent = tokens(ctx)
	return context.WithValue(ctx, tokenKey{}, t)
}

// Held reports whether ctx carries a live acquisition of the lock at path.
func Held(ctx context.Context, path string) bool {
	if path == "" {
		return false
	}
	path = filepath.Clean(path)
	for t := tokens(ctx); t != nil; t = t.parent {
		if t.path == path && !t.released.Load() {
			return true
		}
	}
	return false
}

// MarkHelperMutex records in ctx that the helper's Server.mu is held, so that
// locks ranked below it can no longer be taken.
func MarkHelperMutex(ctx context.Context) context.Context {
	return withToken(ctx, &token{label: "the helper mutex", rank: RankHelperMutex})
}

// checkOrder returns ErrLockOrder when ctx holds a lock ranked at or above s.
func checkOrder(ctx context.Context, s Spec) error {
	for t := tokens(ctx); t != nil; t = t.parent {
		if t.released.Load() || t.rank < s.Rank {
			continue
		}
		return fmt.Errorf("%w: cannot lock %s (rank %d) while holding %s (rank %d)",
			ErrLockOrder, s.Label, s.Rank, t.label, t.rank)
	}
	return nil
}
