package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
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

type tarEntry struct {
	name     string
	body     []byte
	mode     int64
	typeflag byte
	linkname string
}

func buildTarGz(t *testing.T, entries []tarEntry) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     mode,
			Size:     int64(len(e.body)),
			Typeflag: tf,
			Linkname: e.linkname,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:])
}

func newTestUI() (*ui.UI, *bytes.Buffer, *bytes.Buffer) {
	out, errOut := &bytes.Buffer{}, &bytes.Buffer{}
	u := ui.New(ui.Options{Out: out, Err: errOut})
	return u, out, errOut
}

func TestReleaseURL(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		ref     string
		want    string
	}{
		{"default latest empty ref", "", "", DefaultBaseURL + "/latest/download"},
		{"default latest explicit", "", "latest", DefaultBaseURL + "/latest/download"},
		{"tagged ref", "", "v1.2.3", DefaultBaseURL + "/download/v1.2.3"},
		{"tagged ref trimmed", "", " /v2.0.0/ ", DefaultBaseURL + "/download/v2.0.0"},
		{"override base", "https://mirror.example.com/dl", "v1.2.3", "https://mirror.example.com/dl"},
		{"override base trailing slash", "https://mirror.example.com/dl/", "", "https://mirror.example.com/dl"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReleaseURL(tc.baseURL, tc.ref); got != tc.want {
				t.Fatalf("ReleaseURL(%q, %q) = %q, want %q", tc.baseURL, tc.ref, got, tc.want)
			}
		})
	}
}

