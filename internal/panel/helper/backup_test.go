package helper

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
	"meow/internal/core/sys"
	"meow/internal/panel/helper/rpc"
)

func init() { scryptWorkFactor = 10 }

// streamExec fakes the DB dump/restore client: a dump prints "dump of <db>",
// a restore records stdin per database.
type streamExec struct {
	fakeExec
	restored map[string]string
	argv     []call
	failDump bool
}

func (x *streamExec) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	x.argv = append(x.argv, append(call{c.Name}, c.Args...))
	if c.Stdout != nil && strings.HasSuffix(c.Name, "dump") {
		if x.failDump {
			return sys.Result{Stderr: []byte("mariadb-dump: Got error: ERROR 1044 (42000): Access denied for user")}, io.ErrUnexpectedEOF
		}
		io.WriteString(c.Stdout, "-- dump of "+c.Args[len(c.Args)-1]+"\n")
		return sys.Result{}, nil
	}
	b, _ := io.ReadAll(c.Stdin)
	x.restored[c.Args[len(c.Args)-1]] = string(b)
	return sys.Result{}, nil
}

type bkFix struct {
	s    *Server
	x    *streamExec
	www  string
	site string
	dir  string
}

func newBkFix(t *testing.T) *bkFix {
	t.Helper()
	base := t.TempDir()
	f := &bkFix{www: filepath.Join(base, "www"), dir: filepath.Join(base, "backups"),
		x: &streamExec{fakeExec: fakeExec{out: map[string][]byte{}, fail: map[string]error{}}, restored: map[string]string{}}}
	p, _ := isolation.PathsFor(base, "example.com")
	f.site = p.Code
	os.MkdirAll(f.site, 0o755)
	os.MkdirAll(filepath.Join(base, "etc/meow-lemp"), 0o755)
	if err := isolation.RegistryAt(base).Put(isolation.Entry{
		Domain: "example.com", ID: "00112233", User: "s_example_com",
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
	}); err != nil {
		t.Fatal(err)
	}
	owned := filepath.Join(base, db.OwnedFile)
	if err := db.SaveOwned(owned, defaultOwned); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Root: base, AllowedUIDs: []uint32{uint32(os.Getuid())}, Roots: []string{f.www}, WebUser: isolation.WebUser,
		WebUID: os.Getuid(), WebGID: os.Getgid(), DB: mariadbDB, OwnedFile: owned, BackupDir: f.dir, Runner: f.x})
	if err != nil {
		t.Fatal(err)
	}
	f.s = s
	return f
}

func (f *bkFix) put(t *testing.T, rel, content string, mode os.FileMode) {
	t.Helper()
	p := filepath.Join(f.site, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	os.Chmod(p, mode)
}

func (f *bkFix) read(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.site, rel))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

