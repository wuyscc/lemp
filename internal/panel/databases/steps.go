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
