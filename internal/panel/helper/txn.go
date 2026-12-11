package helper

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

type helperTxn struct {
	s                *Server
	php              *state.PHP
	sitePHP          map[string]*state.PHP
	afterNginxReload func(context.Context) error
}

func (h helperTxn) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	// sys.Exec gives a command with a User its own environment.
	if c.Env == nil && c.User == "" {
		c.Env = helperEnv
	}
	return h.s.cfg.Runner.Run(ctx, c)
}

func (h helperTxn) NginxFixLabels(ctx context.Context) error {
	h.s.fixNginxLabels(ctx)
	return nil
}

func (h helperTxn) PHPFPMBin(ver string) string {
	if p := h.sitePHP[ver]; p != nil {
		return p.FPMBin
	}
	if h.php != nil && h.php.Ver == ver {
		return h.php.FPMBin
	}
	for _, p := range h.s.cfg.PHP {
		if p.Ver == ver {
			return p.FPMBin
		}
	}
	return "php-fpm" + ver
}

func (h helperTxn) PHPFPMService(ver string) string {
	if p := h.sitePHP[ver]; p != nil {
		return p.FPMService
	}
	if h.php != nil && h.php.Ver == ver {
		return h.php.FPMService
	}
	for _, p := range h.s.cfg.PHP {
		if p.Ver == ver {
			return p.FPMService
		}
	}
	return "php" + ver + "-fpm"
}

func (h *helperTxn) Reload(ctx context.Context, svc string) error {
	_, err := h.s.run(ctx, rpc.CodeExecFailed, "systemctl", "reload", "--", svc)
	if err == nil && svc == "nginx" && h.afterNginxReload != nil {
		verify := h.afterNginxReload
		h.afterNginxReload = nil // A rollback reload restores the previous listeners.
		return verify(ctx)
	}
	return err
}

func (h helperTxn) Restart(ctx context.Context, svc string) error {
	_, err := h.s.run(ctx, rpc.CodeExecFailed, "systemctl", "restart", "--", svc)
	return err
}

// rpcConfigWait is how long a panel request, which holds s.mu, waits for the
// nginx/PHP configuration lock: at most 20s, and never into the last 5s
// before its deadline, so the busy error still reaches the panel.
func rpcConfigWait(ctx context.Context) time.Duration {
	wait := 20 * time.Second
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)-5*time.Second)
	}
	return max(wait, 0)
}

// newTxn returns a transaction that holds the configuration lock with the
// panel request wait.
func (a helperTxn) newTxn() *txn.Txn {
	return txn.New(a, nil, a, &a).WithLock(a.s.cfg.Root).WithLockWait(rpcConfigWait)
}

// lockConfig takes the nginx/PHP configuration lock for a panel request that
// tests or reloads services outside a transaction.
func (s *Server) lockConfig(ctx context.Context) (context.Context, func(), error) {
	lockCtx, release, err := hostlock.Acquire(ctx, hostlock.Config(s.cfg.Root), hostlock.Options{Wait: rpcConfigWait(ctx)})
	if err != nil {
		if he, ok := busyError(err); ok {
			return nil, nil, he
		}
		if ctx.Err() != nil {
			return nil, nil, errf(rpc.CodeTimeout, "configuration lock: "+ctx.Err().Error())
		}
		return nil, nil, errf(rpc.CodeInternal, err.Error())
	}
	return lockCtx, release, nil
}

// busyError maps a lock another holder kept to rpc.CodeBusy, naming the holder.
func busyError(err error) (*rpc.Error, bool) {
	busy, ok := errors.AsType[*hostlock.BusyError](err)
	if !ok {
		return nil, false
	}
	return errf(rpc.CodeBusy, busy.Error()), true
}

// transact runs steps via core/txn and maps validation/reload failures to
// helper protocol error codes.
func (s *Server) transact(ctx context.Context, steps []txn.Step, targets ...string) error {
	return (helperTxn{s: s}).transact(ctx, steps, targets...)
}

func (a helperTxn) transact(ctx context.Context, steps []txn.Step, targets ...string) error {
	return transactionError(ctx, a.newTxn().Transact(ctx, false, steps, targets...))
}

func (a helperTxn) transactServing(ctx context.Context, change site.ServingChange) error {
	return transactionError(ctx, change.Apply(ctx, a.newTxn()))
}

func transactionError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if he, ok := busyError(err); ok {
		return he
	}
	var re *txn.ReloadError
	if errors.As(err, &re) {
		if re.RollbackErr != nil {
			log.Printf("helper: rollback: %v", re.RollbackErr)
		}
		if re.ReapplyErr != nil {
			log.Printf("helper: reload %s after rollback: %v", re.Service, re.ReapplyErr)
		}
	}
	var he *rpc.Error
	if errors.As(err, &he) {
		return he
	}
	var ce *txn.CheckError
	if errors.As(err, &ce) {
		if ce.RollbackErr != nil {
			log.Printf("helper: rollback: %v", ce.RollbackErr)
		}
		if ctx.Err() != nil {
			return errf(rpc.CodeTimeout, ce.Cmd+": "+ctx.Err().Error())
		}
		code := rpc.CodeNginxTestFailed
		if strings.HasPrefix(ce.Target, "php-fpm:") {
			code = rpc.CodePHPTestFailed
		}
		return errf(code, strings.TrimSpace(ce.Cmd+": "+ce.Err.Error()+"\n"+string(ce.Output)))
	}
	return errf(rpc.CodeInternal, err.Error())
}

func wrapRootStep(step txn.Step) txn.Step {
	return func() (func() error, bool, error) {
		undo, changed, err := step()
		if err != nil {
			if errors.Is(err, txn.ErrNotRegular) {
				return nil, false, errf(rpc.CodePathEscape, "managed file is not a regular file")
			}
			return nil, false, errf(rpc.CodeIO, err.Error())
		}
		return undo, changed, nil
	}
}

// put atomically writes dir/base owned by dir's owner (group gid if >= 0).
func (s *Server) put(dir, base, content string, perm fs.FileMode, gid int) txn.Step {
	return wrapRootStep(txn.RootPut(dir, base, content, perm, gid))
}

// remove deletes dir/base if present.
func (s *Server) remove(dir, base string) txn.Step {
	return wrapRootStep(txn.RootRemove(dir, base))
}