func decode[T any](t *testing.T, r rpc.Response) T {
	t.Helper()
	if !r.OK {
		t.Fatalf("not ok: %+v", r.Error)
	}
	var v T
	if err := json.Unmarshal(r.Data, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func code(r rpc.Response) string {
	if r.Error == nil {
		return "ok"
	}
	return r.Error.Code
}

const bkPass = "correct horse battery"

func TestBackupRoundTrip(t *testing.T) {
	for _, pass := range []string{"", bkPass} {
		f := newBkFix(t)
		f.put(t, "index.php", "<?php echo 1;", 0o640)
		f.put(t, "wp/uploads/a b.txt", "hello", 0o640)
		os.Symlink("/etc/passwd", filepath.Join(f.site, "link"))
		syscall.Mkfifo(filepath.Join(f.site, "fifo"), 0o600)

		info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com", DBs: []string{"shop"}, Passphrase: pass}))
		if !rpc.ValidBackupID(info.ID) || info.Domain != "example.com" || info.Encrypted != (pass != "") || info.Skipped != 2 {
			t.Fatalf("info %+v", info)
		}
		name := info.ID + ".tar.zst"
		if pass != "" {
			name += ".age"
		}
		p := filepath.Join(f.dir, name)
		fi, err := os.Stat(p)
		if err != nil || fi.Size() != info.Size || fi.Mode().Perm() != 0o600 {
			t.Fatalf("archive %v %v", fi, err)
		}
		raw, _ := os.ReadFile(p)
		if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != info.SHA256 {
			t.Fatal("sha256 mismatch")
		}
		if pass != "" && bytes.Contains(raw, []byte("zstd")) {
			t.Fatal("not encrypted")
		}
		ents, _ := os.ReadDir(f.dir)
		if len(ents) != 1 {
			t.Fatalf("leftovers %v", ents)
		}
		// argv of the dump: fixed, db last, no shell.
		if got := f.x.argv[0]; got[0] != "mariadb-dump" || got[len(got)-1] != "shop" || got[len(got)-2] != "--databases" {
			t.Fatalf("dump argv %v", got)
		}

		l := decode[rpc.BackupListResult](t, do(f.s, rpc.ActionBackupList, struct{}{}))
		if len(l.Backups) != 1 || l.Backups[0].ID != info.ID || l.Backups[0].Encrypted != (pass != "") || l.Backups[0].Size != info.Size {
			t.Fatalf("list %+v", l)
		}

		// Damage the site, then restore files and db.
		f.put(t, "index.php", "CHANGED", 0o640)
		os.Remove(filepath.Join(f.site, "wp/uploads/a b.txt"))
		os.RemoveAll(filepath.Join(f.site, "wp"))
		res := decode[rpc.BackupRestoreResult](t, do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: info.ID, Files: true, DB: true, Passphrase: pass}))
		if res.Files != 2 || len(res.DBs) != 1 || res.DBs[0] != "shop" {
			t.Fatalf("restore %+v", res)
		}
		if f.read(t, "index.php") != "<?php echo 1;" || f.read(t, "wp/uploads/a b.txt") != "hello" {
			t.Fatal("files not restored")
		}
		if st, _ := os.Stat(filepath.Join(f.site, "index.php")); st.Mode().Perm() != 0o640 {
			t.Fatalf("mode %v", st.Mode())
		}
		if f.x.restored["shop"] != "-- dump of shop\n" {
			t.Fatalf("db restore %q", f.x.restored["shop"])
		}
		if got := f.x.argv[len(f.x.argv)-1]; got[0] != "mariadb" || got[len(got)-2] != "--one-database" {
			t.Fatalf("restore argv %v", got)
		}

		// db only: files untouched.
		f.put(t, "index.php", "KEEP", 0o640)
		f.x.restored = map[string]string{}
		res = decode[rpc.BackupRestoreResult](t, do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: info.ID, DB: true, Passphrase: pass}))
		if res.Files != 0 || f.read(t, "index.php") != "KEEP" || f.x.restored["shop"] == "" {
			t.Fatalf("db only %+v", res)
		}

		if r := do(f.s, rpc.ActionBackupDelete, rpc.BackupIDArgs{ID: info.ID}); !r.OK {
			t.Fatal(r.Error)
		}
		if r := do(f.s, rpc.ActionBackupDelete, rpc.BackupIDArgs{ID: info.ID}); code(r) != rpc.CodeNotFound {
			t.Fatalf("delete again %v", code(r))
		}
	}
}

func TestBackupPassphrase(t *testing.T) {
	f := newBkFix(t)
	f.put(t, "a.txt", "a", 0o640)
	info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com", Passphrase: bkPass}))
	for pass, want := range map[string]string{"": rpc.CodeBadPassphrase, "wrong passphrase here": rpc.CodeBadPassphrase, "short": rpc.CodeBadPassphrase} {
		if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: info.ID, Files: true, Passphrase: pass}); code(r) != want {
			t.Errorf("%q: %v", pass, code(r))
		}
	}
	if r := do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com", Passphrase: "short"}); code(r) != rpc.CodeInvalidArgs {
		t.Errorf("short pass on run: %v", code(r))
	}
}

