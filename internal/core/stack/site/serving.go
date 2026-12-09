package site

import (
	"context"

	"meow/internal/core/txn"
)

// ServingPoolChange identifies a PHP-FPM pool edit and the version to reload.
type ServingPoolChange struct {
	Version string
	Edit    txn.Step
}

// ServingChange applies the pool and nginx changes as one transaction. A
// new pool reload precedes nginx, and a retired pool reload follows it.
// Callers provide filesystem edits and their platform's transaction adapter.
type ServingChange struct {
	Pool        ServingPoolChange
	Nginx       []txn.Step
	RetiredPool ServingPoolChange
}

// Apply stages the edits before validating and reloading the affected daemons.
// Failed changes restore the old artifacts and daemon configuration.
func (c ServingChange) Apply(ctx context.Context, tx *txn.Txn) error {
	steps, targets := c.stepsAndTargets()
	return tx.Transact(ctx, false, steps, targets...)
}

func (c ServingChange) stepsAndTargets() ([]txn.Step, []string) {
	steps := make([]txn.Step, 0, len(c.Nginx)+2)
	var targets []string
	if c.Pool.Edit != nil {
		steps = append(steps, c.Pool.Edit)
		targets = append(targets, "php-fpm:"+c.Pool.Version)
	}
	if len(c.Nginx) != 0 {
		steps = append(steps, c.Nginx...)
		targets = append(targets, "nginx")
	}
	if c.RetiredPool.Edit != nil {
		steps = append(steps, c.RetiredPool.Edit)
		targets = append(targets, "php-fpm:"+c.RetiredPool.Version)
	}
	return steps, targets
}