func TestAssetName(t *testing.T) {
	cases := []struct {
		edition, arch, want string
		wantErr             bool
	}{
		{"cli", "amd64", "meowlemp-cli-linux-amd64.tar.gz", false},
		{"cli", "x86_64", "meowlemp-cli-linux-amd64.tar.gz", false},
		{"cli", "arm64", "meowlemp-cli-linux-arm64.tar.gz", false},
		{"cli", "aarch64", "meowlemp-cli-linux-arm64.tar.gz", false},
		{"full", "amd64", "meowlemp-linux-amd64.tar.gz", false},
		{"full", "aarch64", "meowlemp-linux-arm64.tar.gz", false},
		{"other", "amd64", "", true},
		{"cli", "386", "", true},
		{"cli", "", "", true},
	}
	for _, tc := range cases {
		got, err := AssetName(tc.edition, tc.arch)
		if (err != nil) != tc.wantErr {
			t.Fatalf("AssetName(%q, %q) err = %v, wantErr=%v", tc.edition, tc.arch, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("AssetName(%q, %q) = %q, want %q", tc.edition, tc.arch, got, tc.want)
		}
	}
}

func TestDetectEdition(t *testing.T) {
	dir := t.TempDir()
	if got := DetectEdition(dir); got != EditionCLI {
		t.Fatalf("empty dir: got %q, want %q", got, EditionCLI)
	}
	if err := os.Mkdir(filepath.Join(dir, "meow-panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := DetectEdition(dir); got != EditionCLI {
		t.Fatalf("directory named meow-panel: got %q, want %q", got, EditionCLI)
	}
	if err := os.Remove(filepath.Join(dir, "meow-panel")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meow-panel"), []byte("panel"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := DetectEdition(dir); got != EditionFull {
		t.Fatalf("with meow-panel binary: got %q, want %q", got, EditionFull)
	}
}

func TestCheckAndUpToDate(t *testing.T) {
	ctx := context.Background()
	tgz, sum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("new-meow")}})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meowlemp-cli-linux-amd64.tar.gz.sha256":
			_, _ = w.Write([]byte(sum + "  meowlemp-cli-linux-amd64.tar.gz\n"))
		case "/meowlemp-cli-linux-amd64.tar.gz":
			_, _ = w.Write(tgz)
		case "/releases/latest/download/meowlemp-cli-linux-amd64.tar.gz.sha256":
			http.Redirect(w, r, "/releases/download/v1.4.0/meowlemp-cli-linux-amd64.tar.gz.sha256", http.StatusFound)
		case "/releases/download/v1.4.0/meowlemp-cli-linux-amd64.tar.gz.sha256":
			http.Redirect(w, r, "/assets/checksum", http.StatusFound)
		case "/assets/checksum":
			_, _ = w.Write([]byte(sum + "  meowlemp-cli-linux-amd64.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("up to date via checksum file", func(t *testing.T) {
		binDir := t.TempDir()
		sumPath := filepath.Join(t.TempDir(), "release.sha256")
		if err := os.WriteFile(sumPath, []byte(sum+"  meowlemp-cli-linux-amd64.tar.gz\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		u, out, _ := newTestUI()
		up := &Updater{
			HTTP:           srv.Client(),
			UI:             u,
			BaseURL:        srv.URL,
			Arch:           "amd64",
			Edition:        "cli",
			BinDir:         binDir,
			CurrentVersion: "v1.4.0",
			ChecksumPath:   sumPath,
		}
		res, err := up.Check(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if res.UpdateAvailable {
			t.Fatalf("expected UpdateAvailable=false, got true (%+v)", res)
		}
		if err := up.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "meow-lemp is up to date (v1.4.0)") {
			t.Fatalf("unexpected output: %q", out.String())
		}
	})

	t.Run("up to date via redirect tag version", func(t *testing.T) {
		u, _, _ := newTestUI()
		up := &Updater{
			HTTP:           srv.Client(),
			UI:             u,
			BaseURL:        srv.URL + "/releases/latest/download",
			Arch:           "amd64",
			Edition:        "cli",
			BinDir:         t.TempDir(),
			CurrentVersion: "1.4.0",
		}
		res, err := up.Check(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if res.RemoteVersion != "v1.4.0" {
			t.Fatalf("RemoteVersion = %q, want v1.4.0", res.RemoteVersion)
		}
		if res.UpdateAvailable {
			t.Fatalf("expected UpdateAvailable=false when versions match")
		}
	})

	t.Run("unreachable server fails", func(t *testing.T) {
		closedSrv := httptest.NewServer(http.NewServeMux())
		closedSrv.Close()
		up := &Updater{
			HTTP:    closedSrv.Client(),
			BaseURL: closedSrv.URL,
			Arch:    "amd64",
			Edition: "cli",
			BinDir:  t.TempDir(),
		}
		if _, err := up.Check(ctx); err == nil {
			t.Fatal("expected error for unreachable server")
		}
	})
}

func TestCheckExplicitRefAndInstalledChecksumOnMirror(t *testing.T) {
	const asset = "meowlemp-cli-linux-amd64.tar.gz"
	sum := strings.Repeat("a", 64)
	client := &http.Client{Transport: releaseTransport(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{Request: r, Header: make(http.Header), Body: http.NoBody}
		switch r.URL.Path {
		case "/mirror/" + asset + ".sha256":
			res.StatusCode = http.StatusFound
			res.Header.Set("Location", "/project/releases/download/v4.0.0/"+asset+".sha256")
		case "/project/releases/download/v4.0.0/" + asset + ".sha256":
			res.StatusCode = http.StatusOK
			res.Body = io.NopCloser(strings.NewReader(sum))
		default:
			t.Errorf("unexpected request %s", r.URL)
			res.StatusCode = http.StatusNotFound
		}
		return res, nil
	})}
	u := Updater{
		HTTP: client, BaseURL: "https://mirror.example/mirror", Ref: "v1.0.0",
		Arch: "amd64", Edition: EditionCLI, BinDir: t.TempDir(), CurrentVersion: "v2.0.0",
	}
	got, err := u.Check(context.Background())
	if err != nil || got.RemoteVersion != u.Ref || !got.UpdateAvailable || got.ReleaseURL != u.BaseURL || got.RemoteSHA256 != sum {
		t.Fatalf("Check = %+v, %v, want explicit downgrade on mirror", got, err)
	}
	u.LocalSHA256 = strings.ToUpper(sum)
	got, err = u.Check(context.Background())
	if err != nil || got.UpdateAvailable {
		t.Fatalf("Check = %+v, %v, want matching installed checksum to take precedence", got, err)
	}
}

func TestRunCheckOnlyDryRunDecline(t *testing.T) {
	ctx := context.Background()
	tgz, sum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("new-meow")}})

	var tarDownloads int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meowlemp-cli-linux-amd64.tar.gz.sha256":
			_, _ = w.Write([]byte(sum + "  meowlemp-cli-linux-amd64.tar.gz\n"))
		case "/meowlemp-cli-linux-amd64.tar.gz":
			tarDownloads++
			_, _ = w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	makeBin := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "meow"), []byte("old-meow"), 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	t.Run("checkOnly skips download", func(t *testing.T) {
		binDir := makeBin(t)
		u, out, _ := newTestUI()
		up := &Updater{
			HTTP:    srv.Client(),
			UI:      u,
			BaseURL: srv.URL,
			Arch:    "amd64",
			Edition: "cli",
			BinDir:  binDir,
		}
		if err := up.Run(ctx, true); err != nil {
			t.Fatal(err)
		}
		if tarDownloads != 0 {
			t.Fatalf("expected 0 tarball downloads, got %d", tarDownloads)
		}
		if !strings.Contains(out.String(), "Update available") || !strings.Contains(out.String(), "meow update") {
			t.Fatalf("unexpected output: %q", out.String())
		}
		got, _ := os.ReadFile(filepath.Join(binDir, "meow"))
		if string(got) != "old-meow" {
			t.Fatalf("binary modified during --check: %q", got)
		}
	})

	t.Run("checkOnly shows version diff", func(t *testing.T) {
		binDir := makeBin(t)
		u, out, _ := newTestUI()
		up := &Updater{
			HTTP:           srv.Client(),
			UI:             u,
			BaseURL:        srv.URL,
			Ref:            "v1.2.0",
			Arch:           "amd64",
			Edition:        "cli",
			BinDir:         binDir,
			CurrentVersion: "v1.0.0",
		}
		if err := up.Run(ctx, true); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "v1.0.0 -> v1.2.0") {
			t.Fatalf("expected version diff 'v1.0.0 -> v1.2.0', got: %q", out.String())
		}
	})

	t.Run("dry run skips download and install", func(t *testing.T) {
		binDir := makeBin(t)
		u, out, _ := newTestUI()
		up := &Updater{
			HTTP:    srv.Client(),
			UI:      u,
			BaseURL: srv.URL,
			Arch:    "amd64",
			Edition: "cli",
			BinDir:  binDir,
			DryRun:  true,
		}
		if err := up.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		if tarDownloads != 0 {
			t.Fatalf("expected 0 tarball downloads, got %d", tarDownloads)
		}
		if !strings.Contains(out.String(), "[dry-run]") {
			t.Fatalf("expected [dry-run] output, got %q", out.String())
		}
		got, _ := os.ReadFile(filepath.Join(binDir, "meow"))
		if string(got) != "old-meow" {
			t.Fatalf("binary modified during dry-run: %q", got)
		}
	})

	t.Run("prompt decline cancels", func(t *testing.T) {
		binDir := makeBin(t)
		u, out, _ := newTestUI()
		p := &ui.Prompter{
			UI:     u,
			In:     strings.NewReader("n\n"),
			Getenv: func(string) string { return "" },
		}
		up := &Updater{
			HTTP:     srv.Client(),
			UI:       u,
			Prompter: p,
			BaseURL:  srv.URL,
			Arch:     "amd64",
			Edition:  "cli",
			BinDir:   binDir,
		}
		if err := up.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		if tarDownloads != 0 {
			t.Fatalf("expected 0 tarball downloads, got %d", tarDownloads)
		}
		if !strings.Contains(out.String(), "Cancelled.") {
			t.Fatalf("expected Cancelled. in output, got %q", out.String())
		}
		got, _ := os.ReadFile(filepath.Join(binDir, "meow"))
		if string(got) != "old-meow" {
			t.Fatalf("binary modified after decline: %q", got)
		}
	})
}

