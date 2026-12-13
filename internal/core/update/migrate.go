package update

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/applog"
	"meow/internal/core/hostlock"
	"meow/internal/core/panelruntime"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
)

const (
	defaultLegacyDir = "/opt/meow-lemp"
	defaultUnitDir   = "/etc/systemd/system"
)

type panelState int

const (
	panelAbsent panelState = iota
	panelOld
	panelNew
)

// MigrateOptions configures MigrateServer for migrating a legacy bash
// meow-lemp server installation to the Go binaries and sealed credentials.
type MigrateOptions struct {
	Root      string         // filesystem root (default "/")
	BinDir    string         // binary directory (default <Root>/usr/local/bin)
	LegacyDir string         // legacy bash directory (default <Root>/opt/meow-lemp)
	UnitDir   string         // systemd unit directory (default <Root>/etc/systemd/system)
	Edition   string         // optional: EditionCLI or EditionFull
	Creds     *secrets.Store // optional encrypted store override
	Runner    sys.Runner     // command runner (default sys.Exec{})
	UI        *ui.UI         // output sink
	DryRun    bool
}

// MigrateResult reports which migration actions were performed.
type MigrateResult struct {
	PanelRelocated      bool
	UnitsRendered       bool
	LegacyDirRemoved    bool
	BridgeSymlinked     bool
	CredentialsMigrated bool
	CredentialsDeferred bool
	Changes             []string
}

func (r *MigrateResult) record(u *ui.UI, msg string) {
	r.Changes = append(r.Changes, msg)
	u.OK("%s", msg)
}

func rootPath(root, abs string) string {
	if root == "" || root == "/" {
		return abs
	}
	return filepath.Join(root, strings.TrimPrefix(abs, "/"))
}

// MigrateServer performs idempotent migration of an existing bash meow-lemp
// installation: relocates legacy meow-panel, re-renders systemd units, cleans
// up /opt/meow-lemp (preserving a bridge symlink if an old panel remains), and
// conditionally encrypts /root/.meow-lemp/credentials into credentials.enc.
// Vhosts, state, env.json, and site users are left untouched.
func MigrateServer(ctx context.Context, opts MigrateOptions) (MigrateResult, error) {
	var res MigrateResult
	binDir := opts.BinDir
	if binDir == "" {
		binDir = rootPath(opts.Root, DefaultBinDir)
	}
	legacyDir := opts.LegacyDir
	if legacyDir == "" {
		legacyDir = rootPath(opts.Root, defaultLegacyDir)
	}
	unitDir := opts.UnitDir
	if unitDir == "" {
		unitDir = rootPath(opts.Root, defaultUnitDir)
	}
	credsPlain := rootPath(opts.Root, secrets.DefaultPlaintextPath)

	u := opts.UI
	if u == nil {
		u = ui.New(ui.Options{DryRun: opts.DryRun})
	}

	runner := opts.Runner
	if runner == nil {
		runner = sys.Exec{}
	}

	if err := ensureDefaultNginxVhost(ctx, opts.Root, u, runner, opts.DryRun, &res); err != nil {
		return res, err
	}

	_, legacyErr := os.Lstat(legacyDir)
	_, credsErr := os.Lstat(credsPlain)

	meowBin := filepath.Join(binDir, "meow")
	panelBin := filepath.Join(binDir, "meow-panel")
	legacyPanel := filepath.Join(legacyDir, "panel", "meow-panel")

	if !errors.Is(legacyErr, fs.ErrNotExist) || !errors.Is(credsErr, fs.ErrNotExist) {
		if legacyErr == nil {
			if err := relocatePanelAndRenderUnits(ctx, opts, runner, u, legacyPanel, panelBin, unitDir, &res); err != nil {
				return res, err
			}
		}

		ps := detectPanelState(ctx, runner, panelBin)

		if legacyErr == nil {
			if err := cleanupLegacyDir(u, legacyDir, meowBin, ps, opts.DryRun, &res); err != nil {
				return res, err
			}
		}

		if credsErr == nil {
			store := opts.Creds
			if store == nil {
				store = &secrets.Store{
					Path:   rootPath(opts.Root, secrets.DefaultStorePath),
					Sealer: &secrets.Sealer{Path: rootPath(opts.Root, secrets.DefaultKeyPath)},
				}
			}
			if err := migrateCredentials(u, store, credsPlain, ps, opts.DryRun, &res); err != nil {
				return res, err
			}
		}
	}

	if !res.UnitsRendered && panelUnitsExist(unitDir) && (opts.Edition == EditionFull || panelUnitsStale(runner, opts.Root, panelBin, unitDir)) {
		if err := syncPanelUnits(ctx, runner, u, opts.Root, panelBin, unitDir, opts.DryRun, &res); err != nil {
			return res, err
		}
	}

	if !opts.DryRun && (opts.Root != "" || binDir == DefaultBinDir) {
		if err := applog.InstallRetention(opts.Root); err != nil {
			return res, err
		}
	}
	return res, nil
}

