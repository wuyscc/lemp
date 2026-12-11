package update

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"meow/internal/core/hostlock"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestUpdateProtectsInstallationCreatedDuringReleaseCheck(t *testing.T) {
	const asset = "meowlemp-cli-linux-amd64.tar.gz"
	archive, sum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("checked release")}})
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	bin := filepath.Join(binDir, "meow")
	const installed = "installed by another updater"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + asset + ".sha256":
			w.Write([]byte(sum))
		case "/" + asset:
			if err := os.Mkdir(binDir, 0755); err != nil {
				t.Error(err)
				http.Error(w, "test setup failed", http.StatusInternalServerError)
				return
			}
			if err := os.WriteFile(bin, []byte(installed), 0755); err != nil {
				t.Error(err)
				http.Error(w, "test setup failed", http.StatusInternalServerError)
				return
			}
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	out, _, _ := newTestUI()
	up := Updater{
		HTTP: server.Client(), UI: out, BaseURL: server.URL, Arch: "amd64",
		Edition: EditionCLI, Root: root, BinDir: binDir,
		Prompter: &ui.Prompter{Getenv: func(string) string { return "y" }},
	}
	if err := up.Run(context.Background(), false); err == nil ||
		!strings.Contains(err.Error(), "the installation changed during the release check") {
		t.Fatalf("update result = %v, want changed installation error", err)
	}
	if got, err := os.ReadFile(bin); err != nil || string(got) != installed {
		t.Fatalf("concurrent installation = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(binDir, pendingReleaseDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected release checkpoint: %v", err)
	}
}