func TestRunInstallsCheckedReleaseAfterLatestChanges(t *testing.T) {
	const asset = "meowlemp-cli-linux-amd64.tar.gz"
	checked, checkedSum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("checked")}})
	changed, changedSum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("changed")}})
	var confirmed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest/download/" + asset + ".sha256":
			if confirmed.Load() {
				_, _ = w.Write([]byte(changedSum))
			} else {
				http.Redirect(w, r, "/releases/download/v1.2.0/"+asset+".sha256", http.StatusFound)
			}
		case "/releases/download/v1.2.0/" + asset + ".sha256":
			http.Redirect(w, r, "/asset-storage/checksum", http.StatusFound)
		case "/asset-storage/checksum":
			_, _ = w.Write([]byte(checkedSum))
		case "/releases/download/v1.2.0/" + asset:
			_, _ = w.Write(checked)
		case "/releases/latest/download/" + asset:
			_, _ = w.Write(changed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	out, _, _ := newTestUI()
	up := Updater{
		HTTP: srv.Client(), UI: out, BaseURL: srv.URL + "/releases/latest/download",
		Arch: "amd64", BinDir: filepath.Join(root, "bin"), Root: root,
		Prompter: &ui.Prompter{Getenv: func(string) string {
			confirmed.Store(true)
			return "y"
		}},
	}
	if err := up.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(up.BinDir, "meow"))
	if err != nil || string(got) != "checked" {
		t.Fatalf("installed binary = %q, %v, want checked", got, err)
	}
}

