// Package txplan sequences multi-step mutations with best-effort reverse
// rollback and mutex-serialised helper timeouts.
package txplan

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// HelperTimeout is the default timeout for detached panel-to-host mutations.
	HelperTimeout = 3 * time.Minute

	// UndoTimeout bounds the whole rollback. The inverses run on their own
	// context, so a forward call that timed out does not fail every inverse.
	UndoTimeout = 15 * time.Second
)

// RollbackNoter is implemented by domain errors that attach a rollback-failure
// note while preserving their own error type, status, or code.
type RollbackNoter interface {
	WithRollbackNote(note string) error
}

// Step is one forward action with an optional inverse. The caller holds
// whatever lock serialises the sequence; Run does no locking.
type Step struct {
	Name string       // for the log line and the error note when the inverse fails
	Do   func() error // forward action; return the error the caller should see
	// Undo is the inverse, nil when the step needs none. It gets the
	// rollback's own context, not the forward one.
	Undo func(ctx context.Context) error
	// UndoFailed also runs the inverse when Do itself fails, for a forward
	// call that can stop part-way (a grant change, say).
	UndoFailed bool
}

// CtxHelper returns a detached context bounded by timeout (or HelperTimeout
// when timeout <= 0).
func CtxHelper(timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = HelperTimeout
	}
	return context.WithTimeout(context.Background(), timeout)
}

// Mutate serialises fn under mu with a detached context bounded by timeout.
func Mutate(mu sync.Locker, timeout time.Duration, fn func(context.Context) error) error {
	_, err := MutateResult(mu, timeout, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

// MutateResult serialises fn under mu with a detached context bounded by
// timeout and returns its result.
func MutateResult[T any](mu sync.Locker, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := CtxHelper(timeout)
	defer cancel()
	return fn(ctx)
}

// Run executes steps in order. On the first failure it runs the inverses of
// the completed steps (and of the failed one when it declares UndoFailed) in
// reverse, best effort, on a fresh context bounded by undoTimeout: an inverse
// that fails is logged and the remaining inverses still run.
//
// When any inverse fails, Run attaches a rollback-failure note via RollbackNoter
// if the failing step's error implements it, otherwise via onIncomplete (or
// fmt.Errorf if onIncomplete is nil).
func Run(ctx context.Context, steps []Step, onIncomplete func(cause error, note string) error) error {
	var done []Step
	for _, s := range steps {
		e := s.Do()
		if e == nil {
			done = append(done, s)
			continue
		}
		if s.UndoFailed {
			done = append(done, s)
		}
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), UndoTimeout)
		defer cancel()
		var undone []string
		for _, d := range slices.Backward(done) {
			if d.Undo == nil {
				continue
			}
			if ue := d.Undo(uctx); ue != nil {
				log.Printf("undoing %s failed: %v", d.Name, ue)
				undone = append(undone, d.Name)
			}
		}
		return unfinished(e, undone, onIncomplete)
	}
	return nil
}

func unfinished(err error, undone []string, onIncomplete func(cause error, note string) error) error {
	if len(undone) == 0 {
		return err
	}
	note := " The rollback did not finish; not undone: " + strings.Join(undone, ", ") + ". The panel's record and the server may disagree."
	var noted RollbackNoter
	if errors.As(err, &noted) {
		return noted.WithRollbackNote(note)
	}
	if onIncomplete != nil {
		return onIncomplete(err, note)
	}
	return fmt.Errorf("%w%s", err, note)
}

// Plan builds and runs a sequence of forward/undo steps for one mutation.
type Plan struct {
	ctx          context.Context
	mapErr       func(error) error
	onIncomplete func(cause error, note string) error
	steps        []Step
}

// NewPlan creates a Plan bound to ctx, using mapErr to translate errors from
// Call/CallReversible steps and onIncomplete when a rollback fails to undo all
// completed steps.
func NewPlan(ctx context.Context, mapErr func(error) error, onIncomplete func(cause error, note string) error) *Plan {
	return &Plan{ctx: ctx, mapErr: mapErr, onIncomplete: onIncomplete}
}

// Do appends a step whose forward action already binds its own context/error
// handling.
func (p *Plan) Do(name string, do func() error, undo func(context.Context) error) {
	p.steps = append(p.steps, Step{Name: name, Do: do, Undo: undo})
}

// Call appends a context-taking step whose error is translated by the plan's
// default mapErr.
func (p *Plan) Call(name string, do func(context.Context) error, undo func(context.Context) error) {
	p.addCall(name, false, p.mapErr, do, undo)
}

// CallWithErr appends a context-taking step with a step-specific error mapper.
func (p *Plan) CallWithErr(name string, mapErr func(error) error, do func(context.Context) error, undo func(context.Context) error) {
	p.addCall(name, false, mapErr, do, undo)
}

// CallReversible appends a context-taking step whose inverse also runs when
// the forward call itself fails part-way.
func (p *Plan) CallReversible(name string, do func(context.Context) error, undo func(context.Context) error) {
	p.addCall(name, true, p.mapErr, do, undo)
}

func (p *Plan) addCall(name string, undoFailed bool, mapErr func(error) error, do func(context.Context) error, undo func(context.Context) error) {
	p.steps = append(p.steps, Step{
		Name: name,
		Do: func() error {
			if err := do(p.ctx); err != nil {
				if mapErr != nil {
					return mapErr(err)
				}
				return err
			}
			return nil
		},
		Undo:       undo,
		UndoFailed: undoFailed,
	})
}

// Run executes the planned steps in order, rolling back on failure.
func (p *Plan) Run() error {
	return Run(p.ctx, p.steps, p.onIncomplete)
}
