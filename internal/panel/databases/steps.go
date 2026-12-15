package databases

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	helperTimeout = 3 * time.Minute
	// undoTimeout bounds the whole rollback. The inverses run on their own
	// context, so a forward call that timed out does not fail every inverse.
	undoTimeout = 15 * time.Second
)

func ctxHelper() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), helperTimeout)
}

type step struct {
	name       string
	do         func() error
	undo       func(ctx context.Context) error
	undoFailed bool
}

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

func unfinished(err error, undone []string) error {
	if len(undone) == 0 {
		return err
	}
	note := " The rollback did not finish; not undone: " + strings.Join(undone, ", ") + ". The panel's record and the server may disagree."
	var noted interface{ withRollbackNote(string) error }
	if errors.As(err, &noted) {
		return noted.withRollbackNote(note)
	}
	log.Printf("change failed: %v", err)
	return &Error{Kind: ErrInternal, Cause: err, Note: note}
}

func mutate(mu sync.Locker, fn func(context.Context) error) error {
	_, err := mutateResult(mu, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, fn(ctx)
	})
	return err
}

func mutateResult[T any](mu sync.Locker, fn func(context.Context) (T, error)) (T, error) {
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := ctxHelper()
	defer cancel()
	return fn(ctx)
}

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
