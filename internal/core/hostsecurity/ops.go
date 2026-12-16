package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
)

// hostOps provides the shared root pathing, owned-file I/O, command execution,
// binary lookup, and Config lock primitives used by all hostsecurity sub-modules.
type hostOps struct {
	Root   string
	Runner sys.Runner
	Bin    string
	Family string
}

func (m Manager) ops() hostOps {
	return hostOps(m)
}

func (o hostOps) path(name string) string {
	return sys.NewRoot(o.Root).Path(name)
}

func (o hostOps) run(ctx context.Context, name string, args ...string) (string, error) {
	return o.command(ctx, "", name, args...)
}

func (o hostOps) command(ctx context.Context, input, name string, args ...string) (string, error) {
	res, err := o.Runner.Run(ctx, sys.Cmd{
		Name:  name,
		Args:  args,
		Env:   []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"},
		Stdin: strings.NewReader(input),
	})
	if err != nil {
		return string(res.Stdout), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(res.Stderr)))
	}
	return string(res.Stdout), nil
}

func (o hostOps) active(ctx context.Context, unit string) bool {
	out, err := o.run(ctx, "systemctl", "is-active", unit)
	return err == nil && strings.TrimSpace(out) == "active"
}

func (o hostOps) lock(ctx context.Context) (context.Context, func(), error) {
	return o.lockWait(ctx, 5*time.Second)
}

func (o hostOps) lockWait(ctx context.Context, wait time.Duration) (context.Context, func(), error) {
	return hostlock.Acquire(ctx, hostlock.Config(o.Root), hostlock.Options{Wait: wait})
}

func (o hostOps) bin() string {
	if o.Bin == "" {
		return "/usr/local/bin/meow"
	}
	return o.Bin
}

func (o hostOps) meowBinary(errMsg string) (string, error) {
	switch bin := o.bin(); bin {
	case "/usr/bin/meow", "/usr/local/bin/meow":
		return bin, nil
	default:
		return "", conflictError(errMsg)
	}
}

func (o hostOps) write(name string, b []byte, mode os.FileMode) error {
	p := o.path(name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	return sys.WriteFileWith(p, b, mode, sys.WriteOptions{SyncDir: true})
}

func (o hostOps) remove(name string) error {
	err := os.Remove(o.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// owned reads only Meow-owned regular files. Moving an administrator's file
// into a managed path must never grant Meow authority to rewrite it.
func (o hostOps) owned(name string) (string, error) {
	st, err := os.Lstat(o.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > 64*1024 {
		return "", conflictError(fmt.Sprintf("%s is not a managed regular file", name))
	}
	b, err := os.ReadFile(o.path(name))
	if err != nil {
		return "", err
	}
	marker := managed
	if isManagedFail2banFile(name) {
		marker = fail2banManaged
	}
	if !strings.HasPrefix(string(b), marker) {
		return "", conflictError(fmt.Sprintf("%s is managed outside Meow", name))
	}
	return string(b), nil
}

func (o hostOps) reloadJails(ctx context.Context) error {
	if !o.active(ctx, "fail2ban.service") {
		return nil
	}
	if _, err := o.run(ctx, "fail2ban-client", "-t"); err != nil {
		return err
	}
	_, err := o.run(ctx, "fail2ban-client", "reload")
	return err
}