func TestRunRejectsChangedCustomReleaseAfterConfirmation(t *testing.T) {
	const asset = "meowlemp-cli-linux-amd64.tar.gz"
	_, checkedSum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("checked")}})
	changed, changedSum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("changed")}})
	var confirmed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mirror/" + asset + ".sha256":
			sum := checkedSum
			if confirmed.Load() {
				sum = changedSum
			}
			_, _ = w.Write([]byte(sum))
		case "/mirror/" + asset:
			_, _ = w.Write(changed)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	binary := filepath.Join(root, "meow")
	if err := os.WriteFile(binary, []byte("installed"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, _, _ := newTestUI()
	up := Updater{
		HTTP: srv.Client(), UI: out, BaseURL: srv.URL + "/mirror",
		Arch: "amd64", BinDir: root, Root: root, ChecksumPath: filepath.Join(root, "release.sha256"),
		Prompter: &ui.Prompter{Getenv: func(string) string {
			confirmed.Store(true)
			return "y"
		}},
	}
	var checksumErr *ReleaseChecksumError
	if err := up.Run(context.Background(), false); !errors.As(err, &checksumErr) {
		t.Fatalf("Run error = %v, want checksum error", err)
	}
	got, err := os.ReadFile(binary)
	if err != nil || string(got) != "installed" {
		t.Fatalf("installed binary = %q, %v, want installed", got, err)
	}
	if _, err := os.Stat(up.ChecksumPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("checksum state changed after rejection: %v", err)
	}
}

func TestRunKeepsCustomArchiveURLWhenOnlyChecksumRedirects(t *testing.T) {
	const asset = "meowlemp-cli-linux-amd64.tar.gz"
	tgz, sum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("checked")}})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mirror/" + asset + ".sha256":
			http.Redirect(w, r, "/releases/download/v1.2.0/"+asset+".sha256", http.StatusFound)
		case "/releases/download/v1.2.0/" + asset + ".sha256":
			_, _ = w.Write([]byte(sum))
		case "/mirror/" + asset:
			_, _ = w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	out, _, _ := newTestUI()
	up := Updater{
		HTTP: srv.Client(), UI: out, BaseURL: srv.URL + "/mirror",
		Arch: "amd64", BinDir: filepath.Join(root, "bin"), Root: root,
		Prompter: &ui.Prompter{Getenv: func(string) string { return "y" }},
	}
	if err := up.Run(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(up.BinDir, "meow"))
	if err != nil || string(got) != "checked" {
		t.Fatalf("installed binary = %q, %v, want checked", got, err)
	}
}

