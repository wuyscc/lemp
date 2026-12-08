package helper

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

type fileFix struct {
	s       *Server
	www     string
	site    string
	outside string
}

func newFileFix(t *testing.T) *fileFix {
	t.Helper()
	base := t.TempDir()
	f := &fileFix{www: filepath.Join(base, "www"), outside: filepath.Join(base, "outside")}
	p, _ := isolation.PathsFor(base, "example.com")
	f.site = p.Code
	for _, d := range []string{f.www, f.site, f.outside, filepath.Join(base, "etc/meow-lemp"), filepath.Join(base, "cron.d")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := isolation.RegistryAt(base).Put(isolation.Entry{
		Domain: "example.com", ID: "00112233", User: "s_example_com",
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Root: base, AllowedUIDs: []uint32{uint32(os.Getuid())}, Roots: []string{f.www}, SitesRoot: f.www,
		WebUser: isolation.WebUser, WebUID: os.Getuid(), WebGID: os.Getgid(), CronDir: filepath.Join(base, "cron.d"), Runner: &fakeExec{}})
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	return f
}

func (f *fileFix) put(t *testing.T, rel, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(f.site, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p, mode)
	return p
}

func TestValidFilePath(t *testing.T) {
	ok := []string{"", "a", "a/b.txt", "wp-content/uploads/my file (1).png", "ünï/çode", ".htaccess", strings.Repeat("a", rpc.MaxNameLen)}
	bad := []string{"/abs", "a/", "a//b", ".", "..", "a/../b", "../a", "a/./b", "a\x00b", "a\nb", "a\\b", "\xff",
		strings.Repeat("a", rpc.MaxNameLen+1), strings.Repeat("a/", rpc.MaxPathDepth) + "a", strings.Repeat("ab/", 400)}
	for _, p := range ok {
		if !rpc.ValidFilePath(p) {
			t.Errorf("%q rejected", p)
		}
	}
	for _, p := range bad {
		if rpc.ValidFilePath(p) {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestFSList(t *testing.T) {
	f := newFileFix(t)
	f.put(t, "b.txt", "hello", 0o640)
	f.put(t, "A.php", "<?php", 0o640)
	os.Mkdir(filepath.Join(f.site, "zdir"), 0o750)
	os.Symlink("b.txt", filepath.Join(f.site, "link"))
	os.Symlink(f.outside, filepath.Join(f.site, "esc"))

	var res rpc.FSListResult
	r := do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "example.com"})
	wantCode(t, r, "")
	json.Unmarshal(r.Data, &res)
	var got []string
	for _, e := range res.Entries {
		got = append(got, e.Type+":"+e.Name)
	}
	if want := "dir:zdir file:A.php file:b.txt symlink:esc symlink:link"; strings.Join(got, " ") != want {
		t.Fatalf("got %v", got)
	}
	if res.Entries[2].Size != 5 || res.Entries[2].Mode != "0640" || res.Entries[2].MTime == 0 {
		t.Fatalf("entry %+v", res.Entries[2])
	}

	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "example.com", Path: "esc"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "example.com", Path: "b.txt"}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "example.com", Path: "nope"}), rpc.CodeNotFound)
	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "nosuch.example.com"}), rpc.CodeNotFound)
	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "../outside"}), rpc.CodeInvalidArgs)
}

func TestFSBadPaths(t *testing.T) {
	f := newFileFix(t)
	f.put(t, "x.txt", "x", 0o640)
	for _, p := range []string{"/etc/passwd", "../outside", "a/../../outside", "a\x00b", strings.Repeat("a", 5000)} {
		for _, act := range []string{rpc.ActionFSList, rpc.ActionFSRead, rpc.ActionFSMkdir} {
			wantCode(t, do(f.s, act, rpc.FileArgs{Domain: "example.com", Path: p}), rpc.CodeInvalidArgs)
		}
		wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: p}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: p}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: p}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: p, To: "y"}), rpc.CodeInvalidArgs)
		wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "x.txt", To: p}), rpc.CodeInvalidArgs)
	}
	// The site root itself is not a valid target of anything but list.
	wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "example.com"}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSMkdir, rpc.FileArgs{Domain: "example.com"}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Recursive: true}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "", To: "y"}), rpc.CodeInvalidArgs)
	if _, err := os.Stat(f.site); err != nil {
		t.Fatal("site root gone")
	}
}

