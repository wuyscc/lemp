package server

import (
	"context"
	"fmt"
	"log"
	"slices"
)

// step is one forward action with an optional inverse. The caller holds
// whatever lock serialises the sequence; runSteps does no locking.
type step struct {
	name string       // for the log line when the inverse fails
	do   func() error // forward action; return the error the caller should see
	undo func() error // inverse, nil when the step needs none
	// undoFailed also runs the inverse when do itself fails, for a forward
	// call that can stop part-way (a grant change, say).
	undoFailed bool
}

// runSteps runs the steps in order. On the first failure it runs the
// inverses of the completed steps (and of the failed one when it declares
// undoFailed) in reverse, best effort: an inverse that fails is logged and
// returned in undoErrs, and the remaining inverses still run. err is the
// failing step's own error, unchanged.
func runSteps(steps []step) (undoErrs []error, err error) {
	var done []step
	for _, s := range steps {
		if e := s.do(); e != nil {
			if s.undoFailed {
				done = append(done, s)
			}
			for _, d := range slices.Backward(done) {
				if d.undo == nil {
					continue
				}
				if ue := d.undo(); ue != nil {
					log.Printf("undoing %s failed: %v", d.name, ue)
					undoErrs = append(undoErrs, fmt.Errorf("undo %s: %w", d.name, ue))
				}
			}
			return undoErrs, e
		}
		done = append(done, s)
	}
	return nil, nil
}

// helperCall adapts one helper call into a step function.
func helperCall(ctx context.Context, h Helper, action string, args any) func() error {
	return func() error { return h.Call(ctx, action, args, nil) }
}

// helperDo is helperCall for a forward action: a failure is passed through
// mapErr, so the step returns the error the API should answer with.
func helperDo(ctx context.Context, h Helper, mapErr func(error) error, action string, args any) func() error {
	return func() error {
		if err := h.Call(ctx, action, args, nil); err != nil {
			return mapErr(err)
		}
		return nil
	}
}
