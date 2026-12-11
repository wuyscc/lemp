package hostlock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// Holder describes the process that holds a lock, as recorded in its holder
// record. Alive is false when that process no longer exists.
type Holder struct {
	PID   int       `json:"pid"`
	Op    string    `json:"op"`
	Since time.Time `json:"since"`
	Alive bool      `json:"-"`
}

type opKey struct{}

var processOp atomic.Value // string

// SetProcessOp sets the operation recorded for locks this process takes when
// the ctx names none. Callers pass a short command label, never the full argv.
func SetProcessOp(op string) { processOp.Store(op) }

// WithOp returns a ctx whose acquisitions record op as the holder operation.
func WithOp(ctx context.Context, op string) context.Context {
	return context.WithValue(ctx, opKey{}, op)
}

func opFor(ctx context.Context) string {
	if op, ok := ctx.Value(opKey{}).(string); ok && op != "" {
		return op
	}
	op, _ := processOp.Load().(string)
	return op
}

// recordHolder writes this process's holder record for a newly acquired lock.
// A plain lock keeps it in the lock file; a Dir lock in its HolderFile.
func recordHolder(f *os.File, s Spec, h Holder) error {
	body, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if s.Dir {
		if s.HolderFile == "" {
			return nil
		}
		return writeHolderFile(s.HolderFile, body)
	}
	if _, err := f.WriteAt(body, 0); err != nil {
		return err
	}
	return f.Truncate(int64(len(body)))
}

// writeHolderFile replaces path atomically, so a waiter never reads half a record.
func writeHolderFile(path string, body []byte) error {
	if err := ensurePrivateDir(filepath.Dir(path)); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(body)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// clearHolder removes the holder record before the lock is released.
func clearHolder(f *os.File, s Spec) {
	if s.Dir {
		if s.HolderFile != "" {
			_ = os.Remove(s.HolderFile)
		}
		return
	}
	_ = f.Truncate(0)
}

// readHolder returns the recorded holder of s, or nil when there is no
// readable record.
func readHolder(s Spec) *Holder {
	path := s.Path
	if s.Dir {
		if s.HolderFile == "" {
			return nil
		}
		path = s.HolderFile
	}
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var h Holder
	if json.Unmarshal(raw, &h) != nil || h.PID <= 0 {
		return nil
	}
	h.Alive = alive(h.PID)
	return &h
}

func alive(pid int) bool {
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}

// describe names the holder for an error message.
func (h *Holder) describe() string {
	if h == nil || !h.Alive {
		return "an unknown process"
	}
	running := time.Since(h.Since).Truncate(time.Second)
	if running < 0 {
		running = 0
	}
	if h.Op == "" {
		return fmt.Sprintf("pid %d (running %s)", h.PID, running)
	}
	return fmt.Sprintf("%q (pid %d, running %s)", h.Op, h.PID, running)
}

// WaitingMessage is the line a CLI prints from Options.OnWait while it waits
// for the lock labelled label, e.g. `Waiting for the nginx/PHP configuration,
// locked by "meow site add a.com" (pid 123)`.
func WaitingMessage(label string, h Holder) string {
	switch {
	case h.PID > 0 && h.Op != "":
		return fmt.Sprintf("Waiting for %s, locked by %q (pid %d)", label, h.Op, h.PID)
	case h.PID > 0:
		return fmt.Sprintf("Waiting for %s, locked by pid %d", label, h.PID)
	default:
		return fmt.Sprintf("Waiting for %s, locked by another process", label)
	}
}
