package update

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type fakeRunner struct {
	calls   []string
	outputs map[string]sys.Result
	errs    map[string]error
}

func (f *fakeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	key := c.String()
	f.calls = append(f.calls, key)
	if err, ok := f.errs[key]; ok {
		return f.outputs[key], err
	}
	return f.outputs[key], nil
}

func newMigrateTestUI() (*ui.UI, *bytes.Buffer, *bytes.Buffer) {
	var out, errBuf bytes.Buffer
	return ui.New(ui.Options{Out: &out, Err: &errBuf}), &out, &errBuf
}

func TestInstallBinarySymlinkSwapNoLoop(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "usr/local/bin")
	legacyDir := filepath.Join(root, "opt/meow-lemp")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}

	legacyMeow := filepath.Join(legacyDir, "meow")
	if err := os.WriteFile(legacyMeow, []byte("bash-meow"), 0o755); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(binDir, "meow")
	if err := os.Symlink(legacyMeow, dst); err != nil {
		t.Fatal(err)
	}

	src := filepath.Join(root, "new-meow")
	if err := os.WriteFile(src, []byte("go-meow"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := InstallBinary(src, dst); err != nil {
		t.Fatalf("InstallBinary: %v", err)
	}

	info, err := os.Lstat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("%s is still a symlink after InstallBinary", dst)
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "go-meow" {
		t.Fatalf("dst = %q, want go-meow", got)
	}
	legacyGot, _ := os.ReadFile(legacyMeow)
	if string(legacyGot) != "bash-meow" {
		t.Fatalf("legacy target was modified through symlink: %q", legacyGot)
	}

	// Creating a bridge symlink back to dst must not loop.
	if err := os.Remove(legacyMeow); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dst, legacyMeow); err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(legacyMeow)
	if err != nil || target != dst {
		t.Fatalf("bridge symlink target = %q (%v), want %q", target, err, dst)
	}
	resolved, err := os.ReadFile(legacyMeow)
	if err != nil || string(resolved) != "go-meow" {
		t.Fatalf("reading through bridge symlink failed: %q (%v)", resolved, err)
	}
}