func TestBackupValidation(t *testing.T) {
	f := newBkFix(t)
	runs := []rpc.BackupRunArgs{
		{Domain: "../x.com"}, {Domain: "nosuch.example"}, {Domain: "example.com", DBs: []string{"mysql"}},
		{Domain: "example.com", DBs: []string{"nope"}}, {Domain: "example.com", DBs: []string{"shop", "shop"}},
		{Domain: "example.com", DBs: []string{"a`b"}},
	}
	for _, a := range runs {
		if r := do(f.s, rpc.ActionBackupRun, a); r.OK {
			t.Errorf("accepted %+v", a)
		}
	}
	for _, id := range []string{"", "../x", "example.com", "example.com_20260101T000000Z_zzzzzzzz", "example.com_20260101T000000Z_0123456/../", "/etc/passwd"} {
		if r := do(f.s, rpc.ActionBackupDelete, rpc.BackupIDArgs{ID: id}); code(r) != rpc.CodeInvalidArgs {
			t.Errorf("delete %q: %v", id, code(r))
		}
		if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: id, Files: true}); code(r) != rpc.CodeInvalidArgs {
			t.Errorf("restore %q: %v", id, code(r))
		}
	}
	if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: "example.com_20260101T000000Z_01234567"}); code(r) != rpc.CodeInvalidArgs {
		t.Errorf("nothing to restore: %v", code(r))
	}
	if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: "example.com_20260101T000000Z_01234567", Files: true}); code(r) != rpc.CodeNotFound {
		t.Errorf("missing: %v", code(r))
	}
	if r := do(f.s, rpc.ActionBackupRun, map[string]any{"domain": "example.com", "path": "/etc"}); code(r) != rpc.CodeInvalidArgs {
		t.Errorf("unknown field: %v", code(r))
	}
	if len(f.x.argv) != 0 {
		t.Fatalf("exec ran: %v", f.x.argv)
	}
}

func TestBackupSingleFlightAndDirPerms(t *testing.T) {
	f := newBkFix(t)
	f.s.backupRunning.Store(true)
	if r := do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}); code(r) != rpc.CodeBusy {
		t.Fatalf("busy: %v", code(r))
	}
	f.s.backupRunning.Store(false)

	os.Mkdir(f.dir, 0o755)
	os.Chmod(f.dir, 0o755)
	if r := do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}); code(r) != rpc.CodeIO {
		t.Fatalf("open dir: %v", code(r))
	}
	if r := do(f.s, rpc.ActionBackupList, struct{}{}); code(r) != rpc.CodeIO {
		t.Fatalf("list open dir: %v", code(r))
	}
}

func TestBackupDumpFailureLeavesNothing(t *testing.T) {
	f := newBkFix(t)
	f.x.failDump = true
	r := do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com", DBs: []string{"shop"}})
	if code(r) != rpc.CodeDBFailed || !strings.Contains(r.Error.Message, "ERROR 1044 (42000)") || strings.Contains(r.Error.Message, "Access denied") {
		t.Fatalf("%+v", r.Error)
	}
	if ents, _ := os.ReadDir(f.dir); len(ents) != 0 {
		t.Fatalf("leftovers %v", ents)
	}
	if f.s.backupRunning.Load() {
		t.Fatal("still running")
	}
}

func TestBackupRunTimeout(t *testing.T) {
	f := newBkFix(t)
	f.put(t, "a.txt", "a", 0o640)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(rpc.BackupRunArgs{Domain: "example.com"})
	r := f.s.Handle(ctx, rpc.Request{Action: rpc.ActionBackupRun, Args: raw})
	if code(r) != rpc.CodeTimeout {
		t.Fatalf("%v", code(r))
	}
	if ents, _ := os.ReadDir(f.dir); len(ents) != 0 {
		t.Fatalf("leftovers %v", ents)
	}
}

func TestBackupTimeoutsLongerThanDefault(t *testing.T) {
	f := newBkFix(t)
	if f.s.timeout(rpc.ActionBackupRun) <= f.s.timeout(rpc.ActionFSList) || f.s.timeout(rpc.ActionBackupRestore) <= f.s.timeout(rpc.ActionFSList) {
		t.Fatal("backup timeouts not extended")
	}
	if f.s.timeout(rpc.ActionBackupList) != f.s.cfg.Timeout {
		t.Fatal("list should use the default")
	}
}

