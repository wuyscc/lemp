package update

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"meow/internal/core/hostdb"
	"meow/internal/core/hostlock"
	"meow/internal/core/packages"
	"meow/internal/core/state"
	"meow/internal/core/statecutover"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const (
	pendingReleaseDir  = ".meow-update"
	pendingReleaseFile = "release.json"
)

// releaseInstallation retains the approved, verified binaries until server
// finalization succeeds. The checkpoint also covers an interrupted replacement
// of the individual binaries in a full edition.
type releaseInstallation struct {
	binDir       string
	root         string
	unitDir      string
	checksumPath string
	runner       sys.Runner
	out          *ui.UI

	lockFile       *os.File
	releaseInstall func()
	checkpoint     *pendingRelease
}

type pendingRelease struct {
	Edition     string            `json:"edition"`
	Asset       string            `json:"asset"`
	SHA256      string            `json:"sha256"`
	Binaries    map[string]string `json:"binaries"`
	Offline     bool              `json:"offline,omitempty"`
	StateBackup bool              `json:"state_backup,omitempty"`
}

// openReleaseInstallation keeps the directory locked from checkpoint inspection
// through installation. A read-only local check only verifies its archive.
// On an installed host it first takes the install lock, so an update never
// replaces binaries or migrates state under a running install. The returned
// ctx carries that lock.
func (u *Updater) openReleaseInstallation(ctx context.Context, out *ui.UI, readOnly bool) (context.Context, *releaseInstallation, error) {
	runner := u.Runner
	if runner == nil {
		runner = sys.Exec{}
	}
	i := &releaseInstallation{
		binDir: u.binDir(), root: u.Root, unitDir: u.UnitDir,
		checksumPath: u.ChecksumPath, runner: runner, out: out,
	}
	if !readOnly {
		var err error
		if ctx, err = i.lockInstall(ctx); err != nil {
			return nil, nil, err
		}
		err = i.lockDirectory()
		if errors.Is(err, os.ErrNotExist) {
			// Inspection and resume require the same lock as installation.
			// If another updater creates the directory, install rechecks it.
			return ctx, i, nil
		}
		if err != nil {
			i.close()
			return nil, nil, fmt.Errorf("release installation: %w", err)
		}
	}
	if !readOnly || u.File == "" {
		var err error
		i.checkpoint, err = i.readCheckpoint()
		if err != nil {
			i.close()
			return nil, nil, fmt.Errorf("release installation: %w", err)
		}
	}
	return ctx, i, nil
}

func (i *releaseInstallation) close() {
	if i.lockFile != nil {
		i.lockFile.Close()
		i.lockFile = nil
	}
	if i.releaseInstall != nil {
		i.releaseInstall()
		i.releaseInstall = nil
	}
}

// lockInstall takes the install lock, fail fast, when this update manages an
// installed host. A host without installation state has no install to wait for.
func (i *releaseInstallation) lockInstall(ctx context.Context) (context.Context, error) {
	if !i.managesHostState() {
		return ctx, nil
	}
	lockCtx, release, err := state.Store{Root: i.root}.LockInstallResume(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return ctx, nil
	}
	if busy, ok := errors.AsType[*hostlock.BusyError](err); ok {
		return nil, installInProgressError{busy}
	}
	if err != nil {
		return nil, fmt.Errorf("locking the stack installation: %w", err)
	}
	i.releaseInstall = release
	return lockCtx, nil
}

// installInProgressError tells the user to retry the update after the install.
type installInProgressError struct{ *hostlock.BusyError }

func (e installInProgressError) Error() string {
	return "an install is in progress (" + e.HeldBy() + "); run meow update after it finishes"
}

func (e installInProgressError) Unwrap() error { return e.BusyError }

func (i *releaseInstallation) pendingAsset() string {
	if i.checkpoint == nil {
		return ""
	}
	return i.checkpoint.Asset
}

func (i *releaseInstallation) localReleaseEdition() string {
	if i.checkpoint != nil {
		// A partial replacement can leave an edition-specific binary absent.
		return i.checkpoint.Edition
	}
	return detectInstalledEdition(i.root, i.binDir)
}

func (i *releaseInstallation) resume(ctx context.Context) error {
	return i.finish(ctx, *i.checkpoint)
}

// resumeChecked matches a local archive to the approved checkpoint before
// resuming it. An archive for a different release cannot take over the attempt.
func (i *releaseInstallation) resumeChecked(ctx context.Context, release checkedRelease) (bool, error) {
	if i.checkpoint == nil {
		return false, nil
	}
	if i.checkpoint.Asset != release.asset || !strings.EqualFold(i.checkpoint.SHA256, release.sha256) {
		return true, fmt.Errorf("another release is staged; run meow update to finish %s", i.checkpoint.Asset)
	}
	return true, i.resume(ctx)
}