func TestMigrateServerFullPanelRelocation(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	binDir := filepath.Join(root, "usr/local/bin")
	legacyDir := filepath.Join(root, "opt/meow-lemp")
	unitDir := filepath.Join(root, "etc/systemd/system")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacyDir, "panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "panel/meow-panel"), []byte("old-panel -meow-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Full edition already installed the new core-integrated meow-panel.
	panelBin := filepath.Join(binDir, "meow-panel")
	if err := os.WriteFile(panelBin, []byte("new-panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "meow"), []byte("go-meow"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Sentinel files that must remain untouched.
	envFile := filepath.Join(root, "etc/lemp/env.json")
	vhostFile := filepath.Join(root, "etc/nginx/sites-available/example.com")
	for _, p := range []string{envFile, vhostFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("keep-"+filepath.Base(p)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	fr := &fakeRunner{
		outputs: map[string]sys.Result{
			panelBin + " helper -h": {Stderr: []byte("usage: meow-panel helper [-socket path] [-env file]")},
		},
	}
	u, out, _ := newMigrateTestUI()

	res, err := MigrateServer(ctx, MigrateOptions{
		Root:    root,
		Edition: EditionFull,
		Runner:  fr,
		UI:      u,
	})
	if err != nil {
		t.Fatalf("MigrateServer: %v", err)
	}
	if res.PanelRelocated {
		t.Fatalf("expected PanelRelocated=false when new panel already at %s", panelBin)
	}
	if !res.UnitsRendered || !res.LegacyDirRemoved || res.BridgeSymlinked {
		t.Fatalf("unexpected MigrateResult: %+v", res)
	}

	// New panel binary must not be overwritten by old one.
	gotPanel, _ := os.ReadFile(panelBin)
	if string(gotPanel) != "new-panel" {
		t.Fatalf("panel binary was overwritten: %q", gotPanel)
	}
	// Legacy dir must be completely removed.
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed", legacyDir)
	}

	// Units must be re-rendered with BIN=panelBin.
	for _, unit := range []string{"meow-panel.service", "meow-helper.service"} {
		b, err := os.ReadFile(filepath.Join(unitDir, unit))
		if err != nil {
			t.Fatalf("read %s: %v", unit, err)
		}
		if strings.Contains(string(b), "@BIN@") || !strings.Contains(string(b), "ExecStart="+panelBin) {
			t.Fatalf("%s content unexpected:\n%s", unit, string(b))
		}
	}

	// systemctl daemon-reload and restart must be called.
	joined := strings.Join(fr.calls, "\n")
	if !strings.Contains(joined, "systemctl daemon-reload") ||
		!strings.Contains(joined, "systemctl restart meow-helper meow-panel") {
		t.Fatalf("missing systemctl calls: %v", fr.calls)
	}
	if out.Len() == 0 {
		t.Fatal("expected migration output describing what changed")
	}

	// Sentinel files untouched.
	if b, _ := os.ReadFile(envFile); string(b) != "keep-env.json" {
		t.Fatalf("env.json modified: %q", b)
	}
	if b, _ := os.ReadFile(vhostFile); string(b) != "keep-example.com" {
		t.Fatalf("vhost modified: %q", b)
	}
}

func TestMigrateServerCLIPanelRelocationAndBridge(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	binDir := filepath.Join(root, "usr/local/bin")
	legacyDir := filepath.Join(root, "opt/meow-lemp")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(legacyDir, "panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "lib.sh"), []byte("# legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "panel/meow-panel"), []byte("old-panel -meow-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	meowBin := filepath.Join(binDir, "meow")
	if err := os.WriteFile(meowBin, []byte("go-meow"), 0o755); err != nil {
		t.Fatal(err)
	}
	panelBin := filepath.Join(binDir, "meow-panel")

	fr := &fakeRunner{
		outputs: map[string]sys.Result{
			panelBin + " helper -h": {
				Stderr: []byte("usage: meow-panel helper [-meow-bin path]"),
			},
		},
	}
	u, _, _ := newMigrateTestUI()

	res, err := MigrateServer(ctx, MigrateOptions{
		Root:    root,
		Edition: EditionCLI,
		Runner:  fr,
		UI:      u,
	})
	if err != nil {
		t.Fatalf("MigrateServer: %v", err)
	}
	if !res.PanelRelocated || !res.UnitsRendered || !res.LegacyDirRemoved || !res.BridgeSymlinked {
		t.Fatalf("unexpected MigrateResult: %+v", res)
	}

	gotPanel, err := os.ReadFile(panelBin)
	if err != nil || string(gotPanel) != "old-panel -meow-bin" {
		t.Fatalf("relocated panel = %q (%v)", gotPanel, err)
	}

	// Bridge symlink must exist and lib.sh must be gone.
	if _, err := os.Stat(filepath.Join(legacyDir, "lib.sh")); !os.IsNotExist(err) {
		t.Fatal("expected legacy lib.sh to be removed")
	}
	bridge := filepath.Join(legacyDir, "meow")
	target, err := os.Readlink(bridge)
	if err != nil || target != meowBin {
		t.Fatalf("bridge symlink = %q (%v), want %q", target, err, meowBin)
	}

	// Subsequent run while old panel is still installed keeps bridge untouched.
	res2, err := MigrateServer(ctx, MigrateOptions{Root: root, Runner: fr, UI: u})
	if err != nil {
		t.Fatalf("second MigrateServer: %v", err)
	}
	if res2.LegacyDirRemoved || res2.BridgeSymlinked {
		t.Fatalf("expected bridge-only dir to stay untouched while old panel present: %+v", res2)
	}
	if _, err := os.Lstat(bridge); err != nil {
		t.Fatalf("bridge symlink disappeared: %v", err)
	}

	// After meow panel install replaces meow-panel with new binary, bridge is removed.
	if err := os.WriteFile(panelBin, []byte("new-core-panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	fr.outputs[panelBin+" helper -h"] = sys.Result{Stderr: []byte("usage: meow-panel helper [-socket path]")}
	res3, err := MigrateServer(ctx, MigrateOptions{Root: root, Runner: fr, UI: u})
	if err != nil {
		t.Fatalf("third MigrateServer: %v", err)
	}
	if !res3.LegacyDirRemoved {
		t.Fatalf("expected bridge dir to be removed after panel upgrade: %+v", res3)
	}
	if _, err := os.Stat(legacyDir); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be removed after panel upgrade", legacyDir)
	}
}

func TestMigrateCredentialsConditional(t *testing.T) {
	ctx := context.Background()

	t.Run("no panel installed converts and removes plaintext", func(t *testing.T) {
		root := t.TempDir()
		plain := filepath.Join(root, "root/.meow-lemp/credentials")
		if err := os.MkdirAll(filepath.Dir(plain), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plain, []byte("# comment\ndb_pass=secret123\npma_pass=abc=def\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		u, out, _ := newMigrateTestUI()
		res, err := MigrateServer(ctx, MigrateOptions{Root: root, UI: u})
		if err != nil {
			t.Fatalf("MigrateServer: %v", err)
		}
		if !res.CredentialsMigrated || res.CredentialsDeferred {
			t.Fatalf("unexpected MigrateResult: %+v", res)
		}
		if _, err := os.Stat(plain); !os.IsNotExist(err) {
			t.Fatalf("expected plaintext %s to be removed", plain)
		}
		store := &secrets.Store{
			Path:   filepath.Join(root, "root/.meow-lemp/credentials.enc"),
			Sealer: &secrets.Sealer{Path: filepath.Join(root, "etc/meow-lemp/credentials.key")},
		}
		if got, ok, err := store.Get("db_pass"); err != nil || !ok || got != "secret123" {
			t.Fatalf("db_pass = %q (%v, %v)", got, ok, err)
		}
		if got, ok, err := store.Get("pma_pass"); err != nil || !ok || got != "abc=def" {
			t.Fatalf("pma_pass = %q (%v, %v)", got, ok, err)
		}
		if !strings.Contains(out.String(), "Encrypted") {
			t.Fatalf("expected change summary, got %q", out.String())
		}
	})

	t.Run("old panel installed defers conversion", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "usr/local/bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		panelBin := filepath.Join(binDir, "meow-panel")
		if err := os.WriteFile(panelBin, []byte("old"), 0o755); err != nil {
			t.Fatal(err)
		}
		plain := filepath.Join(root, "root/.meow-lemp/credentials")
		if err := os.MkdirAll(filepath.Dir(plain), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plain, []byte("db_pass=keepme\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		fr := &fakeRunner{
			outputs: map[string]sys.Result{
				panelBin + " helper -h": {Stderr: []byte("  -meow-bin string\n\tpath to meow")},
			},
		}
		u, _, _ := newMigrateTestUI()
		res, err := MigrateServer(ctx, MigrateOptions{Root: root, Runner: fr, UI: u})
		if err != nil {
			t.Fatalf("MigrateServer: %v", err)
		}
		if res.CredentialsMigrated || !res.CredentialsDeferred {
			t.Fatalf("unexpected MigrateResult: %+v", res)
		}
		if b, err := os.ReadFile(plain); err != nil || string(b) != "db_pass=keepme\n" {
			t.Fatalf("plaintext credentials should remain untouched: %q (%v)", b, err)
		}
		if _, err := os.Stat(filepath.Join(root, "root/.meow-lemp/credentials.enc")); !os.IsNotExist(err) {
			t.Fatal("credentials.enc should not be created while old panel is installed")
		}

		// Now replace with new core-integrated panel and run again.
		fr.outputs[panelBin+" helper -h"] = sys.Result{Stderr: []byte("  -socket string\n\tunix socket")}
		res2, err := MigrateServer(ctx, MigrateOptions{Root: root, Runner: fr, UI: u})
		if err != nil {
			t.Fatalf("MigrateServer after panel upgrade: %v", err)
		}
		if !res2.CredentialsMigrated || res2.CredentialsDeferred {
			t.Fatalf("expected migration after panel upgrade: %+v", res2)
		}
		if _, err := os.Stat(plain); !os.IsNotExist(err) {
			t.Fatal("expected plaintext to be removed after panel upgrade")
		}
	})

	t.Run("round-trip verification failure preserves plaintext", func(t *testing.T) {
		root := t.TempDir()
		plain := filepath.Join(root, "root/.meow-lemp/credentials")
		if err := os.MkdirAll(filepath.Dir(plain), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(plain, []byte("db_pass=secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Point key path at a directory so sealing/saving fails.
		badKeyDir := filepath.Join(root, "etc/meow-lemp/credentials.key")
		if err := os.MkdirAll(badKeyDir, 0o700); err != nil {
			t.Fatal(err)
		}

		u, _, _ := newMigrateTestUI()
		_, err := MigrateServer(ctx, MigrateOptions{Root: root, UI: u})
		if err == nil {
			t.Fatal("expected error when key path is a directory")
		}
		if b, rerr := os.ReadFile(plain); rerr != nil || string(b) != "db_pass=secret\n" {
			t.Fatalf("plaintext must be preserved on failure: %q (%v)", b, rerr)
		}
	})
}

// lockProbeRunner records, at each nginx reload, whether a fresh ctx finds
// root's configuration lock busy.
type lockProbeRunner struct {
	root       string
	reloads    int
	heldReload bool
}

func (r *lockProbeRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	if c.String() == "systemctl reload nginx" {
		r.reloads++
		_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(r.root), hostlock.Options{})
		if err == nil {
			release()
		}
		r.heldReload = errors.Is(err, hostlock.ErrBusy)
	}
	return sys.Result{}, nil
}

func TestMigrateServerWritesDefaultVhostUnderConfigLock(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"etc/meow-lemp", "etc/nginx/conf.d"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "etc/meow-lemp/state"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	vhost := nginx.At(root).DefaultVhost()
	runner := &lockProbeRunner{root: root}
	u, _, _ := newMigrateTestUI()

	_, release, err := hostlock.Acquire(hostlock.WithOp(context.Background(), "meow site add other.com"), hostlock.Config(root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := MigrateServer(ctx, MigrateOptions{Root: root, Runner: runner, UI: u}); !errors.Is(err, hostlock.ErrBusy) {
		t.Fatalf("MigrateServer while the config lock is held = %v, want busy", err)
	}
	if _, err := os.Stat(vhost); !os.IsNotExist(err) {
		t.Fatalf("default vhost written while another holder had the config lock (stat: %v)", err)
	}
	if runner.reloads != 0 {
		t.Fatalf("nginx reloaded %d times while another holder had the config lock", runner.reloads)
	}
	release()

	// meow update finalizes holding the install lock, which ranks below.
	installCtx, releaseInstall, err := state.Store{Root: root}.LockInstallResume(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer releaseInstall()
	if _, err := MigrateServer(installCtx, MigrateOptions{Root: root, Runner: runner, UI: u}); err != nil {
		t.Fatalf("MigrateServer: %v", err)
	}
	if _, err := os.Stat(vhost); err != nil {
		t.Fatalf("default vhost not written: %v", err)
	}
	if runner.reloads != 1 || !runner.heldReload {
		t.Fatalf("reloads = %d, held at reload = %v; want one reload under the config lock", runner.reloads, runner.heldReload)
	}
}

// A release is finalized by the binary being replaced, so its units come from
// the old binary's templates. The new binary must notice and re-render them,
// and leave current units (and their running services) alone.
func TestMigrateServerRendersStaleUnitsWithoutEdition(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	binDir := filepath.Join(root, "usr/local/bin")
	unitDir := filepath.Join(root, "etc/systemd/system")
	for _, d := range []string{binDir, unitDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	panelBin := filepath.Join(binDir, "meow-panel")
	if err := os.WriteFile(panelBin, []byte("panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "meow"), []byte("meow"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, unit := range []string{"meow-panel.service", "meow-helper.service"} {
		if err := os.WriteFile(filepath.Join(unitDir, unit), []byte("[Service]\nExecStart="+panelBin+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func() (MigrateResult, *fakeRunner) {
		fr := &fakeRunner{outputs: map[string]sys.Result{
			panelBin + " helper -h": {Stderr: []byte("usage: meow-panel helper")},
		}}
		u, _, _ := newMigrateTestUI()
		res, err := MigrateServer(ctx, MigrateOptions{Root: root, Runner: fr, UI: u})
		if err != nil {
			t.Fatalf("MigrateServer: %v", err)
		}
		return res, fr
	}

	res, fr := run()
	if !res.UnitsRendered || !strings.Contains(strings.Join(fr.calls, "\n"), "systemctl restart meow-helper meow-panel") {
		t.Fatalf("stale units were not re-rendered and restarted: %+v %v", res, fr.calls)
	}
	b, _ := os.ReadFile(filepath.Join(unitDir, "meow-helper.service"))
	if !strings.Contains(string(b), "/etc/mysql/mysql.conf.d") {
		t.Fatalf("helper unit lacks the database config directories:\n%s", b)
	}

	res, fr = run()
	if res.UnitsRendered || strings.Contains(strings.Join(fr.calls, "\n"), "systemctl") {
		t.Fatalf("current units must not be rewritten or restarted: %+v %v", res, fr.calls)
	}
}
