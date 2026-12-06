// Package txn is the Go port of init/lib/txn.sh: snapshot config files, validate
// the change, then keep (and reload) it or roll it back.
package txn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Distro is what txn needs from the distro adapter.
type Distro interface {
	NginxFixLabels(ctx context.Context) error
	PHPFPMBin(ver string) string
	PHPFPMService(ver string) string
}

// Services is what txn needs from the service manager (svc.Manager).
type Services interface {
	Reload(ctx context.Context, svc string) error
	Restart(ctx context.Context, svc string) error
}

// Txn holds one open change at a time.
type Txn struct {
	runner sys.Runner
	ui     *ui.UI
	distro Distro
	svcs   Services
	dir    string
	files  []string
	modes  []os.FileMode
	had    []bool
}

// New returns a Txn.
func New(r sys.Runner, u *ui.UI, d Distro, s Services) *Txn {
	return &Txn{runner: r, ui: u, distro: d, svcs: s}
}

// Begin snapshots files; a missing file is removed again on rollback. A second
// Begin discards the previous snapshot.
func (t *Txn) Begin(files ...string) error {
	t.end()
	dir, err := os.MkdirTemp("", "meow-txn-")
	if err != nil {
		return err
	}
	t.dir, t.files = dir, append([]string(nil), files...)
	t.modes, t.had = make([]os.FileMode, len(files)), make([]bool, len(files))
	for i, f := range files {
		st, err := os.Stat(f)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.end()
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), b, 0o600); err != nil {
			t.end()
			return err
		}
		t.modes[i], t.had[i] = st.Mode().Perm(), true
	}
	return nil
}

func (t *Txn) end() {
	if t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	t.dir, t.files, t.modes, t.had = "", nil, nil, nil
}

// Rollback restores the snapshot, writing in place so mode and ownership stay.
func (t *Txn) Rollback() error {
	var errs []error
	for i, f := range t.files {
		if !t.had[i] {
			if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
				errs = append(errs, err)
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join(t.dir, strconv.Itoa(i)))
		if err == nil {
			// O_TRUNC without O_CREATE-mode change keeps an existing file's mode/owner.
			err = writeInPlace(f, b, t.modes[i])
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	t.end()
	return errors.Join(errs...)
}

func writeInPlace(path string, b []byte, mode os.FileMode) error {
	fh, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := fh.Write(b); err != nil {
		fh.Close()
		return err
	}
	return fh.Close()
}

// Check validates each target; on rejection it rolls back and returns an error
// naming the target. On success the change stays open.
func (t *Txn) Check(ctx context.Context, targets ...string) error {
	for _, tg := range targets {
		var c sys.Cmd
		var label string
		switch {
		case tg == "nginx":
			t.ui.Info("Testing the nginx configuration")
			c, label = sys.Cmd{Name: "nginx", Args: []string{"-t"}}, "nginx"
		case strings.HasPrefix(tg, "php-fpm:"):
			ver := strings.TrimPrefix(tg, "php-fpm:")
			t.ui.Info("Testing the PHP-FPM %s configuration", ver)
			c, label = sys.Cmd{Name: t.distro.PHPFPMBin(ver), Args: []string{"-t"}}, "PHP-FPM "+ver
		default:
			continue
		}
		res, err := t.runner.Run(ctx, c)
		t.ui.LogOutput(res.Stdout)
		t.ui.LogOutput(res.Stderr)
		if tg == "nginx" {
			_ = t.distro.NginxFixLabels(ctx) // nginx -t as root can leave a mislabeled pid file
		}
		if err != nil {
			rerr := t.Rollback()
			e := fmt.Errorf("%s rejected the new configuration; the change was rolled back: %w", label, err)
			if lp := t.ui.LogPath(); lp != "" {
				t.ui.ErrRaw(t.ui.TailLog(15))
				e = fmt.Errorf("%w (details: %s)", e, lp)
			} else if out := t.ui.Tail(strings.TrimSpace(string(res.Stdout)+string(res.Stderr))+"\n", 15); strings.TrimSpace(out) != "" {
				e = fmt.Errorf("%w\n%s", e, strings.TrimSuffix(out, "\n"))
			}
			if rerr != nil {
				e = errors.Join(e, fmt.Errorf("rollback: %w", rerr))
			}
			return e
		}
	}
	return nil
}

// Commit validates, drops the snapshot, then reloads (or restarts) each
// target's service. Dry-run validates but does not touch services.
func (t *Txn) Commit(ctx context.Context, restart bool, targets ...string) error {
	if err := t.Check(ctx, targets...); err != nil {
		return err
	}
	t.end()
	for _, tg := range targets {
		var svc string
		switch {
		case tg == "nginx":
			svc = "nginx"
		case strings.HasPrefix(tg, "php-fpm:"):
			svc = t.distro.PHPFPMService(strings.TrimPrefix(tg, "php-fpm:"))
		default:
			continue
		}
		verb := "reload"
		if restart {
			verb = "restart"
		}
		if t.ui.DrySkip(verb + " " + svc) {
			continue
		}
		var err error
		if restart {
			err = t.svcs.Restart(ctx, svc)
		} else {
			err = t.svcs.Reload(ctx, svc)
		}
		if err != nil {
			return fmt.Errorf("%s %s: %w", verb, svc, err)
		}
	}
	return nil
}