func TestRunInstallCLIAndFull(t *testing.T) {
	ctx := context.Background()
	cliTgz, cliSum := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("new-cli-bin"), mode: 0o644}})
	fullTgz, fullSum := buildTarGz(t, []tarEntry{
		{name: "meow", body: []byte("new-full-meow"), mode: 0o644},
		{name: "meow-panel", body: []byte("new-full-panel"), mode: 0o644},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meowlemp-cli-linux-amd64.tar.gz":
			_, _ = w.Write(cliTgz)
		case "/meowlemp-cli-linux-amd64.tar.gz.sha256":
			_, _ = w.Write([]byte(cliSum + "  meowlemp-cli-linux-amd64.tar.gz\n"))
		case "/meowlemp-linux-arm64.tar.gz":
			_, _ = w.Write(fullTgz)
		case "/meowlemp-linux-arm64.tar.gz.sha256":
			_, _ = w.Write([]byte(fullSum + "  meowlemp-linux-arm64.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Run("cli edition replaces symlink without writing through target", func(t *testing.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "bin")
		legacyDir := filepath.Join(root, "opt-meow-lemp")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(legacyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		legacyTarget := filepath.Join(legacyDir, "meow")
		if err := os.WriteFile(legacyTarget, []byte("legacy-bash"), 0o755); err != nil {
			t.Fatal(err)
		}
		meowPath := filepath.Join(binDir, "meow")
		if err := os.Symlink(legacyTarget, meowPath); err != nil {
			t.Fatal(err)
		}

		sumPath := filepath.Join(root, "state", "release.sha256")
		u, out, _ := newTestUI()
		p := &ui.Prompter{
			UI:     u,
			Getenv: func(k string) string { return map[string]string{"MEOW_YES": "1"}[k] },
		}
		up := &Updater{
			HTTP:         srv.Client(),
			UI:           u,
			Prompter:     p,
			BaseURL:      srv.URL,
			Arch:         "x86_64",
			BinDir:       binDir,
			ChecksumPath: sumPath,
		}
		if err := up.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		transcript := out.String()
		for _, stage := range []string{
			"Checking for a meow release", "Update available", "Downloading", "Downloaded 100%",
			"Verifying checksum", "Checksum verified", "Extracting binaries", "Installing binaries",
			"Finalizing server update", "meow-lemp updated",
		} {
			_, rest, found := strings.Cut(transcript, stage)
			if !found {
				t.Fatalf("missing stage %q in transcript: %s", stage, out.String())
			}
			transcript = rest
		}
		if strings.ContainsAny(out.String(), "\r\x1b") {
			t.Fatalf("redirected output contains terminal controls: %q", out.String())
		}
		info, err := os.Lstat(meowPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected %s to be a regular file after atomic rename, still a symlink", meowPath)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("mode = %o, want 0755", info.Mode().Perm())
		}
		got, _ := os.ReadFile(meowPath)
		if string(got) != "new-cli-bin" {
			t.Fatalf("meow contents = %q, want new-cli-bin", got)
		}
		legacyGot, _ := os.ReadFile(legacyTarget)
		if string(legacyGot) != "legacy-bash" {
			t.Fatalf("legacy symlink target was overwritten: %q", legacyGot)
		}
		// Subsequent Check should report up to date via ChecksumPath.
		res, err := up.Check(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if res.UpdateAvailable {
			t.Fatalf("expected UpdateAvailable=false after update")
		}
	})

	t.Run("full edition auto-detected from meow-panel", func(t *testing.T) {
		binDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(binDir, "meow"), []byte("old-meow"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "meow-panel"), []byte("old-panel"), 0o755); err != nil {
			t.Fatal(err)
		}
		u, _, _ := newTestUI()
		p := &ui.Prompter{
			UI:     u,
			Getenv: func(k string) string { return map[string]string{"MEOW_UPDATE": "y"}[k] },
		}
		up := &Updater{
			HTTP:     srv.Client(),
			UI:       u,
			Prompter: p,
			BaseURL:  srv.URL,
			Arch:     "aarch64",
			BinDir:   binDir,
		}
		if err := up.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{
			"meow":       "new-full-meow",
			"meow-panel": "new-full-panel",
		} {
			p := filepath.Join(binDir, name)
			info, err := os.Stat(p)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o755 {
				t.Fatalf("%s mode = %o, want 0755", name, info.Mode().Perm())
			}
			got, _ := os.ReadFile(p)
			if string(got) != want {
				t.Fatalf("%s contents = %q, want %q", name, got, want)
			}
		}
	})
	t.Run("tarball with root dir entry ./ succeeds", func(t *testing.T) {
		rootTgz, rootSum := buildTarGz(t, []tarEntry{
			{name: "./", typeflag: tar.TypeDir, mode: 0o755},
			{name: "./meow", body: []byte("new-root-dir-meow"), mode: 0o755},
		})
		rootSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/meowlemp-cli-linux-amd64.tar.gz":
				_, _ = w.Write(rootTgz)
			case "/meowlemp-cli-linux-amd64.tar.gz.sha256":
				_, _ = w.Write([]byte(rootSum + "  meowlemp-cli-linux-amd64.tar.gz\n"))
			default:
				http.NotFound(w, r)
			}
		}))
		defer rootSrv.Close()

		binDir := t.TempDir()
		u, _, _ := newTestUI()
		p := &ui.Prompter{
			UI:     u,
			Getenv: func(k string) string { return map[string]string{"MEOW_YES": "1"}[k] },
		}
		up := &Updater{
			HTTP:     rootSrv.Client(),
			UI:       u,
			Prompter: p,
			BaseURL:  rootSrv.URL,
			Arch:     "amd64",
			Edition:  "cli",
			BinDir:   binDir,
		}
		if err := up.Run(ctx, false); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(binDir, "meow"))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != "new-root-dir-meow" {
			t.Fatalf("meow contents = %q, want new-root-dir-meow", got)
		}
	})
}

