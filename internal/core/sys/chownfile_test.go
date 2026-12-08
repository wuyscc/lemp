package sys

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestChownFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fake := NewFake()
	if err := ChownFile(context.Background(), fake, file, "a", "b"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fake.Lines(), []string{"chown -h a:b " + file}) {
		t.Errorf("commands = %q", fake.Lines())
	}

	hard, soft := filepath.Join(dir, "hard"), filepath.Join(dir, "soft")
	if err := os.Link(file, hard); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, soft); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{file, hard, soft, dir} {
		fake := NewFake()
		if err := ChownFile(context.Background(), fake, path, "a", "b"); err == nil || len(fake.Lines()) != 0 {
			t.Errorf("%s: err=%v ran %q", path, err, fake.Lines())
		}
	}
}
