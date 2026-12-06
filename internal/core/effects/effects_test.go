package effects

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func newFx(dry bool) (*Effects, *sys.Fake, *bytes.Buffer) {
	f, out := sys.NewFake(), &bytes.Buffer{}
	return New(ui.New(ui.Options{Out: out, Runner: f, DryRun: dry})), f, out
}

func TestWriteFileAndMkdir(t *testing.T) {
	d := t.TempDir()
	p := filepath.Join(d, "a", "b", "f")
	fx, _, _ := newFx(false)
	if err := fx.WriteFile(p, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "x" {
		t.Errorf("content %q", b)
	}
	if err := fx.MkdirAll(filepath.Join(d, "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "m")); err != nil {
		t.Error(err)
	}
}

func TestDryRunTouchesNothing(t *testing.T) {
	d := t.TempDir()
	fx, f, out := newFx(true)
	ctx := context.Background()
	if !fx.DryRun() || !fx.Skip("hello") {
		t.Fatal("dry-run not reported")
	}
	if err := fx.WriteFile(filepath.Join(d, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := fx.MkdirAll(filepath.Join(d, "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := fx.Download(ctx, "Fetching", "https://x/y", filepath.Join(d, "k")); err != nil {
		t.Fatal(err)
	}
	if err := fx.Run(ctx, "Do", sys.Cmd{Name: "true"}); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(d); len(es) != 0 {
		t.Errorf("dry-run created %v", es)
	}
	if len(f.Calls()) != 0 {
		t.Errorf("dry-run ran %v", f.Lines())
	}
	if !strings.Contains(out.String(), "[dry-run] Fetching: curl -fsSL https://x/y -o "+filepath.Join(d, "k")) {
		t.Errorf("no preview: %q", out.String())
	}
}

func TestDownload(t *testing.T) {
	d := t.TempDir()
	dest := filepath.Join(d, "sub", "key")
	fx, f, _ := newFx(false)
	if err := fx.Download(context.Background(), "Fetching", "https://x/y", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Errorf("dest missing: %v", err)
	}
	if len(f.Calls()) != 1 || f.Calls()[0].Name != "curl" {
		t.Errorf("calls %v", f.Lines())
	}
	if es, _ := os.ReadDir(filepath.Dir(dest)); len(es) != 1 {
		t.Errorf("leftovers %v", es)
	}
}