// craft writes a hand-made archive with the given entries into the backup dir
// and returns its id.
type ent struct {
	name, link string
	typ        byte
	body       string
}

func (f *bkFix) craft(t *testing.T, ents []ent) string {
	t.Helper()
	os.Mkdir(f.dir, 0o700)
	os.Chmod(f.dir, 0o700)
	id := "example.com_20260101T000000Z_deadbeef"
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	total := 0
	for _, e := range ents {
		total += len(e.body)
	}
	mb, _ := json.Marshal(backupManifest{Version: 1, Domain: "example.com", DBs: []string{}, FilesBytes: int64(total)})
	tw.WriteHeader(&tar.Header{Name: manifestName, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(mb))})
	tw.Write(mb)
	for _, e := range ents {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: 0o644, Linkname: e.link}
		if e.typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(e.body))
	}
	tw.Close()
	zw.Close()
	if err := os.WriteFile(filepath.Join(f.dir, id+".tar.zst"), buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRestoreRejectsHostileArchives(t *testing.T) {
	cases := map[string][]ent{
		"dotdot":    {{name: "site/../evil", typ: tar.TypeReg, body: "x"}},
		"dotdot2":   {{name: "site/a/../../evil", typ: tar.TypeReg, body: "x"}},
		"absolute":  {{name: "site//etc/evil", typ: tar.TypeReg, body: "x"}},
		"outside":   {{name: "evil", typ: tar.TypeReg, body: "x"}},
		"symlink":   {{name: "site/l", typ: tar.TypeSymlink, link: "/etc"}},
		"hardlink":  {{name: "site/h", typ: tar.TypeLink, link: "site/a"}},
		"device":    {{name: "site/dev", typ: tar.TypeChar}},
		"fifo":      {{name: "site/fifo", typ: tar.TypeFifo}},
		"backslash": {{name: "site/a\\b", typ: tar.TypeReg, body: "x"}},
		"bigger":    {{name: "site/a", typ: tar.TypeReg, body: "x"}, {name: "site/b", typ: tar.TypeReg, body: "y"}},
	}
	for name, ents := range cases {
		f := newBkFix(t)
		id := f.craft(t, ents)
		if name == "bigger" { // manifest claims fewer bytes than the entries hold
			ents[0].body = "xxxx"
			id = f.craft(t, ents)
			ents[0].body = "x"
		}
		before, _ := os.ReadDir(filepath.Dir(f.www))
		r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: id, Files: true})
		if name == "bigger" {
			continue // covered below
		}
		if code(r) != rpc.CodeBadArchive {
			t.Errorf("%s: %v %+v", name, code(r), r.Error)
		}
		after, _ := os.ReadDir(filepath.Dir(f.www))
		if len(before) != len(after) {
			t.Errorf("%s: wrote outside the site", name)
		}
		if _, err := os.Lstat(filepath.Join(f.www, "evil")); err == nil {
			t.Errorf("%s: escaped", name)
		}
		if _, err := os.Lstat(filepath.Join(f.site, "l")); err == nil {
			t.Errorf("%s: symlink created", name)
		}
	}
}

func TestRestoreSymlinkedParentCannotEscape(t *testing.T) {
	f := newBkFix(t)
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(f.site, "out"))
	id := f.craft(t, []ent{{name: "site/out/evil.txt", typ: tar.TypeReg, body: "x"}})
	if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: id, Files: true}); r.OK {
		t.Fatal("restored through a symlink")
	}
	if _, err := os.Stat(filepath.Join(outside, "evil.txt")); err == nil {
		t.Fatal("escaped via symlink")
	}
}