func TestUpdateResumesFinalizationWithAlreadyInstalledVersion(t *testing.T) {
	ctx := context.Background()
	const asset = "meowlemp-linux-amd64.tar.gz"
	archive, sum := buildTarGz(t, []tarEntry{
		{name: "meow", body: []byte("verified CLI")},
		{name: "meow-panel", body: []byte("verified panel")},
	})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/" + asset + ".sha256":
			w.Write([]byte(sum))
		case "/" + asset:
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	unitDir := filepath.Join(root, "units")
	if err := os.Mkdir(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(unitDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "meow-panel.service"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	checksumPath := filepath.Join(root, "installed.sha256")
	const restart = "systemctl restart meow-helper meow-panel"
	runner := sys.NewFake()
	runner.On(restart, sys.Result{}, errors.New("panel restart failed"))
	out, transcript, _ := newTestUI()
	first := Updater{
		HTTP: server.Client(), UI: out, BaseURL: server.URL, Ref: "v1.1.0",
		Arch: "amd64", Edition: EditionFull, CurrentVersion: "v1.0.0",
		Root: root, BinDir: binDir, UnitDir: unitDir, Runner: runner, ChecksumPath: checksumPath,
		Prompter: &ui.Prompter{Getenv: func(string) string { return "y" }},
	}
	if err := first.Run(ctx, false); err == nil || !strings.Contains(err.Error(), "server finalization") {
		t.Fatalf("initial update: %v", err)
	}
	bin := filepath.Join(binDir, "meow")
	before, err := os.Stat(bin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(checksumPath); !os.IsNotExist(err) {
		t.Fatalf("recorded checksum before completing finalization: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("expected one checksum and archive, got %d requests", requests.Load())
	}
	retry := first
	retry.CurrentVersion = "v1.1.0"
	retry.Edition = ""
	retry.Ref = "latest"
	retry.Prompter = nil
	callCount := len(runner.Lines())
	if err := retry.Run(ctx, true); err != nil || !strings.Contains(transcript.String(), "Pending release installation") {
		t.Fatalf("check-only pending update = %v, %s", err, transcript.String())
	}
	retry.DryRun = true
	if err := retry.Run(ctx, false); err != nil || !strings.Contains(transcript.String(), "[dry-run]") {
		t.Fatalf("dry-run pending update = %v, %s", err, transcript.String())
	}
	if len(runner.Lines()) != callCount {
		t.Fatal("check-only or dry-run called the runner")
	}
	retry.DryRun = false
	runner.On(restart, sys.Result{}, nil)
	if err := retry.Run(ctx, false); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("resume fetched a release again, %d requests", requests.Load())
	}
	after, err := os.Stat(bin)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("resume replaced an already-verified executable: %v", err)
	}
	if got, err := os.ReadFile(checksumPath); err != nil || string(got) != sum+"  "+asset+"\n" {
		t.Fatalf("completed checksum = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(binDir, pendingReleaseDir)); !os.IsNotExist(err) {
		t.Fatalf("completed update retained its checkpoint: %v", err)
	}
}

func TestUpdateResumesPartialBinaryReplacement(t *testing.T) {
	ctx := context.Background()
	const asset = "meowlemp-linux-amd64.tar.gz"
	archive, sum := buildTarGz(t, []tarEntry{
		{name: "meow", body: []byte("verified CLI")},
		{name: "meow-panel", body: []byte("verified panel")},
	})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/" + asset + ".sha256":
			w.Write([]byte(sum))
		case "/" + asset:
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	root, binDir := t.TempDir(), t.TempDir()
	panelBin := filepath.Join(binDir, "meow-panel")
	if err := os.Mkdir(panelBin, 0755); err != nil {
		t.Fatal(err)
	}
	out, _, _ := newTestUI()
	up := Updater{
		HTTP: server.Client(), UI: out, BaseURL: server.URL, Arch: "amd64",
		Edition: EditionFull, Root: root, BinDir: binDir,
		Prompter: &ui.Prompter{Getenv: func(string) string { return "y" }},
	}
	if err := up.Run(ctx, false); err == nil || !strings.Contains(err.Error(), "binary install") {
		t.Fatalf("initial update: %v", err)
	}
	original, err := os.Stat(filepath.Join(binDir, "meow"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(panelBin); err != nil {
		t.Fatal(err)
	}
	up.Prompter = nil
	if err := up.Run(ctx, false); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if got, err := os.ReadFile(panelBin); err != nil || string(got) != "verified panel" {
		t.Fatalf("resumed meow-panel = %q, %v", got, err)
	}
	if after, err := os.Stat(filepath.Join(binDir, "meow")); err != nil || !os.SameFile(original, after) {
		t.Fatalf("replaced already-verified meow binary: %v", err)
	}
	if requests.Load() != 2 {
		t.Fatalf("resume fetched a release again, %d requests", requests.Load())
	}
}

// An update must not replace binaries or migrate state under a running
// install; a check only reads, so it still works.
func TestUpdateFailsFastWhileAnInstallRuns(t *testing.T) {
	const asset = "meowlemp-cli-linux-amd64.tar.gz"
	_, sum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("new release")}})
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/"+asset+".sha256" {
			w.Write([]byte(sum))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	root := t.TempDir()
	binDir := filepath.Join(root, "usr/local/bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "meow"), []byte("old release"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, release, err := state.Store{Root: root}.LockInstall(hostlock.WithOp(context.Background(), "meow install"))
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	out, transcript, _ := newTestUI()
	up := Updater{
		HTTP: server.Client(), UI: out, BaseURL: server.URL, Arch: "amd64",
		Edition: EditionCLI, Root: root, BinDir: binDir, CurrentVersion: "v1.0.0",
		Prompter: &ui.Prompter{Getenv: func(string) string { return "y" }},
	}
	err = up.Run(context.Background(), false)
	if err == nil || !strings.HasPrefix(err.Error(), `an install is in progress (this process as "meow install" (pid `) ||
		!strings.HasSuffix(err.Error(), "); run meow update after it finishes") || !errors.Is(err, hostlock.ErrBusy) {
		t.Fatalf("update during an install = %v", err)
	}
	if requests.Load() != 0 {
		t.Fatalf("update fetched %d release files during an install", requests.Load())
	}
	if err := up.Run(context.Background(), true); err != nil || !strings.Contains(transcript.String(), "Update available") {
		t.Fatalf("check during an install = %v\n%s", err, transcript.String())
	}

	// Once the install finishes, the update can take the lock.
	release()
	if err := up.Run(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	ctx, inst, err := up.openReleaseInstallation(context.Background(), out, false)
	if err != nil {
		t.Fatalf("opening the installation after the install = %v", err)
	}
	if !hostlock.Held(ctx, filepath.Join(root, "etc/meow-lemp")) {
		t.Error("the update ctx does not carry the install lock")
	}
	inst.close()
	if _, again, err := (state.Store{Root: root}).LockInstall(context.Background()); err != nil {
		t.Fatalf("close kept the install lock: %v", err)
	} else {
		again()
	}
}
