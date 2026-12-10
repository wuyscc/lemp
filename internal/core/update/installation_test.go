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
