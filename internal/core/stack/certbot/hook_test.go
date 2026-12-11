package certbot

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	testHookName = "renewal-hooks/deploy/meow-lemp-nginx.sh"
	testLock     = "/run/meow/config.lock"
)

func writeHook(t *testing.T, root, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(testHookName))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func assertHook(t *testing.T, root, want string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(testHookName))
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Fatalf("hook = %q, want %q", b, want)
	}
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("hook mode = %v, want 0755", st.Mode().Perm())
	}
}

func TestInstallReloadHookWritesAMissingHook(t *testing.T) {
	for _, policy := range []HookPolicy{RewriteHook, KeepEditedHook} {
		root := t.TempDir()
		if err := InstallReloadHook(root, testHookName, testLock, policy); err != nil {
			t.Fatalf("policy %d: %v", policy, err)
		}
		assertHook(t, root, string(ReloadHook(testLock)))
	}
}

func TestInstallReloadHookReplacesTheLegacyHook(t *testing.T) {
	for _, policy := range []HookPolicy{RewriteHook, KeepEditedHook} {
		root := t.TempDir()
		writeHook(t, root, LegacyReloadHook, 0o755)
		if err := InstallReloadHook(root, testHookName, testLock, policy); err != nil {
			t.Fatalf("policy %d: %v", policy, err)
		}
		assertHook(t, root, string(ReloadHook(testLock)))
	}
}

func TestInstallReloadHookKeepsAnAdminEditedHook(t *testing.T) {
	root := t.TempDir()
	edited := "#!/bin/sh\nsystemctl reload nginx && logger renewed\n"
	writeHook(t, root, edited, 0o755)
	if err := InstallReloadHook(root, testHookName, testLock, KeepEditedHook); err != nil {
		t.Fatal(err)
	}
	assertHook(t, root, edited)
}

func TestInstallReloadHookRewriteReplacesAnAdminEditedHook(t *testing.T) {
	root := t.TempDir()
	writeHook(t, root, "#!/bin/sh\nsystemctl reload nginx && logger renewed\n", 0o700)
	if err := InstallReloadHook(root, testHookName, testLock, RewriteHook); err != nil {
		t.Fatal(err)
	}
	assertHook(t, root, string(ReloadHook(testLock)))
}

func TestInstallReloadHookKeepEditedRefusesANonExecutableHook(t *testing.T) {
	root := t.TempDir()
	p := writeHook(t, root, LegacyReloadHook, 0o644)
	if err := InstallReloadHook(root, testHookName, testLock, KeepEditedHook); err == nil {
		t.Fatal("want an error for a non-executable hook")
	}
	if b, _ := os.ReadFile(p); string(b) != LegacyReloadHook {
		t.Fatalf("hook changed: %q", b)
	}
}

func TestInstallReloadHookStaysInsideRoot(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "renewal-hooks")); err != nil {
		t.Fatal(err)
	}
	if err := InstallReloadHook(root, testHookName, testLock, RewriteHook); err == nil {
		t.Fatal("want an error for a hook path escaping root")
	}
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("wrote outside root: %v", ents)
	}
}
