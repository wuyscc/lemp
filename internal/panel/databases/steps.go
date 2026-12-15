package databases

import (
	"context"
	"log"
	"sync"

	"meow/internal/panel/txplan"
)

const (
	helperTimeout = txplan.HelperTimeout
	undoTimeout   = txplan.UndoTimeout
)

func ctxHelper() (context.Context, context.CancelFunc) {
	return txplan.CtxHelper(helperTimeout)
}

func unfinishedNote(err error, note string) error {
	log.Printf("change failed: %v", err)
	return &Error{Kind: ErrInternal, Cause: err, Note: note}
}

func mutate(mu sync.Locker, fn func(context.Context) error) error {
	return txplan.Mutate(mu, helperTimeout, fn)
}

func mutateResult[T any](mu sync.Locker, fn func(context.Context) (T, error)) (T, error) {
	return txplan.MutateResult(mu, helperTimeout, fn)
}

type stepPlan struct {
	*txplan.Plan
}

func newStepPlan(ctx context.Context, mapErr func(error) error) *stepPlan {
	return &stepPlan{Plan: txplan.NewPlan(ctx, mapErr, unfinishedNote)}
}

func (p *stepPlan) do(name string, do func() error, undo func(context.Context) error) {
	p.Do(name, do, undo)
}

func (p *stepPlan) call(name string, do func(context.Context) error, undo func(context.Context) error) {
	p.Call(name, do, undo)
}

func (p *stepPlan) callWithErr(name string, mapErr func(error) error, do func(context.Context) error, undo func(context.Context) error) {
	p.CallWithErr(name, mapErr, do, undo)
}

func (p *stepPlan) callReversible(name string, do func(context.Context) error, undo func(context.Context) error) {
	p.CallReversible(name, do, undo)
}

func (p *stepPlan) run() error {
	return p.Run()
}