func TestFSRead(t *testing.T) {
	f := newFileFix(t)
	f.put(t, "ok.txt", "héllo\n", 0o640)
	f.put(t, "bin.dat", "ab\x00cd", 0o640)
	f.put(t, "latin.txt", "caf\xe9", 0o640)
	f.put(t, "big.txt", strings.Repeat("a", rpc.MaxEditBytes+1), 0o640)
	f.put(t, "max.txt", strings.Repeat("a", rpc.MaxEditBytes), 0o640)
	os.Mkdir(filepath.Join(f.site, "d"), 0o755)
	os.WriteFile(filepath.Join(f.outside, "secret"), []byte("s3cret"), 0o644)
	os.Symlink(filepath.Join(f.outside, "secret"), filepath.Join(f.site, "leak"))
	os.Symlink("ok.txt", filepath.Join(f.site, "inside"))
	os.Symlink("../../outside/secret", filepath.Join(f.site, "rel-leak"))

	var res rpc.FSReadResult
	r := do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "example.com", Path: "ok.txt"})
	wantCode(t, r, "")
	json.Unmarshal(r.Data, &res)
	if res.Content != "héllo\n" || res.Size != 7 || res.Mode != "0640" {
		t.Fatalf("%+v", res)
	}
	wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "example.com", Path: "inside"}), "")
	wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "example.com", Path: "max.txt"}), "")
	for path, code := range map[string]string{"bin.dat": rpc.CodeBinary, "latin.txt": rpc.CodeBinary, "big.txt": rpc.CodeTooLarge,
		"d": rpc.CodeInvalidArgs, "nope": rpc.CodeNotFound, "leak": rpc.CodePathEscape, "rel-leak": rpc.CodePathEscape} {
		wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "example.com", Path: path}), code)
	}
}

func TestFSWriteKeepsOwnerAndMode(t *testing.T) {
	f := newFileFix(t)
	p := f.put(t, "conf.php", "old", 0o600)
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "conf.php", Content: "new\n"}), "")
	if b, _ := os.ReadFile(p); string(b) != "new\n" {
		t.Fatalf("content %q", b)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if ents, _ := os.ReadDir(f.site); len(ents) != 1 {
		t.Fatalf("temp file left: %v", ents)
	}

	// New file: 0640, owned by the parent's owner here (the test user is the web user).
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "sub-missing/new.txt", Content: "x"}), rpc.CodeNotFound)
	os.Mkdir(filepath.Join(f.site, "sub"), 0o755)
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "sub/new.txt", Content: "x"}), "")
	fi, _ = os.Stat(filepath.Join(f.site, "sub", "new.txt"))
	if fi.Mode().Perm() != 0o640 {
		t.Fatalf("new mode %v", fi.Mode())
	}

	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "big", Content: strings.Repeat("a", rpc.MaxEditBytes+1)}), rpc.CodeTooLarge)
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "sub", Content: "x"}), rpc.CodeInvalidArgs)
}

func TestFSWriteSymlinkEscape(t *testing.T) {
	f := newFileFix(t)
	target := filepath.Join(f.outside, "victim")
	os.WriteFile(target, []byte("keep"), 0o644)
	os.Symlink(target, filepath.Join(f.site, "file-link"))
	os.Symlink(f.outside, filepath.Join(f.site, "dir-link"))

	// Writing through a symlinked file must not touch (or replace via) the link.
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "file-link", Content: "pwn"}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "example.com", Path: "dir-link/new", Content: "pwn"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionFSMkdir, rpc.FileArgs{Domain: "example.com", Path: "dir-link/d"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "dir-link/victim"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "dir-link/victim", To: "stolen"}), rpc.CodePathEscape)
	f.put(t, "mine", "m", 0o640)
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "mine", To: "dir-link/mine"}), rpc.CodePathEscape)
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("victim changed: %q", b)
	}
	if ents, _ := os.ReadDir(f.outside); len(ents) != 1 {
		t.Fatalf("outside changed: %v", ents)
	}
}