func TestRunRejectsBadArchivesAndChecksums(t *testing.T) {
	ctx := context.Background()
	goodTgz, _ := buildTarGz(t, []tarEntry{{name: "meow", body: []byte("new-meow")}})
	symTgz, symSum := buildTarGz(t, []tarEntry{{
		name:     "meow",
		typeflag: tar.TypeSymlink,
		linkname: "/etc/passwd",
	}})
	dotFileTgz, dotFileSum := buildTarGz(t, []tarEntry{
		{name: ".", typeflag: tar.TypeReg, body: []byte("bad")},
		{name: "meow", body: []byte("new-meow")},
	})
	missingTgz, missingSum := buildTarGz(t, []tarEntry{{name: "other", body: []byte("x")}})

	cases := []struct {
		name    string
		tgz     []byte
		sum     string
		wantErr string
	}{
		{"checksum mismatch", goodTgz, strings.Repeat("0", 64), "Checksum mismatch for meowlemp-cli-linux-amd64.tar.gz - not installing."},
		{"empty checksum", goodTgz, "", "empty checksum"},
		{"symlink inside archive", symTgz, symSum, "not a regular file"},
		{"non-dir dot entry inside archive", dotFileTgz, dotFileSum, "unsafe path"},
		{"missing binary inside archive", missingTgz, missingSum, "missing or not a regular file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/meowlemp-cli-linux-amd64.tar.gz":
					_, _ = w.Write(tc.tgz)
				case "/meowlemp-cli-linux-amd64.tar.gz.sha256":
					if tc.sum != "" {
						_, _ = w.Write([]byte(tc.sum + "  meowlemp-cli-linux-amd64.tar.gz\n"))
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			binDir := t.TempDir()
			meowPath := filepath.Join(binDir, "meow")
			if err := os.WriteFile(meowPath, []byte("keep-old"), 0o755); err != nil {
				t.Fatal(err)
			}
			u, _, _ := newTestUI()
			p := &ui.Prompter{
				UI:     u,
				Getenv: func(k string) string { return map[string]string{"MEOW_YES": "1"}[k] },
			}
			up := &Updater{
				HTTP:     srv.Client(),
				UI:       u,
				Prompter: p,
				BaseURL:  srv.URL,
				Arch:     "amd64",
				Edition:  "cli",
				BinDir:   binDir,
			}
			err := up.Run(ctx, false)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Run err = %v, want substring %q", err, tc.wantErr)
			}
			got, _ := os.ReadFile(meowPath)
			if string(got) != "keep-old" {
				t.Fatalf("existing binary modified on failure: %q", got)
			}
		})
	}
}

