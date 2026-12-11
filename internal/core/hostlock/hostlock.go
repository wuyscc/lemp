// Package hostlock provides named flock-based locks shared by meow's
// processes: the root CLI, the panel helper and meow update. Each lock records
// its holder so a busy error can name the process and operation that holds it.
//
// Re-entry is tracked through the ctx returned by Acquire, never per process:
// two goroutines with sibling ctxs exclude each other like two processes. See
// docs/adr/0001-locking.md for the lock order and wait times.
package hostlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"meow/internal/core/sys"
)

// Spec names a lock. Path is the lock file, or the directory itself when Dir
// is set; a Dir lock keeps its holder record in HolderFile. Label names the
// guarded resource in errors, e.g. "the nginx/PHP configuration".
type Spec struct {
	Path       string
	Dir        bool
	HolderFile string
	Label      string
	Rank       Rank
}

// Options control how long Acquire waits. A zero Wait fails fast. OnWait is
// called once when the wait passes one second. Poll is the first retry
// interval; it backs off from there.
type Options struct {
	Wait   time.Duration
	OnWait func(Holder, time.Duration)
	Poll   time.Duration
}

const (
	defaultPoll  = 25 * time.Millisecond
	maxPoll      = 500 * time.Millisecond
	onWaitAfter  = time.Second
	locksRelPath = "var/lib/lemp/locks/"
)

// ErrBusy matches every BusyError.
var ErrBusy = errors.New("lock is busy")

// BusyError reports a lock that another holder kept past the wait. Holder is
// nil when the holder record is missing or unreadable. Self is set when the
// holder is this process, through a ctx that does not carry the lock.
type BusyError struct {
	Label  string
	Holder *Holder
	Waited time.Duration
	Self   bool
}

// HeldBy names the holder, e.g. `"meow site add example.com" (pid 123,
// running 40s)`, for callers that keep their own message prefix.
func (e *BusyError) HeldBy() string {
	if e.Self {
		return "this process as " + e.Holder.describe()
	}
	return e.Holder.describe()
}

func (e *BusyError) Error() string {
	var msg string
	if e.Self {
		msg = fmt.Sprintf("%s is held by %s", e.Label, e.HeldBy())
	} else {
		msg = fmt.Sprintf("%s is locked by %s", e.Label, e.HeldBy())
	}
	if e.Waited > 0 {
		msg += fmt.Sprintf("; gave up after %s", e.Waited)
	}
	return msg
}

func (e *BusyError) Is(target error) bool { return target == ErrBusy }

// Path returns the lock file for name under root's lock directory.
func Path(root, name string) string {
	return sys.NewRoot(root).Path(locksRelPath + name + ".lock")
}

// Config is the lock for nginx and PHP configuration transactions.
func Config(root string) Spec {
	return Spec{Path: Path(root, "config"), Label: "the nginx/PHP configuration", Rank: RankConfig}
}

// State is the lock for read-modify-write of the stack state.
func State(root string) Spec {
	return Spec{Path: Path(root, "state"), Label: "the stack state", Rank: RankState}
}

// Acquire takes the lock s and returns a ctx that carries it, with a release
// func. When ctx already carries s, Acquire is a no-op. Taking a lock ranked
// at or below one ctx holds returns ErrLockOrder. A lock still busy after
// o.Wait returns a *BusyError; a cancelled ctx stops the wait and returns an
// error matching both ctx.Err() and ErrBusy.
func Acquire(ctx context.Context, s Spec, o Options) (context.Context, func(), error) {
	if s.Path == "" {
		return nil, nil, errors.New("hostlock: empty lock path")
	}
	s.Path = filepath.Clean(s.Path)
	if Held(ctx, s.Path) {
		return ctx, func() {}, nil
	}
	if err := checkOrder(ctx, s); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	f, err := open(s)
	if err != nil {
		return nil, nil, err
	}
	if err := wait(ctx, f, s, o); err != nil {
		f.Close()
		return nil, nil, err
	}
	h := Holder{PID: os.Getpid(), Op: opFor(ctx), Since: time.Now().UTC()}
	if err := recordHolder(f, s, h); err != nil {
		f.Close()
		return nil, nil, fmt.Errorf("recording the holder of %s: %w", s.Label, err)
	}
	tok := &token{path: s.Path, label: s.Label, rank: s.Rank}
	var once sync.Once
	release := func() {
		once.Do(func() {
			tok.released.Store(true)
			clearHolder(f, s)
			_ = f.Close()
		})
	}
	return withToken(ctx, tok), release, nil
}

// open opens the lock without following a symlink at its final component,
// since root later writes and truncates it.
func open(s Spec) (*os.File, error) {
	var (
		f   *os.File
		err error
	)
	if s.Dir {
		f, err = os.OpenFile(s.Path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	} else {
		if err := ensurePrivateDir(filepath.Dir(s.Path)); err != nil {
			return nil, err
		}
		f, err = os.OpenFile(s.Path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	}
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if s.Dir && !st.IsDir() {
		f.Close()
		return nil, fmt.Errorf("lock path %s is not a directory", s.Path)
	}
	if !s.Dir && !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("lock file %s is not a regular file", s.Path)
	}
	return f, nil
}

// ensurePrivateDir makes dir a real 0700 directory. Missing ancestors are
// created 0755 so non-root services can still traverse paths like
// /var/lib/lemp. A symlink or non-directory at dir is refused.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0755); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	d, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return fmt.Errorf("lock directory %s is not a real directory: %w", dir, err)
	}
	defer d.Close()
	st, err := d.Stat()
	if err != nil {
		return err
	}
	if st.Mode().Perm() != 0700 {
		return d.Chmod(0700)
	}
	return nil
}

func tryLock(f *os.File) error {
	for {
		err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// wait retries the flock until it succeeds, o.Wait runs out or ctx is done.
func wait(ctx context.Context, f *os.File, s Spec, o Options) error {
	start := time.Now()
	poll := o.Poll
	if poll <= 0 {
		poll = defaultPoll
	}
	ceiling := max(poll, maxPoll)
	notified := false
	for {
		err := tryLock(f)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return err
		}
		waited := time.Since(start)
		if waited >= o.Wait {
			return busy(s, o.Wait)
		}
		if !notified && o.OnWait != nil && waited >= onWaitAfter {
			notified = true
			var h Holder
			if p := readHolder(s); p != nil {
				h = *p
			}
			o.OnWait(h, waited)
		}
		sleep := min(poll, o.Wait-waited)
		if !notified && o.OnWait != nil && waited < onWaitAfter {
			sleep = min(sleep, onWaitAfter-waited)
		}
		timer := time.NewTimer(sleep)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w: %w", busy(s, time.Since(start).Round(time.Millisecond)), ctx.Err())
		case <-timer.C:
		}
		poll = min(poll*2, ceiling)
	}
}

func busy(s Spec, waited time.Duration) *BusyError {
	h := readHolder(s)
	return &BusyError{
		Label:  s.Label,
		Holder: h,
		Waited: waited,
		Self:   h != nil && h.Alive && h.PID == os.Getpid(),
	}
}
