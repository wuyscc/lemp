package server

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/txplan"
)

// step is one forward action with an optional inverse. The caller holds
// whatever lock serialises the sequence; runSteps does no locking.
type step struct {
	name       string
	do         func() error
	undo       func(ctx context.Context) error
	undoFailed bool
}

func runSteps(ctx context.Context, steps []step) error {
	txSteps := make([]txplan.Step, len(steps))
	for i, s := range steps {
		txSteps[i] = txplan.Step{
			Name:       s.name,
			Do:         s.do,
			Undo:       s.undo,
			UndoFailed: s.undoFailed,
		}
	}
	return txplan.Run(ctx, txSteps, unfinishedNote)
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
	return txplan.CtxHelper(helperTimeout)
}

// mutate serialises a panel-to-host mutation under mu with a detached helper
// timeout context.
func mutate(mu sync.Locker, fn func(context.Context) error) error {
	return txplan.Mutate(mu, helperTimeout, fn)
}

// mutateResult serialises a panel-to-host mutation under mu with a detached
// helper timeout context and returns its result.
func mutateResult[T any](mu sync.Locker, fn func(context.Context) (T, error)) (T, error) {
	return txplan.MutateResult(mu, helperTimeout, fn)
}

// stepPlan builds and runs a sequence of forward/undo steps for one mutation.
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

func (p *stepPlan) run() error {
	return p.Run()
}