func (i *releaseInstallation) install(ctx context.Context, edition string, release checkedRelease, dir string, offline bool) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("binary install: %w", err)
	}
	if i.lockFile == nil {
		// The directory was absent when the release was checked. Recheck
		// under its lock before staging in case another updater created it.
		if err := os.MkdirAll(i.binDir, 0755); err != nil {
			return fmt.Errorf("release installation: %w", err)
		}
		if err := i.lockDirectory(); err != nil {
			return fmt.Errorf("release installation: %w", err)
		}
		if err := i.requireEmpty(); err != nil {
			return fmt.Errorf("release installation: %w", err)
		}
	}
	checkpoint, err := i.prepare(edition, release, dir, offline)
	if err != nil {
		return fmt.Errorf("binary install: %w", err)
	}
	return i.finish(ctx, checkpoint)
}

func (i *releaseInstallation) path() string {
	return filepath.Join(i.binDir, pendingReleaseDir)
}

func (i *releaseInstallation) lockDirectory() error {
	f, err := os.Open(i.binDir)
	if err != nil {
		return err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return errors.New("another release installation is in progress")
		}
		return err
	}
	i.lockFile = f
	return nil
}

func (i *releaseInstallation) requireEmpty() error {
	for _, entry := range []string{"meow", "meow-panel", pendingReleaseDir} {
		if _, err := os.Lstat(filepath.Join(i.binDir, entry)); err == nil {
			return errors.New("the installation changed during the release check; run meow update again")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (i *releaseInstallation) readCheckpoint() (*pendingRelease, error) {
	if st, err := os.Lstat(i.path()); os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	} else if owner, ok := st.Sys().(*syscall.Stat_t); !st.IsDir() || st.Mode().Perm()&0077 != 0 ||
		!ok || int(owner.Uid) != os.Geteuid() {
		return nil, fmt.Errorf("invalid release checkpoint directory %s", i.path())
	}
	body, err := os.ReadFile(filepath.Join(i.path(), pendingReleaseFile))
	if os.IsNotExist(err) {
		if _, statErr := os.Lstat(i.path()); os.IsNotExist(statErr) {
			return nil, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var r pendingRelease
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("reading release checkpoint: %w", err)
	}
	validSum := func(sum string) bool {
		b, err := hex.DecodeString(sum)
		return err == nil && len(b) == 32
	}
	if (r.Edition != EditionCLI && r.Edition != EditionFull) || !validReleaseName(r.Asset) || !validSum(r.SHA256) {
		return nil, errors.New("invalid release checkpoint")
	}
	for _, name := range editionBinaries(r.Edition) {
		if !validSum(r.Binaries[name]) {
			return nil, fmt.Errorf("invalid release checkpoint checksum for %s", name)
		}
	}
	return &r, nil
}

// prepare publishes the complete checkpoint before touching installed binaries.
func (i *releaseInstallation) prepare(edition string, release checkedRelease, dir string, offline bool) (pendingRelease, error) {
	pending := pendingRelease{
		Edition: edition, Asset: release.asset, SHA256: release.sha256,
		Binaries: map[string]string{}, Offline: offline,
	}
	temp, err := os.MkdirTemp(i.binDir, pendingReleaseDir+".prepare-")
	if err != nil {
		return pending, err
	}
	defer os.RemoveAll(temp)
	bins := editionBinaries(edition)
	if err := installBinaries(dir, temp, bins); err != nil {
		return pending, err
	}
	for _, name := range bins {
		sum, err := fileSum(filepath.Join(temp, name), "sha256")
		if err != nil {
			return pending, err
		}
		pending.Binaries[name] = sum
	}
	if err := writeCheckpoint(temp, pending); err != nil {
		return pending, err
	}
	if err := os.Rename(temp, i.path()); err != nil {
		return pending, err
	}
	syncReleaseDirectory(i.binDir)
	return pending, nil
}

func writeCheckpoint(dir string, pending pendingRelease) error {
	body, err := json.Marshal(pending)
	if err != nil {
		return err
	}
	return sys.WriteFileWith(filepath.Join(dir, pendingReleaseFile), body, 0600, sys.WriteOptions{SyncDir: true})
}

func (i *releaseInstallation) finish(ctx context.Context, pending pendingRelease) error {
	replace, err := i.binariesToReplace(ctx, pending)
	if err != nil {
		return fmt.Errorf("binary install: %w (run meow update to retry)", err)
	}
	if i.managesHostState() && !pending.StateBackup {
		if err := statecutover.Prepare(ctx, i.root, i.unitDir, i.runner); err != nil {
			return fmt.Errorf("prepare shared state: %w (run meow update to retry)", err)
		}
		path, err := hostdb.Snapshot(ctx, i.root, hostdb.PreUpdate)
		if err != nil {
			return fmt.Errorf("pre-update state backup: %w (run meow update to retry)", err)
		}
		i.out.Info("State backup saved to %s", path)
		pending.StateBackup = true
		if err := writeCheckpoint(i.path(), pending); err != nil {
			return fmt.Errorf("record pre-update backup: %w", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(replace) != 0 {
		i.out.Info("Installing binaries")
		if err := installBinaries(i.path(), i.binDir, replace); err != nil {
			return fmt.Errorf("binary install: %w (run meow update to retry)", err)
		}
	}
	syncReleaseDirectory(i.binDir)
	i.out.Info("Finalizing server update")
	if err := i.finalize(ctx, pending); err != nil {
		return fmt.Errorf("server finalization: %w (run meow update to retry)", err)
	}

	// Hide the checkpoint atomically before deleting its contents. A process
	// interrupted during cleanup cannot leave behind an unreadable checkpoint.
	done, err := os.MkdirTemp(i.binDir, pendingReleaseDir+".complete-")
	if err != nil {
		return fmt.Errorf("recording completed release: %w", err)
	}
	defer os.RemoveAll(done)
	if err := os.Rename(i.path(), filepath.Join(done, pendingReleaseDir)); err != nil {
		return fmt.Errorf("recording completed release: %w", err)
	}
	syncReleaseDirectory(i.binDir)
	i.out.OK("meow-lemp updated. Existing sites keep their current vhosts; new sites use the new templates.")
	return nil
}

func (i *releaseInstallation) binariesToReplace(ctx context.Context, pending pendingRelease) ([]string, error) {
	var replace []string
	for _, name := range editionBinaries(pending.Edition) {
		want := pending.Binaries[name]
		if releaseBinaryMatches(filepath.Join(i.binDir, name), want) {
			continue
		}
		if !releaseBinaryMatches(filepath.Join(i.path(), name), want) {
			return nil, fmt.Errorf("staged binary %s does not match the checked release", name)
		}
		replace = append(replace, name)
	}
	return replace, ctx.Err()
}

func releaseBinaryMatches(path, want string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0755 {
		return false
	}
	sum, err := fileSum(path, "sha256")
	return err == nil && strings.EqualFold(sum, want)
}

func (i *releaseInstallation) managesHostState() bool {
	return i.binDir == sys.NewRoot(i.root).Path("usr/local/bin")
}

// An older updater may have installed this release before shared state
// existed. Let the verified release complete the cutover even on a match.
func (i *releaseInstallation) needsHostState() (bool, error) {
	if !i.managesHostState() {
		return false, nil
	}
	if _, err := os.Lstat(rootPath(i.root, hostdb.Path)); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if (state.Store{Root: i.root}).Get("installed") != "" {
		return true, nil
	}
	return hostdb.HasLegacy(i.root)
}

func (i *releaseInstallation) finalize(ctx context.Context, pending pendingRelease) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if i.managesHostState() && pending.Edition == EditionFull {
		unitDir := i.unitDir
		if unitDir == "" {
			unitDir = sys.NewRoot(i.root).Path("etc/systemd/system")
		}
		_, legacyErr := os.Stat(rootPath(i.root, "/opt/meow-lemp/panel/meow-panel"))
		if panelUnitsExist(unitDir) || legacyErr == nil {
			if err := hostdb.ConfigurePanel(ctx, i.root, unitDir, filepath.Join(i.binDir, "meow-panel"), i.runner); err != nil {
				return err
			}
		}
	}
	if _, err := MigrateServer(ctx, MigrateOptions{
		Root: i.root, BinDir: i.binDir, UnitDir: i.unitDir,
		Edition: pending.Edition, Runner: i.runner, UI: i.out,
	}); err != nil {
		return err
	}
	if i.managesHostState() {
		if err := hostdb.InstallSchedule(ctx, i.root, i.runner); err != nil {
			return err
		}
		if _, err := os.Stat((state.Store{Root: i.root}).File()); err == nil && !pending.Offline {
			if err := packages.InstallSchedule(ctx, i.root, i.runner); err != nil {
				i.out.Warn("Could not schedule LEMP package checks: %v", err)
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := i.checksumPath
	if path == "" {
		path = filepath.Join(i.binDir, "."+pending.Asset+".sha256")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	return sys.WriteFileWith(path, []byte(strings.ToLower(pending.SHA256)+"  "+pending.Asset+"\n"), 0644, sys.WriteOptions{SyncDir: true})
}

func syncReleaseDirectory(path string) {
	if dir, err := os.Open(path); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
}