func TestUpdaterRunFullRefreshesAndRestartsPanelUnits(t *testing.T) {
	ctx := context.Background()
	tgz, sum := buildTarGz(t, []tarEntry{
		{name: "meow", body: []byte("new-meow")},
		{name: "meow-panel", body: []byte("new-panel")},
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meowlemp-linux-amd64.tar.gz":
			_, _ = w.Write(tgz)
		case "/meowlemp-linux-amd64.tar.gz.sha256":
			_, _ = w.Write([]byte(sum + "  meowlemp-linux-amd64.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	binDir := filepath.Join(root, "usr/local/bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "meow"), []byte("old-meow"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "meow-panel"), []byte("old-panel"), 0o755); err != nil {
		t.Fatal(err)
	}

	// /opt/meow-lemp is absent, but panel systemd units exist.
	unitDir := filepath.Join(root, "etc/systemd/system")
	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "meow-panel.service"), []byte("ExecStart=/old/meow-panel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, "meow-helper.service"), []byte("ExecStart=/old/meow-panel helper\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := sys.NewFake()
	u, _, _ := newTestUI()
	p := &ui.Prompter{
		UI:     u,
		Getenv: func(k string) string { return map[string]string{"MEOW_YES": "1"}[k] },
	}
	up := &Updater{
		HTTP:     srv.Client(),
		UI:       u,
		Prompter: p,
		BaseURL:  srv.URL,
		Arch:     "amd64",
		BinDir:   binDir,
		Root:     root,
		UnitDir:  unitDir,
		Runner:   runner,
	}
	if err := up.Run(ctx, false); err != nil {
		t.Fatalf("Updater.Run failed: %v", err)
	}

	wantExec := "ExecStart=" + filepath.Join(binDir, "meow-panel")
	for _, unit := range []string{"meow-panel.service", "meow-helper.service"} {
		b, err := os.ReadFile(filepath.Join(unitDir, unit))
		if err != nil {
			t.Fatalf("read %s: %v", unit, err)
		}
		if !strings.Contains(string(b), wantExec) {
			t.Errorf("%s missing %q:\n%s", unit, wantExec, string(b))
		}
	}

	lines := strings.Join(runner.Lines(), "\n")
	for _, want := range []string{"systemctl daemon-reload", "systemctl restart meow-helper meow-panel"} {
		if !strings.Contains(lines, want) {
			t.Errorf("expected %q in runner calls:\n%s", want, lines)
		}
	}
}
