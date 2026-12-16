package helper

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"strings"
	"time"

	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/panel/helper/rpc"
)

type helperTxn struct {
	s   *Server
	php phpInventory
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
	return h.php.bin(ver)
}

func (h helperTxn) PHPFPMService(ver string) string {
	return h.php.service(ver)
}

func (h helperTxn) Reload(ctx context.Context, svc string) error {
	_, err := h.s.run(ctx, rpc.CodeExecFailed, "systemctl", "reload", "--", svc)
	return err
}

func (h helperTxn) Restart(ctx context.Context, svc string) error {
	_, err := h.s.run(ctx, rpc.CodeExecFailed, "systemctl", "restart", "--", svc)
	return err
}

type postReloadServices struct {
	txn.Services
	afterNginxReload func(context.Context) error
	ran              bool
}

func (p *postReloadServices) Reload(ctx context.Context, svc string) error {
	if err := p.Services.Reload(ctx, svc); err != nil {
		return err
	}
	if svc == "nginx" && !p.ran && p.afterNginxReload != nil {
		p.ran = true // A rollback reload restores the previous listeners.
		return p.afterNginxReload(ctx)
	}
	return nil
}

func (a helperTxn) servicesWithPostReload(afterNginxReload func(context.Context) error) txn.Services {
	if afterNginxReload == nil {
		return a
	}
	return &postReloadServices{Services: a, afterNginxReload: afterNginxReload}
}

// newTxn returns a transaction that holds the configuration lock with the
// panel request wait.
func (a helperTxn) newTxn() *txn.Txn {
	return a.newTxnWithServices(a)
}

func (a helperTxn) newTxnWithServices(svcs txn.Services) *txn.Txn {
	return txn.New(a, nil, a, svcs).WithLock(a.s.cfg.Root).WithLockWait(func(ctx context.Context) time.Duration {
		return a.s.lockWait(ctx, configLock)
	})
}

// transact runs steps via core/txn and maps validation/reload failures to
// helper protocol error codes.
func (s *Server) transact(ctx context.Context, steps []txn.Step, targets ...string) error {
	return (helperTxn{s: s}).transact(ctx, steps, targets...)
}

func (a helperTxn) transact(ctx context.Context, steps []txn.Step, targets ...string) error {
	return a.transactAfterReload(ctx, steps, nil, targets...)
}

func (a helperTxn) transactAfterReload(ctx context.Context, steps []txn.Step, afterNginxReload func(context.Context) error, targets ...string) error {
	return transactionError(ctx, a.newTxnWithServices(a.servicesWithPostReload(afterNginxReload)).Transact(ctx, false, steps, targets...))
}

func (a helperTxn) transactServing(ctx context.Context, change site.ServingChange) error {
	return a.transactServingAfterReload(ctx, change, nil)
}

func (a helperTxn) transactServingAfterReload(ctx context.Context, change site.ServingChange, afterNginxReload func(context.Context) error) error {
	return transactionError(ctx, change.Apply(ctx, a.newTxnWithServices(a.servicesWithPostReload(afterNginxReload))))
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
