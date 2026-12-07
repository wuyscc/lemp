package login

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/htpasswd"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/nginx"
)

func TestCreate(t *testing.T) {
	dir := t.TempDir()
	layout := nginx.Layout{Dir: filepath.Join(dir, "nginx")}
	store := &secrets.Store{
		Path:   filepath.Join(dir, "credentials.enc"),
		Sealer: &secrets.Sealer{Path: filepath.Join(dir, "key")},
	}
	m := &Manager{Layout: layout, Store: store}

	p1, err := m.Create("pma")
	if err != nil {
		t.Fatalf("Create(pma): %v", err)
	}
	if len(p1) != 24 {
		t.Fatalf("password length = %d, want 24", len(p1))
	}

	ht := layout.Htpasswd("pma")
	raw, err := os.ReadFile(ht)
	if err != nil {
		t.Fatalf("read htpasswd: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "pma:") {
		t.Fatalf("unexpected htpasswd contents: %q", string(raw))
	}

	_, hash, _ := strings.Cut(lines[0], ":")
	parts := strings.Split(hash, "$")
	if len(parts) < 4 || parts[1] != "apr1" {
		t.Fatalf("expected apr1 hash, got %q", hash)
	}
	if want := htpasswd.Apr1(p1, parts[2]); want != hash {
		t.Fatalf("hash mismatch: Apr1 = %q, got %q", want, hash)
	}

	gotUser, ok, err := store.Get("pma_htpasswd_user")
	if err != nil || !ok || gotUser != "pma" {
		t.Fatalf("pma_htpasswd_user = (%q, %v, %v), want (pma, true, nil)", gotUser, ok, err)
	}
	gotPass, ok, err := store.Get("pma_htpasswd_password")
	if err != nil || !ok || gotPass != p1 {
		t.Fatalf("pma_htpasswd_password = (%q, %v, %v), want (%q, true, nil)", gotPass, ok, err, p1)
	}

	p2, err := m.Create("pma")
	if err != nil {
		t.Fatalf("second Create(pma): %v", err)
	}
	if p2 == p1 {
		t.Fatalf("expected second password to differ from first")
	}
	raw2, err := os.ReadFile(ht)
	if err != nil {
		t.Fatalf("read htpasswd after replace: %v", err)
	}
	lines2 := strings.Split(strings.TrimSpace(string(raw2)), "\n")
	if len(lines2) != 1 || !strings.HasPrefix(lines2[0], "pma:") {
		t.Fatalf("expected single pma line after replace, got %q", string(raw2))
	}

	if _, err := m.Create("panel"); err != nil {
		t.Fatalf("Create(panel): %v", err)
	}
	if _, err := os.Stat(layout.Htpasswd("panel")); err != nil {
		t.Fatalf("panel htpasswd missing: %v", err)
	}
	if _, err := os.Stat(layout.Htpasswd("pma")); err != nil {
		t.Fatalf("pma htpasswd missing: %v", err)
	}
}

func TestCreateWith(t *testing.T) {
	dir := t.TempDir()
	layout := nginx.Layout{Dir: filepath.Join(dir, "nginx")}
	store := &secrets.Store{
		Path:   filepath.Join(dir, "credentials.enc"),
		Sealer: &secrets.Sealer{Path: filepath.Join(dir, "key")},
	}
	m := &Manager{Layout: layout, Store: store}

	// Custom username and custom password.
	p, err := m.CreateWith("panel", "customuser", "my-secret-pw")
	if err != nil {
		t.Fatalf("CreateWith custom: %v", err)
	}
	if p != "my-secret-pw" {
		t.Fatalf("password = %q, want my-secret-pw", p)
	}
	raw, err := os.ReadFile(layout.Htpasswd("panel"))
	if err != nil {
		t.Fatalf("read htpasswd: %v", err)
	}
	line := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(line, "customuser:") {
		t.Fatalf("expected customuser entry, got %q", line)
	}
	_, hash, _ := strings.Cut(line, ":")
	parts := strings.Split(hash, "$")
	if want := htpasswd.Apr1("my-secret-pw", parts[2]); want != hash {
		t.Fatalf("hash mismatch: Apr1 = %q, got %q", want, hash)
	}
	if u, ok, err := store.Get("panel_htpasswd_user"); err != nil || !ok || u != "customuser" {
		t.Fatalf("panel_htpasswd_user = (%q, %v, %v)", u, ok, err)
	}
	if pw, ok, err := store.Get("panel_htpasswd_password"); err != nil || !ok || pw != "my-secret-pw" {
		t.Fatalf("panel_htpasswd_password = (%q, %v, %v)", pw, ok, err)
	}

	// Empty username defaults to fileKey, empty password generates 24-char password.
	p2, err := m.CreateWith("panel", "", "")
	if err != nil {
		t.Fatalf("CreateWith defaults: %v", err)
	}
	if len(p2) != 24 {
		t.Fatalf("generated password length = %d, want 24", len(p2))
	}
	if u, ok, err := store.Get("panel_htpasswd_user"); err != nil || !ok || u != "panel" {
		t.Fatalf("panel_htpasswd_user = (%q, %v, %v), want panel", u, ok, err)
	}
}