func TestFSSiteDirSymlinkEscape(t *testing.T) {
	f := newFileFix(t)
	evil, _ := isolation.PathsFor(f.s.cfg.Root, "evil.example.com")
	os.MkdirAll(filepath.Dir(evil.Code), 0o755)
	os.Symlink(f.outside, evil.Code)
	isolation.RegistryAt(f.s.cfg.Root).Put(isolation.Entry{
		Domain: "evil.example.com", ID: "44556677", User: "s_evil_example_com",
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
	})
	wantCode(t, do(f.s, rpc.ActionFSList, rpc.FileArgs{Domain: "evil.example.com"}), rpc.CodePathEscape)
}

func TestFSMkdir(t *testing.T) {
	f := newFileFix(t)
	wantCode(t, do(f.s, rpc.ActionFSMkdir, rpc.FileArgs{Domain: "example.com", Path: "newdir"}), "")
	fi, err := os.Stat(filepath.Join(f.site, "newdir"))
	if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o750 {
		t.Fatalf("%v %v", fi, err)
	}
	wantCode(t, do(f.s, rpc.ActionFSMkdir, rpc.FileArgs{Domain: "example.com", Path: "newdir"}), rpc.CodeExists)
	wantCode(t, do(f.s, rpc.ActionFSMkdir, rpc.FileArgs{Domain: "example.com", Path: "a/b"}), rpc.CodeNotFound)
}

func TestFSDelete(t *testing.T) {
	f := newFileFix(t)
	f.put(t, "a.txt", "a", 0o640)
	f.put(t, "d/inner/x", "x", 0o640)
	f.put(t, "empty/.keep", "", 0o640)
	os.Remove(filepath.Join(f.site, "empty", ".keep"))
	os.WriteFile(filepath.Join(f.outside, "victim"), []byte("v"), 0o644)
	os.Symlink(f.outside, filepath.Join(f.site, "link-dir"))

	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "a.txt"}), "")
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "a.txt"}), rpc.CodeNotFound)
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "empty"}), "")
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "d"}), rpc.CodeNotEmpty)
	if _, err := os.Stat(filepath.Join(f.site, "d", "inner", "x")); err != nil {
		t.Fatal("non-recursive delete removed content")
	}
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "d", Recursive: true}), "")
	if _, err := os.Stat(filepath.Join(f.site, "d")); err == nil {
		t.Fatal("d still there")
	}
	// A symlink to a directory is unlinked, its target stays (even recursive).
	wantCode(t, do(f.s, rpc.ActionFSDelete, rpc.FSDeleteArgs{Domain: "example.com", Path: "link-dir", Recursive: true}), "")
	if _, err := os.Stat(filepath.Join(f.outside, "victim")); err != nil {
		t.Fatal("symlink target deleted")
	}
}

func TestFSRename(t *testing.T) {
	f := newFileFix(t)
	f.put(t, "a.txt", "a", 0o640)
	f.put(t, "b.txt", "b", 0o640)
	f.put(t, "d/f", "f", 0o640)
	os.Mkdir(filepath.Join(f.site, "dst"), 0o755)

	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "a.txt", To: "c.txt"}), "")
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "c.txt", To: "dst/c.txt"}), "")
	if b, _ := os.ReadFile(filepath.Join(f.site, "dst", "c.txt")); string(b) != "a" {
		t.Fatal("not moved")
	}
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "dst/c.txt", To: "b.txt"}), rpc.CodeExists)
	if b, _ := os.ReadFile(filepath.Join(f.site, "b.txt")); string(b) != "b" {
		t.Fatal("existing target replaced")
	}
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "nope", To: "x"}), rpc.CodeNotFound)
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "d", To: "d/inner"}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "d", To: "d"}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionFSRename, rpc.FSRenameArgs{Domain: "example.com", From: "d", To: "nodir/x"}), rpc.CodeNotFound)
}

