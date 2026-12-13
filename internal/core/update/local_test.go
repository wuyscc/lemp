package update

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/hostdb"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type noHTTP struct{ t *testing.T }

func (n noHTTP) Do(*http.Request) (*http.Response, error) {
	n.t.Fatal("local update tried to use HTTP")
	return nil, nil
}

func localTestBinary(t *testing.T, module, arch, name string) []byte {
	t.Helper()
	dir := filepath.Join(module, "cmd", name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(module, name+"-"+arch)
	cmd := exec.Command("go", "build", "-trimpath", "-o", out, "./cmd/"+name)
	cmd.Dir = module
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOWORK=off", "GOPROXY=off")
	if result, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, result)
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestLocalReleaseValidationAndResume(t *testing.T) {
	module := t.TempDir()
	if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module meow\n\ngo 1.24\n"), 0600); err != nil {
		t.Fatal(err)
	}
	meow := localTestBinary(t, module, "amd64", "meow")
	panel := localTestBinary(t, module, "amd64", "meow-panel")
	for _, edition := range []string{EditionCLI, EditionFull} {
		t.Run(edition, func(t *testing.T) {
			root, transfer := t.TempDir(), t.TempDir()
			bin := filepath.Join(root, "usr/local/bin")
			if err := os.MkdirAll(bin, 0755); err != nil {
				t.Fatal(err)
			}
			binaries := []tarEntry{{name: "meow", body: meow}}
			if edition == EditionFull {
				binaries = append(binaries, tarEntry{name: "meow-panel", body: panel})
			}
			for _, binary := range binaries {
				if err := os.WriteFile(filepath.Join(bin, binary.name), []byte("old"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			ctx := context.Background()
			asset, _ := AssetName(edition, "amd64")
			archive := filepath.Join(transfer, asset)
			sidecar := filepath.Join(transfer, "release.sha256")
			data, digest := buildTarGz(t, binaries)
			if err := os.WriteFile(archive, data, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(sidecar, []byte(digest+"  "+asset+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			out, transcript, _ := newTestUI()
			failFinalize := true
			up := Updater{
				Root: root, BinDir: bin, Arch: "amd64", File: archive, ChecksumFile: sidecar, HTTP: noHTTP{t},
				UI: out, Prompter: &ui.Prompter{Getenv: func(key string) string {
					if key == "MEOW_YES" {
						return "1"
					}
					return ""
				}},
				Runner: sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
					if failFinalize && strings.Contains(cmd.String(), hostdb.BackupTimer) {
						return sys.Result{}, errors.New("simulated interruption")
					}
					return sys.Result{}, nil
				}),
			}
			if err := up.Run(ctx, true); err != nil || !strings.Contains(transcript.String(), "Update available") {
				t.Fatalf("check: %v, %s", err, transcript)
			}
			up.DryRun = true
			if err := up.Run(ctx, false); err != nil || !strings.Contains(transcript.String(), "would install verified local release") {
				t.Fatalf("preview: %v, %s", err, transcript)
			}
			up.DryRun = false
			if _, err := os.Stat(filepath.Join(root, hostdb.Path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("check or dry run touched host state: %v", err)
			}

			// Prevent the required backup, then retry using only the staged release.
			base := filepath.Join(root, hostdb.BackupDir)
			if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(base, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := up.Run(ctx, false); err == nil || !strings.Contains(err.Error(), "pre-update state backup") {
				t.Fatalf("update with broken backup: %v", err)
			}
			for _, binary := range binaries {
				if body, err := os.ReadFile(filepath.Join(bin, binary.name)); err != nil || string(body) != "old" {
					t.Fatalf("%s replaced after backup failure: %v", binary.name, err)
				}
			}
			// A read-only local run does not read the staged checkpoint, so it
			// reports the archive instead of resuming (which would hit the
			// blocked backup).
			from := transcript.Len()
			if err := up.Run(ctx, true); err != nil || !strings.Contains(transcript.String()[from:], "Run 'meow update --file' with this archive") {
				t.Fatalf("check with a staged release: %v, %s", err, transcript)
			}
			from = transcript.Len()
			up.DryRun = true
			if err := up.Run(ctx, false); err != nil || !strings.Contains(transcript.String()[from:], "would install verified local release") {
				t.Fatalf("dry run with a staged release: %v, %s", err, transcript)
			}
			up.DryRun = false
			if err := os.Remove(base); err != nil {
				t.Fatal(err)
			}
			if edition == EditionFull {
				// The checkpoint still identifies the full release even if a
				// companion binary is missing when the operator retries it.
				if err := os.Remove(filepath.Join(bin, "meow-panel")); err != nil {
					t.Fatal(err)
				}
				if err := up.Run(ctx, false); err == nil || !strings.Contains(err.Error(), "simulated interruption") {
					t.Fatalf("retry full archive with missing panel binary: %v", err)
				}
			}
			if err := os.Remove(archive); err != nil {
				t.Fatal(err)
			}
			up.File, up.ChecksumFile = "", ""
			if err := up.Run(ctx, false); err == nil || !strings.Contains(err.Error(), "simulated interruption") {
				t.Fatalf("interrupted update: %v", err)
			}
			failFinalize = false
			if err := up.Run(ctx, false); err != nil {
				t.Fatal(err)
			}
			for _, binary := range binaries {
				if body, err := os.ReadFile(filepath.Join(bin, binary.name)); err != nil || string(body) != string(binary.body) {
					t.Fatalf("wrong installed %s: %v", binary.name, err)
				}
			}
			if got := up.localChecksum(bin, asset); got != digest {
				t.Fatalf("installed archive digest %q, want %q", got, digest)
			}
			snapshots, err := filepath.Glob(filepath.Join(base, "pre-update-*"))
			if err != nil || len(snapshots) != 1 {
				t.Fatalf("expected one backup across retry, got %v, %v", snapshots, err)
			}
		})
	}

	t.Run("cutover with already installed binaries", func(t *testing.T) {
		root := t.TempDir()
		bin := filepath.Join(root, "usr/local/bin")
		legacy := filepath.Join(root, hostdb.LegacyOwned)
		for _, dir := range []string{bin, filepath.Dir(legacy)} {
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(bin, "meow"), meow, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacy, []byte(`{"dbs":["shop"],"users":[]}`), 0600); err != nil {
			t.Fatal(err)
		}
		asset, _ := AssetName(EditionCLI, "amd64")
		archive := filepath.Join(t.TempDir(), asset)
		data, digest := buildTarGz(t, []tarEntry{{name: "meow", body: meow}})
		if err := os.WriteFile(archive, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archive+".sha256", []byte(digest+"  "+asset+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		out, transcript, _ := newTestUI()
		up := Updater{
			Root: root, BinDir: bin, Arch: "amd64", File: archive, HTTP: noHTTP{t}, UI: out,
			Prompter: &ui.Prompter{Getenv: func(key string) string {
				if key == "MEOW_YES" {
					return "1"
				}
				return ""
			}},
			Runner: sys.RunnerFunc(func(context.Context, sys.Cmd) (sys.Result, error) { return sys.Result{}, nil }),
		}
		if err := up.Run(context.Background(), true); err != nil || !strings.Contains(transcript.String(), "Shared state setup is pending") {
			t.Fatalf("check: %v, %s", err, transcript)
		}
		if err := up.Run(context.Background(), false); err != nil {
			t.Fatal(err)
		}
		db, err := hostdb.Open(filepath.Join(root, hostdb.Path), true)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var managed string
		if err := db.QueryRow("SELECT name FROM owned_resources").Scan(&managed); err != nil || managed != "shop" {
			t.Fatalf("legacy database ownership = %q, %v", managed, err)
		}
	})

	arm := localTestBinary(t, module, "arm64", "meow")
	asset, _ := AssetName(EditionCLI, "amd64")
	for _, tc := range []struct {
		name, filename, sidecar, want string
		binaries                      []tarEntry
	}{
		{name: "missing checksum", binaries: []tarEntry{{name: "meow", body: meow}}, want: "read release checksum"},
		{name: "invalid checksum", sidecar: "garbage", want: "expected one SHA-256 record"},
		{name: "wrong digest", sidecar: strings.Repeat("0", 64) + "  " + asset, want: "checksum verification"},
		{name: "wrong architecture filename", filename: "meowlemp-cli-linux-arm64.tar.gz", want: "local release must be named"},
		{name: "wrong edition", filename: "meowlemp-linux-amd64.tar.gz", want: "local release must be named"},
		{name: "wrong architecture ELF", sidecar: "correct", binaries: []tarEntry{{name: "meow", body: arm}}, want: "not a Linux amd64 executable"},
		{name: "extra full edition binary", sidecar: "correct", binaries: []tarEntry{{name: "meow", body: meow}, {name: "meow-panel", body: panel}}, want: "unexpected entry"},
		{name: "duplicate binary", sidecar: "correct", binaries: []tarEntry{{name: "meow", body: meow}, {name: "meow", body: meow}}, want: "duplicate entry"},
		{name: "symlink entry", sidecar: "correct", binaries: []tarEntry{{name: "meow", typeflag: tar.TypeSymlink, linkname: "elsewhere"}}, want: "not a regular file"},
		{name: "unsafe path", sidecar: "correct", binaries: []tarEntry{{name: "../meow", body: meow}}, want: "unsafe path"},
		{name: "missing binary", sidecar: "correct", want: "meow missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			name := tc.filename
			if name == "" {
				name = asset
			}
			path := filepath.Join(root, name)
			data, sum := buildTarGz(t, tc.binaries)
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			sidecar := tc.sidecar
			if sidecar == "correct" {
				sidecar = fmt.Sprintf("%s  %s\n", sum, name)
			}
			if sidecar != "" {
				if err := os.WriteFile(path+".sha256", []byte(sidecar), 0600); err != nil {
					t.Fatal(err)
				}
			}
			up := Updater{Root: root, BinDir: filepath.Join(root, "usr/local/bin"), Arch: "amd64", File: path, HTTP: noHTTP{t}}
			if err := up.Run(context.Background(), true); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %s", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(root, hostdb.Path)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("validation touched host state: %v", err)
			}
		})
	}
}