// ensureDefaultNginxVhost removes the stock nginx.org default.conf and writes
// 00-default.conf on servers installed before the catch-all fallback existed.
func ensureDefaultNginxVhost(ctx context.Context, root string, u *ui.UI, runner sys.Runner, dry bool, res *MigrateResult) error {
	if _, err := os.Stat(rootPath(root, "/etc/meow-lemp/state")); err != nil {
		return nil
	}
	l := nginx.At(root)
	if _, err := os.Stat(l.VhostDir()); err != nil {
		return nil
	}
	if _, err := os.Stat(l.DefaultVhost()); err == nil {
		return nil
	}
	if dry {
		u.Info("[dry-run] remove stock default.conf and write %s", l.DefaultVhost())
		return nil
	}
	// Write and reload under the configuration lock, like any nginx change.
	// The update ctx carries the install lock, which ranks below it.
	spec := hostlock.Config(root)
	lockCtx, unlock, err := hostlock.Acquire(ctx, spec, hostlock.Options{
		Wait: txn.DefaultLockWait,
		OnWait: func(h hostlock.Holder, _ time.Duration) {
			u.Info("%s", hostlock.WaitingMessage(spec.Label, h))
		},
	})
	if err != nil {
		return fmt.Errorf("write %s: %w", l.DefaultVhost(), err)
	}
	defer unlock()
	ctx = lockCtx
	if _, err := os.Stat(l.DefaultVhost()); err == nil {
		return nil // written while this waited for the lock
	}
	if err := os.Remove(l.Vhost("default")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove stock default.conf: %w", err)
	}
	if err := sys.WriteFile(l.DefaultVhost(), []byte(nginx.DefaultVhostConf(nginx.HasIPv6())), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", l.DefaultVhost(), err)
	}
	if _, err := runner.Run(ctx, sys.Cmd{Name: "nginx", Args: []string{"-t"}}); err == nil {
		_, _ = runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"reload", "nginx"}})
	}
	res.record(u, "Installed catch-all nginx fallback vhost (00-default.conf)")
	return nil
}

func relocatePanelAndRenderUnits(ctx context.Context, opts MigrateOptions, runner sys.Runner, u *ui.UI, legacyPanel, panelBin, unitDir string, res *MigrateResult) error {
	info, err := os.Stat(legacyPanel)
	if err != nil || info.IsDir() {
		return nil
	}

	if _, err := os.Stat(panelBin); errors.Is(err, fs.ErrNotExist) {
		if opts.DryRun {
			u.Info("[dry-run] move %s to %s", legacyPanel, panelBin)
		} else {
			if err := InstallBinary(legacyPanel, panelBin); err != nil {
				return fmt.Errorf("relocate meow-panel: %w", err)
			}
			res.PanelRelocated = true
			res.record(u, fmt.Sprintf("Moved %s to %s", legacyPanel, panelBin))
		}
	}

	return syncPanelUnits(ctx, runner, u, opts.Root, panelBin, unitDir, opts.DryRun, res)
}

func syncPanelUnits(ctx context.Context, runner sys.Runner, u *ui.UI, root, panelBin, unitDir string, dryRun bool, res *MigrateResult) error {
	if dryRun {
		u.Info("[dry-run] re-render meow-panel systemd units for %s and restart services", panelBin)
		return nil
	}
	units := panelruntime.Systemd{Root: sys.NewRoot(root), Dir: unitDir, Runner: runner, Progress: u.Info}
	if err := units.Configure(ctx, panelBin); err != nil {
		return err
	}
	u.Info("Restarting panel services and checking readiness")
	if err := units.Restart(ctx); err != nil {
		return err
	}
	res.UnitsRendered = true
	res.record(u, fmt.Sprintf("Updated meow-panel systemd units (ExecStart=%s)", panelBin))
	return nil
}

// panelUnitsStale reports whether the installed panel and helper units differ
// from this binary's templates. `meow update` finalizes a release with the
// binary being replaced, so the new binary fixes the units on its next run.
// A unit that cannot be read counts as not stale: it is not this check's job.
func panelUnitsStale(runner sys.Runner, root, panelBin, unitDir string) bool {
	if _, err := os.Stat(panelBin); err != nil {
		return false
	}
	units := panelruntime.Systemd{Root: sys.NewRoot(root), Dir: unitDir, Runner: runner}
	stale, err := units.Stale(panelBin)
	return err == nil && stale
}

func panelUnitsExist(unitDir string) bool {
	for _, unit := range []string{"meow-panel.service", "meow-helper.service"} {
		if _, err := os.Stat(filepath.Join(unitDir, unit)); err == nil {
			return true
		}
	}
	return false
}

