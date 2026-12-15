package server

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
)

// undoTimeout bounds the whole rollback. The inverses run on their own
// context, so a forward call that timed out does not fail every inverse.
const undoTimeout = 15 * time.Second

// step is one forward action with an optional inverse. The caller holds
// whatever lock serialises the sequence; runSteps does no locking.
type step struct {
	name string       // for the log line and the error note when the inverse fails
	do   func() error // forward action; return the error the caller should see
	// undo is the inverse, nil when the step needs none. It gets the
	// rollback's own context, not the forward one.
	undo func(ctx context.Context) error
	// undoFailed also runs the inverse when do itself fails, for a forward
	// call that can stop part-way (a grant change, say).
	undoFailed bool
}

// runSteps runs the steps in order. On the first failure it runs the
// inverses of the completed steps (and of the failed one when it declares
// undoFailed) in reverse, best effort, on a fresh context bounded by
// undoTimeout: an inverse that fails is logged and the remaining inverses
// still run. The result is the failing step's own error; when an inverse
// failed it is that error with a note naming what was not undone (see
// unfinished), so the status and code the handlers map are unchanged.
func runSteps(ctx context.Context, steps []step) error {
	var done []step
	for _, s := range steps {
		e := s.do()
		if e == nil {
			done = append(done, s)
			continue
		}
		if s.undoFailed {
			done = append(done, s)
		}
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoTimeout)
		defer cancel()
		var undone []string
		for _, d := range slices.Backward(done) {
			if d.undo == nil {
				continue
			}
			if ue := d.undo(uctx); ue != nil {
				log.Printf("undoing %s failed: %v", d.name, ue)
				undone = append(undone, d.name)
			}
		}
		return unfinished(e, undone)
	}
	return nil
}

// unfinished is err, told that the rollback did not finish when an inverse
// failed (runSteps logged each one). An error that takes the note itself
// (a database registry error, which its HTTP adapter later maps) gets it
// as is; otherwise see unfinishedNote.
func unfinished(err error, undone []string) error {
	if len(undone) == 0 {
		return err
	}
	note := " The rollback did not finish; not undone: " + strings.Join(undone, ", ") + ". The panel's record and the server may disagree."
	var noted interface{ withRollbackNote(string) error }
	if errors.As(err, &noted) {
		return noted.withRollbackNote(note)
	}
	return unfinishedNote(err, note)
}

// unfinishedNote adds the rollback note to err: an *api.Error keeps its
// status and code, any other error becomes a 500 carrying the note.
func unfinishedNote(err error, note string) error {
	var ae *api.Error
	if errors.As(err, &ae) {
		cp := *ae
		cp.Message = strings.TrimSpace(cp.Message) + note
		return &cp
	}
	log.Printf("change failed: %v", err)
	return api.Err(fiber.StatusInternalServerError, "internal", "internal error."+note)
}

// ctxHelper returns a detached helperTimeout context.
func ctxHelper() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), helperTimeout)
}

// mutate serialises a panel-to-host mutation under mu with a detached helper
// timeout context.
func mutate(mu sync.Locker, fn func(context.Context) error) error {
	_, err := mutateResult(mu, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

// mutateResult serialises a panel-to-host mutation under mu with a detached
// helper timeout context and returns its result.
func mutateResult[T any](mu sync.Locker, fn func(context.Context) (T, error)) (T, error) {
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := ctxHelper()
	defer cancel()
	return fn(ctx)
}

// stepPlan builds and runs a sequence of forward/undo steps for one mutation.
type stepPlan struct {
	ctx    context.Context
	mapErr func(error) error
	steps  []step
}

func newStepPlan(ctx context.Context, mapErr func(error) error) *stepPlan {
	return &stepPlan{ctx: ctx, mapErr: mapErr}
}

func (p *stepPlan) do(name string, do func() error, undo func(context.Context) error) {
	p.steps = append(p.steps, step{name: name, do: do, undo: undo})
}

func (p *stepPlan) call(name string, do func(context.Context) error, undo func(context.Context) error) {
	p.addCall(name, false, p.mapErr, do, undo)
}

func (p *stepPlan) callWithErr(name string, mapErr func(error) error, do func(context.Context) error, undo func(context.Context) error) {
	p.addCall(name, false, mapErr, do, undo)
}

func (p *stepPlan) callReversible(name string, do func(context.Context) error, undo func(context.Context) error) {
	p.addCall(name, true, p.mapErr, do, undo)
}

func (p *stepPlan) addCall(name string, undoFailed bool, mapErr func(error) error, do func(context.Context) error, undo func(context.Context) error) {
	p.steps = append(p.steps, step{
		name: name,
		do: func() error {
			if err := do(p.ctx); err != nil {
				return mapErr(err)
			}
			return nil
		},
		undo:       undo,
		undoFailed: undoFailed,
	})
}

func (p *stepPlan) run() error {
	return runSteps(p.ctx, p.steps)
}
