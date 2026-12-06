package update

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifySum(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "payload.tar.gz")
	data := []byte("meow-lemp test payload\n")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}

	s1 := sha1.Sum(data)
	s256 := sha256.Sum256(data)
	s384 := sha512.Sum384(data)
	s512 := sha512.Sum512(data)

	for algo, want := range map[string]string{
		"sha1":   hex.EncodeToString(s1[:]),
		"sha256": hex.EncodeToString(s256[:]),
		"SHA256": strings.ToUpper(hex.EncodeToString(s256[:])),
		"sha384": hex.EncodeToString(s384[:]),
		"sha512": hex.EncodeToString(s512[:]),
	} {
		if err := VerifySum(p, algo, want); err != nil {
			t.Fatalf("VerifySum(%s) unexpected error: %v", algo, err)
		}
	}

	for _, bad := range []string{"", "deadbeef"} {
		err := VerifySum(p, "sha256", bad)
		wantErr := "Checksum mismatch for payload.tar.gz - not installing."
		if err == nil || err.Error() != wantErr {
			t.Fatalf("VerifySum(bad=%q) = %v, want %q", bad, err, wantErr)
		}
	}

	if err := VerifySum(p, "md5", "abc"); err == nil {
		t.Fatal("expected error for unsupported algorithm")
	}
	if err := VerifySum(filepath.Join(dir, "missing"), "sha256", "abc"); err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestVerifyBinaryLocalManifest(t *testing.T) {
	ctx := context.Background()
	binDir := t.TempDir()
	meowBytes := []byte("meow-binary-a\n")
	panelBytes := []byte("panel-binary-b\n")
	if err := os.WriteFile(filepath.Join(binDir, "meow"), meowBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "lemp-panel"), panelBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	mSum := sha256.Sum256(meowBytes)
	pSum := sha256.Sum256(panelBytes)
	manifest := filepath.Join(t.TempDir(), "manifest.txt")
	content := hex.EncodeToString(mSum[:]) + "  meow\n" + hex.EncodeToString(pSum[:]) + "  lemp-panel\n"
	if err := os.WriteFile(manifest, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	// Clean passes.
	u, out, _ := newTestUI()
	if err := VerifyBinary(ctx, VerifyOptions{UI: u, BinDir: binDir, ChecksumFile: manifest}); err != nil {
		t.Fatalf("clean verify failed: %v", err)
	}
	if !strings.Contains(out.String(), "meow verified") || !strings.Contains(out.String(), "lemp-panel verified") {
		t.Fatalf("unexpected clean output: %q", out.String())
	}

	// Modified detected.
	if err := os.WriteFile(filepath.Join(binDir, "meow"), append(meowBytes, 'c'), 0o755); err != nil {
		t.Fatal(err)
	}
	u, out, _ = newTestUI()
	if err := VerifyBinary(ctx, VerifyOptions{UI: u, BinDir: binDir, ChecksumFile: manifest}); err == nil {
		t.Fatal("expected modified detection error")
	}
	if !strings.Contains(out.String(), "modified meow") {
		t.Fatalf("expected 'modified meow' in output, got %q", out.String())
	}

	// Missing detected.
	if err := os.Remove(filepath.Join(binDir, "lemp-panel")); err != nil {
		t.Fatal(err)
	}
	u, out, _ = newTestUI()
	if err := VerifyBinary(ctx, VerifyOptions{UI: u, BinDir: binDir, ChecksumFile: manifest}); err == nil {
		t.Fatal("expected missing detection error")
	}
	if !strings.Contains(out.String(), "missing  lemp-panel") {
		t.Fatalf("expected 'missing  lemp-panel' in output, got %q", out.String())
	}
}

func TestVerifyBinaryLocalSums(t *testing.T) {
	ctx := context.Background()
	binDir := t.TempDir()
	meowBytes := []byte("meow-local-sum\n")
	panelBytes := []byte("panel-local-sum\n")
	if err := os.WriteFile(filepath.Join(binDir, "meow"), meowBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "lemp-panel"), panelBytes, 0o755); err != nil {
		t.Fatal(err)
	}

	mSum := sha256.Sum256(meowBytes)
	pSum := sha256.Sum256(panelBytes)
	sums := map[string]string{
		"meow":       hex.EncodeToString(mSum[:]),
		"lemp-panel": hex.EncodeToString(pSum[:]),
	}

	u, out, _ := newTestUI()
	if err := VerifyBinary(ctx, VerifyOptions{UI: u, BinDir: binDir, LocalSums: sums}); err != nil {
		t.Fatalf("LocalSums verify failed: %v", err)
	}
	if !strings.Contains(out.String(), "meow verified") || !strings.Contains(out.String(), "lemp-panel verified") {
		t.Fatalf("unexpected LocalSums output: %q", out.String())
	}

	sums["meow"] = strings.Repeat("0", 64)
	u, out, _ = newTestUI()
	if err := VerifyBinary(ctx, VerifyOptions{UI: u, BinDir: binDir, LocalSums: sums}); err == nil {
		t.Fatal("expected mismatch error from LocalSums")
	}
	if !strings.Contains(out.String(), "modified meow") {
		t.Fatalf("expected 'modified meow' in output, got %q", out.String())
	}
}

func TestVerifyBinaryPublishedRelease(t *testing.T) {
	ctx := context.Background()
	meowData := []byte("release-meow-bin")
	panelData := []byte("release-panel-bin")
	tgz, sum := buildTarGz(t, []tarEntry{
		{name: "meow", body: meowData},
		{name: "lemp-panel", body: panelData},
	})

	serveSum := sum
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/meowlemp-linux-amd64.tar.gz":
			_, _ = w.Write(tgz)
		case "/meowlemp-linux-amd64.tar.gz.sha256":
			_, _ = w.Write([]byte(serveSum + "  meowlemp-linux-amd64.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "meow"), meowData, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "lemp-panel"), panelData, 0o755); err != nil {
		t.Fatal(err)
	}

	u, out, _ := newTestUI()
	err := VerifyBinary(ctx, VerifyOptions{
		HTTP:    srv.Client(),
		UI:      u,
		BaseURL: srv.URL,
		Arch:    "amd64",
		BinDir:  binDir,
	})
	if err != nil {
		t.Fatalf("expected full verify to pass, got %v (out=%q)", err, out.String())
	}
	if !strings.Contains(out.String(), "meow verified") || !strings.Contains(out.String(), "lemp-panel verified") {
		t.Fatalf("unexpected output: %q", out.String())
	}

	// Tampered local panel binary is detected.
	if err := os.WriteFile(filepath.Join(binDir, "lemp-panel"), []byte("tampered"), 0o755); err != nil {
		t.Fatal(err)
	}
	u, out, _ = newTestUI()
	err = VerifyBinary(ctx, VerifyOptions{
		HTTP:    srv.Client(),
		UI:      u,
		BaseURL: srv.URL,
		Arch:    "amd64",
		BinDir:  binDir,
	})
	if err == nil {
		t.Fatal("expected error when lemp-panel is tampered")
	}
	if !strings.Contains(out.String(), "modified lemp-panel") {
		t.Fatalf("expected 'modified lemp-panel', got %q", out.String())
	}

	// Tampered tarball checksum from server is rejected.
	serveSum = strings.Repeat("f", 64)
	err = VerifyBinary(ctx, VerifyOptions{
		HTTP:    srv.Client(),
		UI:      u,
		BaseURL: srv.URL,
		Arch:    "amd64",
		BinDir:  binDir,
	})
	if err == nil || !strings.Contains(err.Error(), "Checksum mismatch for meowlemp-linux-amd64.tar.gz - not installing.") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
}