func TestFSUpload(t *testing.T) {
	f := newFileFix(t)
	data := []byte("\x00\x01binary\xff")
	enc := base64.StdEncoding.EncodeToString(data)
	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: "u.bin", Data: enc}), "")
	if b, _ := os.ReadFile(filepath.Join(f.site, "u.bin")); string(b) != string(data) {
		t.Fatalf("content %q", b)
	}
	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: "u.bin", Data: enc}), rpc.CodeExists)
	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: "u.bin", Data: base64.StdEncoding.EncodeToString([]byte("v2")), Overwrite: true}), "")
	if b, _ := os.ReadFile(filepath.Join(f.site, "u.bin")); string(b) != "v2" {
		t.Fatalf("not overwritten: %q", b)
	}
	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: "bad", Data: "!!!"}), rpc.CodeInvalidArgs)
	big := base64.StdEncoding.EncodeToString(make([]byte, rpc.MaxUploadBytes+1))
	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: "big", Data: big}), rpc.CodeTooLarge)
	max := base64.StdEncoding.EncodeToString(make([]byte, rpc.MaxUploadBytes))
	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{Domain: "example.com", Path: "max", Data: max}), "")
}

func TestFSOpenSiteJailsToPublicHTMLAndSetsModes(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")

	// ../conf.d/php.ini exists in /meow/a.example.com/conf.d/php.ini, but fs.read must refuse it.
	wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "a.example.com", Path: "../conf.d/php.ini"}), rpc.CodeInvalidArgs)
	// Unknown domain returns CodeNotFound.
	wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "unknown.example.com", Path: "index.php"}), rpc.CodeNotFound)

	// mkdir produces 2750, write and upload produce 0640.
	wantCode(t, do(f.s, rpc.ActionFSMkdir, rpc.FileArgs{Domain: "a.example.com", Path: "sub"}), "")
	paths, _ := isolation.PathsFor(f.root, "a.example.com")
	fi, err := os.Stat(filepath.Join(paths.Code, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSetgid == 0 || fi.Mode().Perm() != 0o750 {
		t.Errorf("mkdir mode = %v, want 2750", fi.Mode())
	}

	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "a.example.com", Path: "sub/a.txt", Content: "hi"}), "")
	fi, err = os.Stat(filepath.Join(paths.Code, "sub/a.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("write mode = %o, want 0640", fi.Mode().Perm())
	}

	wantCode(t, do(f.s, rpc.ActionFSUpload, rpc.FSUploadArgs{
		Domain: "a.example.com", Path: "sub/b.txt", Data: base64.StdEncoding.EncodeToString([]byte("up")),
	}), "")
	fi, err = os.Stat(filepath.Join(paths.Code, "sub/b.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("upload mode = %o, want 0640", fi.Mode().Perm())
	}

	// Symlink in public_html pointing outside is not followed by read or write.
	outside := filepath.Join(f.root, "secret.txt")
	os.WriteFile(outside, []byte("secret"), 0o644)
	os.Symlink(outside, filepath.Join(paths.Code, "leak.txt"))
	wantCode(t, do(f.s, rpc.ActionFSRead, rpc.FileArgs{Domain: "a.example.com", Path: "leak.txt"}), rpc.CodePathEscape)
	wantCode(t, do(f.s, rpc.ActionFSWrite, rpc.FSWriteArgs{Domain: "a.example.com", Path: "leak.txt", Content: "x"}), rpc.CodeInvalidArgs)
}