func detectPanelState(ctx context.Context, runner sys.Runner, panelBin string) panelState {
	info, err := os.Stat(panelBin)
	if err != nil || info.IsDir() {
		return panelAbsent
	}
	res, _ := runner.Run(ctx, sys.Cmd{Name: panelBin, Args: []string{"helper", "-h"}})
	combined := strings.TrimSpace(string(res.Stdout) + "\n" + string(res.Stderr))
	if combined != "" {
		if strings.Contains(combined, "-meow-bin") {
			return panelOld
		}
		return panelNew
	}
	if data, err := os.ReadFile(panelBin); err == nil {
		if bytes.Contains(data, []byte("-meow-bin")) {
			return panelOld
		}
	}
	return panelNew
}

func isBridgeOnly(legacyDir, meowBin string) bool {
	entries, err := os.ReadDir(legacyDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "meow" {
		return false
	}
	linkPath := filepath.Join(legacyDir, "meow")
	fi, err := os.Lstat(linkPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return false
	}
	target, err := os.Readlink(linkPath)
	if err != nil {
		return false
	}
	return target == meowBin || target == filepath.Join(DefaultBinDir, "meow")
}

func cleanupLegacyDir(u *ui.UI, legacyDir, meowBin string, ps panelState, dryRun bool, res *MigrateResult) error {
	if isBridgeOnly(legacyDir, meowBin) {
		if ps == panelOld {
			return nil
		}
		if dryRun {
			u.Info("[dry-run] remove bridge directory %s", legacyDir)
			return nil
		}
		if err := os.RemoveAll(legacyDir); err != nil {
			return err
		}
		res.LegacyDirRemoved = true
		res.record(u, fmt.Sprintf("Removed legacy bridge %s", legacyDir))
		return nil
	}

	if dryRun {
		u.Info("[dry-run] remove %s", legacyDir)
		if ps == panelOld {
			u.Info("[dry-run] create bridge symlink %s -> %s", filepath.Join(legacyDir, "meow"), meowBin)
		}
		return nil
	}

	if err := os.RemoveAll(legacyDir); err != nil {
		return err
	}
	res.LegacyDirRemoved = true
	res.record(u, fmt.Sprintf("Removed legacy directory %s", legacyDir))

	if ps == panelOld {
		if err := os.MkdirAll(legacyDir, 0o755); err != nil {
			return err
		}
		bridge := filepath.Join(legacyDir, "meow")
		if err := os.Symlink(meowBin, bridge); err != nil {
			return err
		}
		res.BridgeSymlinked = true
		res.record(u, fmt.Sprintf("Created bridge symlink %s -> %s for legacy meow-panel", bridge, meowBin))
	}
	return nil
}

func migrateCredentials(u *ui.UI, store *secrets.Store, credsPlain string, ps panelState, dryRun bool, res *MigrateResult) error {
	if ps == panelOld {
		res.CredentialsDeferred = true
		return nil
	}
	if dryRun {
		u.Info("[dry-run] encrypt %s into %s and securely remove plaintext", credsPlain, store.Path)
		return nil
	}

	expected, err := parsePlaintextCreds(credsPlain)
	if err != nil {
		return err
	}
	if len(expected) > 0 {
		if _, err := store.Import(credsPlain); err != nil {
			return fmt.Errorf("import credentials: %w", err)
		}
		for k, want := range expected {
			got, ok, err := store.Get(k)
			if err != nil {
				return fmt.Errorf("verify credentials round-trip for %q: %w", k, err)
			}
			if !ok || got != want {
				return fmt.Errorf("verify credentials round-trip for %q: value mismatch", k)
			}
		}
	}
	if err := secureRemove(credsPlain); err != nil {
		return fmt.Errorf("remove plaintext credentials: %w", err)
	}
	res.CredentialsMigrated = true
	res.record(u, fmt.Sprintf("Encrypted %s into %s and removed plaintext", credsPlain, store.Path))
	return nil
}

func parsePlaintextCreds(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := make(map[string]string)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("parse %s: line without '='", path)
		}
		out[k] = v
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// secureRemove overwrites path with zeros, syncs, and unlinks it.
func secureRemove(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if size := info.Size(); size > 0 {
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		zeros := make([]byte, 4096)
		rem := size
		for rem > 0 {
			n := int64(len(zeros))
			if rem < n {
				n = rem
			}
			if _, werr := f.Write(zeros[:n]); werr != nil {
				f.Close()
				return werr
			}
			rem -= n
		}
		if serr := f.Sync(); serr != nil {
			f.Close()
			return serr
		}
		if cerr := f.Close(); cerr != nil {
			return cerr
		}
	}
	return os.Remove(path)
}
