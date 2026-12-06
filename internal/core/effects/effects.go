// Package effects owns every mutation of the host: running commands, writing
// files atomically and downloading. Dry-run, logging and cancellation are
// handled here once, so callers describe intent and do not branch on mode.
//
// Commands go through ui.Run (spinner, log capture, failure report); in
// dry-run they are previewed as "[dry-run] ..." instead of executed. The few
// places that must behave differently in dry-run (a package whose repo was
// only previewed cannot be looked up) ask DryRun.
package effects

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"meow/internal/core/fsx"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// Effects performs host mutations for one run.
type Effects struct{ u *ui.UI }

// New returns the Effects that act through u (and honour its dry-run mode).
func New(u *ui.UI) *Effects { return &Effects{u: u} }

// DryRun reports whether mutations are only previewed. Use it only where a
// later step genuinely depends on an earlier mutation having happened.
func (e *Effects) DryRun() bool { return e.u.DryRun() }

// Skip prints a "[dry-run] what" preview and returns true in dry-run, so a
// caller that wants to skip a whole read-modify-write step can return early.
func (e *Effects) Skip(what string) bool { return e.u.DrySkip(what) }

// Run runs c as the step desc. In dry-run it is only previewed.
func (e *Effects) Run(ctx context.Context, desc string, c sys.Cmd) error {
	return e.u.Run(ctx, desc, c)
}

// WriteFile atomically writes data to path, creating parent directories.
// It does nothing in dry-run.
func (e *Effects) WriteFile(path string, data []byte, mode os.FileMode) error {
	if e.DryRun() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return fsx.WriteFile(path, data, mode)
}

// MkdirAll creates dir and its parents. It does nothing in dry-run.
func (e *Effects) MkdirAll(dir string, mode os.FileMode) error {
	if e.DryRun() {
		return nil
	}
	return os.MkdirAll(dir, mode)
}

// FetchTmp downloads url into a fresh temp file next to dest via curl and
// returns the temp path; on failure nothing is left behind. In dry-run the
// command is only previewed and "" is returned.
func (e *Effects) FetchTmp(ctx context.Context, desc, url, dest string) (string, error) {
	if e.DryRun() {
		return "", e.u.Run(ctx, desc, sys.Cmd{Name: "curl", Args: []string{"-fsSL", url, "-o", dest}})
	}
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("%s: %w", desc, err)
	}
	tmp, err := os.CreateTemp(dir, ".meow-dl-*")
	if err != nil {
		return "", fmt.Errorf("%s: %w", desc, err)
	}
	name := tmp.Name()
	tmp.Close()
	if err := e.u.Run(ctx, desc, sys.Cmd{Name: "curl", Args: []string{"-fsSL", url, "-o", name}}); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// Download fetches url to dest (mode 0644) atomically. In dry-run it is only
// previewed.
func (e *Effects) Download(ctx context.Context, desc, url, dest string) error {
	tmp, err := e.FetchTmp(ctx, desc, url, dest)
	if err != nil || tmp == "" {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%s: %w", desc, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%s: %w", desc, err)
	}
	return nil
}