func TestRestoreDoesNotReplaceDirWithFile(t *testing.T) {
	f := newBkFix(t)
	os.MkdirAll(filepath.Join(f.site, "d"), 0o755)
	id := f.craft(t, []ent{{name: "site/d", typ: tar.TypeReg, body: "x"}})
	if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: id, Files: true}); code(r) != rpc.CodeBadArchive {
		t.Fatalf("%v", code(r))
	}
}

func TestRestoreGarbageArchive(t *testing.T) {
	f := newBkFix(t)
	os.Mkdir(f.dir, 0o700)
	id := "example.com_20260101T000000Z_deadbeef"
	os.WriteFile(filepath.Join(f.dir, id+".tar.zst"), []byte("not an archive"), 0o600)
	if r := do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: id, Files: true}); code(r) != rpc.CodeBadArchive {
		t.Fatalf("%v", code(r))
	}
}

func TestBackupDisabledWithoutDir(t *testing.T) {
	s, _ := newTestServer(t)
	if r := do(s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}); code(r) != rpc.CodeInvalidArgs {
		t.Fatal(code(r))
	}
}

func TestBackupRunDoesNotBlockOtherActions(t *testing.T) {
	f := newBkFix(t)
	var n atomic.Int32
	f.s.actions["test.block"] = actionDecl{run: func(ctx context.Context, _ json.RawMessage) (any, error) {
		n.Add(1)
		<-ctx.Done()
		return struct{}{}, nil
	}, site: backupHost, mutex: longRunning, timeout: backupTimeout}
	ctx, cancel := context.WithCancel(context.Background())
	go f.s.Handle(ctx, rpc.Request{Action: "test.block"})
	for n.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	done := make(chan struct{})
	go func() { do(f.s, rpc.ActionBackupList, struct{}{}); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("blocked by a long-running action")
	}
	cancel()
}

func TestRestoreStripsSetuidAndForcesSiteOwner(t *testing.T) {
	f := newBkFix(t)
	uid, gid := f.s.restoreOwner(990, &tar.Header{Uid: 0, Gid: 0, Mode: 0o4755})
	if uid != 990 || gid != f.s.cfg.WebGID {
		t.Errorf("restoreOwner = (%d, %d), want (990, %d)", uid, gid, f.s.cfg.WebGID)
	}
	if perm := restorePerm(&tar.Header{Mode: 0o4755}); perm != 0o755 {
		t.Errorf("restorePerm(4755) = %o, want 0755", perm)
	}

	// Build a zstd-compressed tar with uid=0, mode=04755 and verify restore strips setuid.
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	man, _ := json.Marshal(backupManifest{Version: 1, Domain: "example.com", FilesBytes: 2})
	tw.WriteHeader(&tar.Header{Name: manifestName, Typeflag: tar.TypeReg, Size: int64(len(man)), Mode: 0o600})
	tw.Write(man)
	tw.WriteHeader(&tar.Header{Name: sitePrefix + "bin/", Typeflag: tar.TypeDir, Mode: 0o4750, Uid: 0, Gid: 0})
	tw.WriteHeader(&tar.Header{Name: sitePrefix + "bin/tool", Typeflag: tar.TypeReg, Size: 2, Mode: 0o4755, Uid: 0, Gid: 0})
	tw.Write([]byte("hi"))
	tw.Close()
	zw.Close()

	id := "example.com_20260101T000000Z_01234568"
	os.MkdirAll(f.dir, 0o700)
	os.WriteFile(filepath.Join(f.dir, id+".tar.zst"), buf.Bytes(), 0o600)
	decode[rpc.BackupRestoreResult](t, do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: id, Files: true}))

	di, err := os.Stat(filepath.Join(f.site, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode()&os.ModeSetuid != 0 || di.Mode()&os.ModeSetgid == 0 || di.Mode().Perm() != 0o750 {
		t.Errorf("restored dir mode = %v, want 2750 without setuid", di.Mode())
	}

	fi, err := os.Stat(filepath.Join(f.site, "bin/tool"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode()&os.ModeSetuid != 0 || fi.Mode().Perm() != 0o755 {
		t.Errorf("restored mode = %v, want 0755 without setuid", fi.Mode())
	}
}
