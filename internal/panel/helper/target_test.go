package helper

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"meow/internal/panel/helper/rpc"
)

// memTarget is an in-memory Target.
type memTarget struct {
	mu   sync.Mutex
	objs map[string][]byte
	fail map[string]string // op -> token
}

func newMem() *memTarget { return &memTarget{objs: map[string][]byte{}, fail: map[string]string{}} }

func (m *memTarget) err(op string) error {
	if tok := m.fail[op]; tok != "" {
		return tokenErr(tok)
	}
	return nil
}
func (m *memTarget) Put(ctx context.Context, name string, r io.Reader, size int64) error {
	if err := m.err("put"); err != nil {
		return err
	}
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.objs[name] = b
	m.mu.Unlock()
	return nil
}
func (m *memTarget) List(ctx context.Context) ([]RemoteObject, error) {
	if err := m.err("list"); err != nil {
		return nil, err
	}
	var out []RemoteObject
	for n, b := range m.objs {
		out = append(out, RemoteObject{n, int64(len(b))})
	}
	return out, nil
}
func (m *memTarget) Get(ctx context.Context, name string) (io.ReadCloser, error) {
	b, ok := m.objs[name]
	if !ok {
		return nil, tokenErr(rpc.CodeNotFound)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (m *memTarget) Delete(ctx context.Context, name string) error {
	if _, ok := m.objs[name]; !ok {
		return tokenErr(rpc.CodeNotFound)
	}
	delete(m.objs, name)
	return nil
}
func (m *memTarget) Close() error { return nil }

var s3Spec = rpc.TargetSpec{Type: rpc.TargetS3, Endpoint: "s3.example.com", Bucket: "backups", Prefix: "lemp/a", AccessKey: "AK", SecretKey: "SK-secret"}

func remoteFix(t *testing.T) (*bkFix, *memTarget) {
	f := newBkFix(t)
	m := newMem()
	f.s.cfg.OpenTarget = func(_ context.Context, spec rpc.TargetSpec) (Target, error) { return m, nil }
	f.s.cfg.ProbeHostKey = func(context.Context, rpc.TargetSpec) (string, error) { return "SHA256:" + strings.Repeat("A", 43), nil }
	return f, m
}

func TestTargetSpecCheck(t *testing.T) {
	ok := []rpc.TargetSpec{
		s3Spec,
		{Type: rpc.TargetS3, Endpoint: "127.0.0.1:9000", Bucket: "backups", AccessKey: "a", SecretKey: "b", Insecure: true, PathStyle: true, Region: "us-east-1"},
		{Type: rpc.TargetSFTP, Host: "backup.example.com", User: "u", Password: "pw", Dir: "/srv/backups", HostKey: "SHA256:" + strings.Repeat("a", 43)},
		{Type: rpc.TargetSFTP, Host: "10.0.0.1", Port: 2222, User: "u", PrivateKey: "-----BEGIN OPENSSH PRIVATE KEY-----\nx\n", Dir: "bk"},
	}
	for i, s := range ok {
		if f, m := s.Check(false); f != "" {
			t.Errorf("ok[%d]: %s %s", i, f, m)
		}
	}
	mod := func(s rpc.TargetSpec, f func(*rpc.TargetSpec)) rpc.TargetSpec { f(&s); return s }
	sf := ok[2]
	bad := map[string]rpc.TargetSpec{
		"endpoint":    mod(s3Spec, func(s *rpc.TargetSpec) { s.Endpoint = "https://s3.example.com" }),
		"endpoint ":   mod(s3Spec, func(s *rpc.TargetSpec) { s.Endpoint = "user:pw@s3.example.com" }),
		"endpoint  ":  mod(s3Spec, func(s *rpc.TargetSpec) { s.Endpoint = "s3.example.com/x" }),
		"endpoint   ": mod(s3Spec, func(s *rpc.TargetSpec) { s.Endpoint = "s3.example.com:99999" }),
		"bucket":      mod(s3Spec, func(s *rpc.TargetSpec) { s.Bucket = "Bad_Bucket" }),
		"prefix":      mod(s3Spec, func(s *rpc.TargetSpec) { s.Prefix = "a/../b" }),
		"prefix ":     mod(s3Spec, func(s *rpc.TargetSpec) { s.Prefix = "/abs" }),
		"secret_key":  mod(s3Spec, func(s *rpc.TargetSpec) { s.SecretKey = "" }),
		"type":        mod(s3Spec, func(s *rpc.TargetSpec) { s.Host = "x.example.com" }),
		"type ":       {Type: "ftp"},
		"host":        mod(sf, func(s *rpc.TargetSpec) { s.Host = "a b" }),
		"host ":       mod(sf, func(s *rpc.TargetSpec) { s.Host = "sftp://x" }),
		"user":        mod(sf, func(s *rpc.TargetSpec) { s.User = "a@b" }),
		"dir":         mod(sf, func(s *rpc.TargetSpec) { s.Dir = "/srv/../etc" }),
		"dir ":        mod(sf, func(s *rpc.TargetSpec) { s.Dir = "" }),
		"password":    mod(sf, func(s *rpc.TargetSpec) { s.PrivateKey = "-----BEGIN X" }),
		"password ":   mod(sf, func(s *rpc.TargetSpec) { s.Password = "" }),
		"private_key": mod(sf, func(s *rpc.TargetSpec) { s.Password = ""; s.PrivateKey = "not a key" }),
		"host_key":    mod(sf, func(s *rpc.TargetSpec) { s.HostKey = "MD5:aa" }),
		"port":        mod(sf, func(s *rpc.TargetSpec) { s.Port = 70000 }),
	}
	for want, s := range bad {
		if f, _ := s.Check(false); f != strings.TrimSpace(want) {
			t.Errorf("%q: field %q", want, f)
		}
	}
	if f, _ := (rpc.TargetSpec{Type: rpc.TargetSFTP, Host: "h.example.com", User: "u", Password: "p", Dir: "x"}).Check(true); f != "host_key" {
		t.Errorf("unpinned allowed: %q", f)
	}
}

func TestRemoteNameValidation(t *testing.T) {
	for _, n := range []string{"../x", "a/b", "", ".", "..", "x y", "-x"} {
		if remoteName.MatchString(n) {
			t.Errorf("%q accepted", n)
		}
	}
	for _, n := range []string{"example.com_20260310T120000Z_0123abcd.tar.zst.age", ".lemp-test-ab12"} {
		if !remoteName.MatchString(n) {
			t.Errorf("%q rejected", n)
		}
	}
}

func TestPushPullRemoteListDelete(t *testing.T) {
	for _, pass := range []string{"", bkPass} {
		f, m := remoteFix(t)
		f.put(t, "index.php", "<?php", 0o640)
		info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com", Passphrase: pass}))

		push := decode[rpc.BackupPushResult](t, do(f.s, rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: s3Spec}))
		if push.SHA256 != info.SHA256 || push.Size != info.Size || len(m.objs) != 1 {
			t.Fatalf("push %+v info %+v objs %d", push, info, len(m.objs))
		}
		if _, ok := m.objs[push.Name]; !ok || !strings.HasPrefix(push.Name, info.ID) {
			t.Fatalf("name %q", push.Name)
		}
		l := decode[rpc.BackupListResult](t, do(f.s, rpc.ActionBackupRemoteList, rpc.BackupRemoteListArgs{Target: s3Spec}))
		if len(l.Backups) != 1 || l.Backups[0].ID != info.ID || l.Backups[0].Encrypted != (pass != "") {
			t.Fatalf("list %+v", l)
		}

		// pull is a no-op while the local copy exists, and restores it after deletion
		decode[rpc.BackupPullResult](t, do(f.s, rpc.ActionBackupPull, rpc.BackupPullArgs{ID: info.ID, Target: s3Spec}))
		if r := do(f.s, rpc.ActionBackupDelete, rpc.BackupIDArgs{ID: info.ID}); !r.OK {
			t.Fatal(r.Error)
		}
		if r := do(f.s, rpc.ActionBackupPull, rpc.BackupPullArgs{ID: info.ID, SHA256: strings.Repeat("0", 64), Target: s3Spec}); code(r) != rpc.CodeChecksum {
			t.Fatalf("bad sha: %s", code(r))
		}
		if es, _ := os.ReadDir(f.dir); len(es) != 0 {
			t.Fatalf("partial left: %v", es)
		}
		res := decode[rpc.BackupPullResult](t, do(f.s, rpc.ActionBackupPull, rpc.BackupPullArgs{ID: info.ID, SHA256: info.SHA256, Target: s3Spec}))
		if res.Size != info.Size || res.Encrypted != (pass != "") {
			t.Fatalf("pull %+v", res)
		}
		rr := decode[rpc.BackupRestoreResult](t, do(f.s, rpc.ActionBackupRestore, rpc.BackupRestoreArgs{ID: info.ID, Files: true, Passphrase: pass}))
		if rr.Files != 1 {
			t.Fatalf("restore after pull %+v", rr)
		}

		decode[struct{}](t, do(f.s, rpc.ActionBackupRemoteDelete, rpc.BackupRemoteDeleteArgs{ID: info.ID, Target: s3Spec}))
		if len(m.objs) != 0 {
			t.Fatal("remote copy left")
		}
		decode[struct{}](t, do(f.s, rpc.ActionBackupRemoteDelete, rpc.BackupRemoteDeleteArgs{ID: info.ID, Target: s3Spec})) // idempotent
		if r := do(f.s, rpc.ActionBackupPull, rpc.BackupPullArgs{ID: "example.com_20200101T000000Z_00000000", Target: s3Spec}); code(r) != rpc.CodeNotFound {
			t.Fatalf("pull missing: %s", code(r))
		}
	}
}

func TestRemoteActionsValidation(t *testing.T) {
	f, m := remoteFix(t)
	f.put(t, "a", "x", 0o640)
	info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}))
	for _, c := range []struct {
		action string
		args   any
		want   string
	}{
		{rpc.ActionBackupPush, rpc.BackupPushArgs{ID: "../etc/passwd", Target: s3Spec}, rpc.CodeInvalidArgs},
		{rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: rpc.TargetSpec{Type: "s3", Endpoint: "http://x"}}, rpc.CodeInvalidArgs},
		{rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: rpc.TargetSpec{Type: rpc.TargetSFTP, Host: "h.example.com", User: "u", Password: "p", Dir: "x"}}, rpc.CodeHostKeyMissing},
		{rpc.ActionBackupPull, rpc.BackupPullArgs{ID: "x/../y", Target: s3Spec}, rpc.CodeInvalidArgs},
		{rpc.ActionBackupPull, rpc.BackupPullArgs{ID: info.ID, SHA256: "zz", Target: s3Spec}, rpc.CodeInvalidArgs},
		{rpc.ActionBackupRemoteDelete, rpc.BackupRemoteDeleteArgs{ID: "nope", Target: s3Spec}, rpc.CodeInvalidArgs},
		{rpc.ActionBackupPush, rpc.BackupPushArgs{ID: "example.com_20200101T000000Z_00000000", Target: s3Spec}, rpc.CodeNotFound},
	} {
		if r := do(f.s, c.action, c.args); code(r) != c.want {
			t.Errorf("%s %+v: %s", c.action, c.args, code(r))
		}
	}
	if len(m.objs) != 0 {
		t.Fatal("something was uploaded")
	}
	// unknown fields are rejected (no smuggled paths)
	if r := f.s.Handle(context.Background(), rpc.Request{Action: rpc.ActionBackupPush, Args: []byte(`{"id":"` + info.ID + `","path":"/etc/shadow"}`)}); code(r) != rpc.CodeInvalidArgs {
		t.Fatalf("unknown field: %s", code(r))
	}
}

func TestPushErrorsAreTokensOnly(t *testing.T) {
	f, m := remoteFix(t)
	f.put(t, "a", "x", 0o640)
	info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}))
	f.s.cfg.OpenTarget = func(context.Context, rpc.TargetSpec) (Target, error) {
		return nil, errors.New("dial tcp 10.1.2.3:9000: AKIA-SECRET-leak")
	}
	r := do(f.s, rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: s3Spec})
	if r.OK || r.Error.Code != rpc.CodeRemoteFailed || strings.Contains(r.Error.Message, "10.1.2.3") || strings.Contains(r.Error.Message, "AKIA") {
		t.Fatalf("%+v", r.Error)
	}
	f.s.cfg.OpenTarget = func(context.Context, rpc.TargetSpec) (Target, error) { return m, nil }
	m.fail["put"] = rpc.CodeNoPermission
	if r := do(f.s, rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: s3Spec}); code(r) != rpc.CodeNoPermission {
		t.Fatalf("%s", code(r))
	}
	// the helper never logs or echoes secrets
	if b, _ := json_(r); strings.Contains(string(b), s3Spec.SecretKey) {
		t.Fatal("secret echoed")
	}
}

func json_(r rpc.Response) ([]byte, error) { return []byte(fmt.Sprint(r.Error, string(r.Data))), nil }

func TestPushSingleFlight(t *testing.T) {
	f, _ := remoteFix(t)
	f.put(t, "a", "x", 0o640)
	info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}))
	f.s.backupRunning.Store(true)
	if r := do(f.s, rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: s3Spec}); code(r) != rpc.CodeBusy {
		t.Fatalf("%s", code(r))
	}
	if r := do(f.s, rpc.ActionBackupPull, rpc.BackupPullArgs{ID: "example.com_20200101T000000Z_00000000", Target: s3Spec}); code(r) != rpc.CodeBusy {
		t.Fatalf("%s", code(r))
	}
}

func TestTargetTest(t *testing.T) {
	f, m := remoteFix(t)
	res := decode[rpc.TargetTestResult](t, do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: s3Spec}))
	if !res.Writable || len(m.objs) != 0 {
		t.Fatalf("%+v left %d", res, len(m.objs))
	}
	m.fail["put"] = rpc.CodeNoPermission
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: s3Spec}); code(r) != rpc.CodeNoPermission {
		t.Fatalf("%s", code(r))
	}
	// unpinned sftp: only the fingerprint comes back, the target is never opened
	m.fail["put"] = ""
	f.s.cfg.OpenTarget = func(context.Context, rpc.TargetSpec) (Target, error) { t.Fatal("opened"); return nil, nil }
	sf := rpc.TargetSpec{Type: rpc.TargetSFTP, Host: "h.example.com", User: "u", Password: "p", Dir: "x"}
	res = decode[rpc.TargetTestResult](t, do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: sf}))
	if res.Fingerprint != "SHA256:"+strings.Repeat("A", 43) || res.Pinned || res.Writable {
		t.Fatalf("%+v", res)
	}
}

func TestMapS3ErrTLSAndNet(t *testing.T) {
	ctx := context.Background()
	for err, want := range map[error]string{
		x509.UnknownAuthorityError{}:                                    rpc.CodeTLS,
		x509.HostnameError{Certificate: &x509.Certificate{}, Host: "h"}: rpc.CodeTLS,
		tls.RecordHeaderError{}:                                         rpc.CodeTLS,
		errors.New("something odd"):                                     rpc.CodeRemoteFailed,
		&net.OpError{Op: "dial", Err: errors.New("refused")}:            rpc.CodeUnreachable,
		fmt.Errorf("x: %w", io.ErrUnexpectedEOF):                        rpc.CodeUnreachable,
	} {
		if got := mapS3Err(ctx, err).Code; got != want {
			t.Errorf("%T: %s want %s", err, got, want)
		}
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if mapS3Err(cctx, errors.New("x")).Code != rpc.CodeTimeout {
		t.Error("ctx")
	}
}

// ---- S3 against a minimal in-process S3 (no network beyond loopback) ----

type fakeS3 struct {
	mu       sync.Mutex
	objs     map[string][]byte
	denyPut  bool
	denyStat bool
	badCreds bool
}

// decodeChunked reads an aws-chunked (streaming sigv4) body.
func decodeChunked(r io.Reader) ([]byte, error) {
	var out []byte
	buf := bufio.NewReader(r)
	for {
		line, err := buf.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hexLen, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(hexLen, 16, 64)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			return out, nil
		}
		chunk := make([]byte, n)
		if _, err := io.ReadFull(buf, chunk); err != nil {
			return nil, err
		}
		out = append(out, chunk...)
		buf.Discard(2)
	}
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	xmlErr := func(status int, code string) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(status)
		fmt.Fprintf(w, `<?xml version="1.0"?><Error><Code>%s</Code><Message>m</Message></Error>`, code)
	}
	if f.badCreds {
		xmlErr(403, "InvalidAccessKeyId")
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/backups/")
	switch {
	case r.Method == "GET" && r.URL.Query().Has("list-type"):
		pfx := r.URL.Query().Get("prefix")
		var sb strings.Builder
		sb.WriteString(`<?xml version="1.0"?><ListBucketResult><IsTruncated>false</IsTruncated>`)
		for k, v := range f.objs {
			if strings.HasPrefix(k, pfx) {
				fmt.Fprintf(&sb, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, k, len(v))
			}
		}
		sb.WriteString(`</ListBucketResult>`)
		w.Header().Set("Content-Type", "application/xml")
		io.WriteString(w, sb.String())
	case r.Method == "PUT":
		if f.denyPut {
			xmlErr(403, "AccessDenied")
			return
		}
		var b []byte
		var err error
		if strings.HasPrefix(r.Header.Get("x-amz-content-sha256"), "STREAMING-") {
			b, err = decodeChunked(r.Body)
		} else {
			b, err = io.ReadAll(r.Body)
		}
		if err != nil {
			xmlErr(400, "BadRequest")
			return
		}
		f.objs[key] = b
	case r.Method == "GET" || r.Method == "HEAD":
		if r.Method == "HEAD" && f.denyStat {
			xmlErr(403, "AccessDenied")
			return
		}
		b, ok := f.objs[key]
		if !ok {
			xmlErr(404, "NoSuchKey")
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		if r.Method == "GET" {
			w.Write(b)
		}
	case r.Method == "DELETE":
		delete(f.objs, key)
		w.WriteHeader(204)
	default:
		xmlErr(400, "BadRequest")
	}
}

func TestS3TargetAgainstFakeServer(t *testing.T) {
	fs3 := &fakeS3{objs: map[string][]byte{}}
	srv := httptest.NewServer(fs3)
	defer srv.Close()
	spec := rpc.TargetSpec{Type: rpc.TargetS3, Endpoint: strings.TrimPrefix(srv.URL, "http://"), Region: "us-east-1", Bucket: "backups", Prefix: "p/q",
		AccessKey: "AK", SecretKey: "SK", PathStyle: true, Insecure: true}
	ctx := context.Background()

	tg, err := openTarget(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("0123456789"), 5000)
	name := "example.com_20260310T120000Z_0123abcd.tar.zst.age"
	if err := tg.Put(ctx, name, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("put: %v", err)
	}
	if string(fs3.objs["p/q/"+name]) != string(payload) {
		t.Fatal("stored under wrong key or content")
	}
	objs, err := tg.List(ctx)
	if err != nil || len(objs) != 1 || objs[0].Name != name || objs[0].Size != int64(len(payload)) {
		t.Fatalf("list %v %v", objs, err)
	}
	rc, err := tg.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatal("get content")
	}
	if _, err := tg.Get(ctx, "nope.tar.zst"); errCode(err) != rpc.CodeNotFound {
		t.Fatalf("get missing: %v", err)
	}
	if err := tg.Put(ctx, "../evil", bytes.NewReader(nil), 0); errCode(err) != rpc.CodeInvalidArgs {
		t.Fatalf("path name: %v", err)
	}
	if err := tg.Delete(ctx, name); err != nil || len(fs3.objs) != 0 {
		t.Fatalf("delete %v", err)
	}
	if err := tg.Delete(ctx, name); errCode(err) != rpc.CodeNotFound {
		t.Fatalf("delete missing: %v", err)
	}

	// through the actions: test connection, permission and credential errors
	f, _ := remoteFix(t)
	f.s.cfg.OpenTarget = nil
	if res := decode[rpc.TargetTestResult](t, do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec})); !res.Writable || len(fs3.objs) != 0 {
		t.Fatalf("%+v", res)
	}
	fs3.denyPut = true
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}); code(r) != rpc.CodeNoPermission {
		t.Fatalf("deny: %s", code(r))
	}
	fs3.denyPut, fs3.badCreds = false, true
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}); code(r) != rpc.CodeRemoteFailed && code(r) != rpc.CodeAuthFailed {
		t.Fatalf("creds: %s", code(r))
	}
}

func TestS3PushPreservesAcknowledgedWriteOnVerificationError(t *testing.T) {
	remote := &fakeS3{objs: map[string][]byte{}, denyStat: true}
	srv := httptest.NewServer(remote)
	defer srv.Close()
	spec := rpc.TargetSpec{Type: rpc.TargetS3, Endpoint: strings.TrimPrefix(srv.URL, "http://"), Region: "us-east-1", Bucket: "backups",
		AccessKey: "AK", SecretKey: "SK", PathStyle: true, Insecure: true}
	f, _ := remoteFix(t)
	f.s.cfg.OpenTarget = nil
	f.put(t, "a", "x", 0o640)
	info := decode[rpc.BackupInfo](t, do(f.s, rpc.ActionBackupRun, rpc.BackupRunArgs{Domain: "example.com"}))
	plain, encrypted := info.ID+archiveExt, info.ID+archiveExt+encryptedExt
	remote.mu.Lock()
	remote.objs[encrypted] = []byte("another archive")
	remote.mu.Unlock()
	if r := do(f.s, rpc.ActionBackupPush, rpc.BackupPushArgs{ID: info.ID, Target: spec}); code(r) != rpc.CodeUploadUnverified {
		t.Fatalf("upload result: %+v", r)
	}
	remote.mu.Lock()
	_, stored := remote.objs[plain]
	remote.denyStat = false
	remote.mu.Unlock()
	if !stored {
		t.Fatal("the archive was not stored")
	}
	if r := do(f.s, rpc.ActionBackupRemoteDelete, rpc.BackupRemoteDeleteArgs{ID: info.ID, Target: spec, Encrypted: new(false)}); !r.OK {
		t.Fatalf("cleanup result: %+v", r)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if _, exists := remote.objs[plain]; exists || string(remote.objs[encrypted]) != "another archive" {
		t.Fatalf("cleanup touched the wrong archive: %v", remote.objs)
	}
}

func errCode(err error) string {
	var he *rpc.Error
	if errors.As(err, &he) {
		return he.Code
	}
	return "?"
}

func TestS3TLSRequiredUnlessInsecure(t *testing.T) {
	srv := httptest.NewTLSServer(&fakeS3{objs: map[string][]byte{}}) // self-signed certificate
	defer srv.Close()
	spec := rpc.TargetSpec{Type: rpc.TargetS3, Endpoint: strings.TrimPrefix(srv.URL, "https://"), Region: "us-east-1", Bucket: "backups", AccessKey: "AK", SecretKey: "SK", PathStyle: true}
	f, _ := remoteFix(t)
	f.s.cfg.OpenTarget = nil
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}); code(r) != rpc.CodeTLS {
		t.Fatalf("untrusted cert: %s", code(r))
	}
}

// ---- SFTP against an in-process SSH/SFTP server on loopback ----

type sftpSrv struct {
	addr string
	host string
	port int
	fp   string
	user string
	pass string
}

func newSFTPSrv(t *testing.T, user, pass string, clientKey ssh.PublicKey) *sftpSrv {
	t.Helper()
	_, hk, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(hk)
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			if pass != "" && c.User() == user && string(p) == pass {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if clientKey != nil && c.User() == user && bytes.Equal(k.Marshal(), clientKey.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("denied")
		},
	}
	cfg.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				conn, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					c.Close()
					return
				}
				defer conn.Close()
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					if nc.ChannelType() != "session" {
						nc.Reject(ssh.UnknownChannelType, "")
						continue
					}
					ch, creqs, _ := nc.Accept()
					go func() {
						for rq := range creqs {
							ok := rq.Type == "subsystem" && string(rq.Payload[4:]) == "sftp"
							rq.Reply(ok, nil)
							if ok {
								sv, _ := sftp.NewServer(ch)
								sv.Serve()
								ch.Close()
							}
						}
					}()
				}
			}()
		}
	}()
	a := ln.Addr().(*net.TCPAddr)
	return &sftpSrv{addr: a.String(), host: "127.0.0.1", port: a.Port, fp: ssh.FingerprintSHA256(signer.PublicKey()), user: user, pass: pass}
}

func TestSFTPTargetPinningAndRoundTrip(t *testing.T) {
	srv := newSFTPSrv(t, "bob", "hunter2pw", nil)
	dir := filepath.Join(t.TempDir(), "backups")
	spec := rpc.TargetSpec{Type: rpc.TargetSFTP, Host: srv.host, Port: srv.port, User: "bob", Password: "hunter2pw", Dir: dir}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	f, _ := remoteFix(t)
	f.s.cfg.OpenTarget, f.s.cfg.ProbeHostKey = nil, nil

	// 1. unpinned: refuses to connect, probe returns the fingerprint without sending credentials
	if _, err := openTarget(ctx, spec); errCode(err) != rpc.CodeHostKeyMissing {
		t.Fatalf("unpinned open: %v", err)
	}
	res := decode[rpc.TargetTestResult](t, do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}))
	if res.Fingerprint != srv.fp || res.Writable {
		t.Fatalf("probe %+v want %s", res, srv.fp)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Fatal("probe touched the remote")
	}

	// 2. wrong pin
	wrong := spec
	wrong.HostKey = "SHA256:" + strings.Repeat("B", 43)
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: wrong}); code(r) != rpc.CodeHostKeyBad {
		t.Fatalf("mismatch: %s", code(r))
	}

	// 3. wrong password
	spec.HostKey = srv.fp
	badpw := spec
	badpw.Password = "wrong-password"
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: badpw}); code(r) != rpc.CodeAuthFailed {
		t.Fatalf("auth: %s", code(r))
	}

	// 4. pinned: test, put, list, get, delete
	res = decode[rpc.TargetTestResult](t, do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}))
	if !res.Writable || !res.Pinned {
		t.Fatalf("%+v", res)
	}
	tg, err := openTarget(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer tg.Close()
	name := "example.com_20260310T120000Z_0123abcd.tar.zst"
	payload := bytes.Repeat([]byte("abc"), 100000)
	if err := tg.Put(ctx, name, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, name)); !bytes.Equal(b, payload) {
		t.Fatal("remote content")
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Fatalf("temp file left: %v", es)
	}
	if err := tg.Put(ctx, name, bytes.NewReader(payload[:10]), 20); errCode(err) != rpc.CodeChecksum {
		t.Fatalf("short put: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, name)); !bytes.Equal(b, payload) {
		t.Fatal("failed put replaced the good copy")
	}
	objs, err := tg.List(ctx)
	if err != nil || len(objs) != 1 || objs[0].Name != name {
		t.Fatalf("list %v %v", objs, err)
	}
	rc, err := tg.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(got, payload) {
		t.Fatal("get")
	}
	if err := tg.Delete(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := tg.Delete(ctx, name); errCode(err) != rpc.CodeNotFound {
		t.Fatalf("delete missing %v", err)
	}
	if err := tg.Put(ctx, "../x", bytes.NewReader(nil), 0); errCode(err) != rpc.CodeInvalidArgs {
		t.Fatalf("name: %v", err)
	}

	// 5. unreachable
	dead := spec
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead.Port = l.Addr().(*net.TCPAddr).Port
	l.Close()
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: dead}); code(r) != rpc.CodeUnreachable {
		t.Fatalf("dead: %s", code(r))
	}
}

func TestSFTPPrivateKeyAuth(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(pub)
	pemBlk, _ := ssh.MarshalPrivateKey(priv, "")
	pemKey := string(pem.EncodeToMemory(pemBlk))
	srv := newSFTPSrv(t, "bob", "", sshPub)
	spec := rpc.TargetSpec{Type: rpc.TargetSFTP, Host: srv.host, Port: srv.port, User: "bob", PrivateKey: pemKey, Dir: t.TempDir(), HostKey: srv.fp}
	f, _ := remoteFix(t)
	f.s.cfg.OpenTarget = nil
	if res := decode[rpc.TargetTestResult](t, do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec})); !res.Writable {
		t.Fatalf("%+v", res)
	}
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	ob, _ := ssh.MarshalPrivateKey(other, "")
	spec.PrivateKey = string(pem.EncodeToMemory(ob))
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}); code(r) != rpc.CodeAuthFailed {
		t.Fatalf("other key: %s", code(r))
	}
	spec.PrivateKey = "-----BEGIN OPENSSH PRIVATE KEY-----\ngarbage\n-----END OPENSSH PRIVATE KEY-----"
	if r := do(f.s, rpc.ActionBackupTargetTest, rpc.TargetTestArgs{Target: spec}); code(r) != rpc.CodeAuthFailed {
		t.Fatalf("garbage key: %s", code(r))
	}
}

var _ = base64.StdEncoding
var _ = hex.EncodeToString

func TestTargetMergeAndCheckInput(t *testing.T) {
	// CheckInput maps secret, config, and type fields to request paths.
	if f, _ := (rpc.TargetSpec{Type: "ftp"}).CheckInput(false); f != "type" {
		t.Fatalf("type field = %q", f)
	}
	if f, _ := (rpc.TargetSpec{Type: rpc.TargetS3, Endpoint: "s3.example.com", Bucket: "backups", AccessKey: "AK"}).CheckInput(true); f != "secrets.secret_key" {
		t.Fatalf("secret field = %q", f)
	}
	if f, _ := (rpc.TargetSpec{Type: rpc.TargetS3, Endpoint: "https://s3.example.com", Bucket: "backups", AccessKey: "AK", SecretKey: "SK"}).CheckInput(true); f != "config.endpoint" {
		t.Fatalf("config field = %q", f)
	}

	// MergeTarget strips smuggled secrets from config, preserves same-type secrets, and drops cross-type secrets.
	spec, sec, err := rpc.MergeTarget(rpc.TargetS3, rpc.TargetSpec{Endpoint: "s3.example.com", Bucket: "backups", AccessKey: "AK", SecretKey: "smuggled"}, rpc.TargetSecrets{}, rpc.TargetS3, rpc.TargetSecrets{SecretKey: "kept"})
	if err != nil || spec.SecretKey != "kept" || sec.SecretKey != "kept" {
		t.Fatalf("s3 merge: spec=%+v sec=%+v err=%v", spec, sec, err)
	}
	// Switching SFTP password -> private key drops old password.
	spec, sec, err = rpc.MergeTarget(rpc.TargetSFTP, rpc.TargetSpec{Host: "nas.example.com", User: "bk", Dir: "/bk"}, rpc.TargetSecrets{PrivateKey: "-----BEGIN K"}, rpc.TargetSFTP, rpc.TargetSecrets{Password: "oldpw"})
	if err != nil || spec.Password != "" || spec.PrivateKey != "-----BEGIN K" || sec.Password != "" {
		t.Fatalf("sftp switch: spec=%+v sec=%+v err=%v", spec, sec, err)
	}
	// Both password and private_key returns TargetFieldError on secrets.password.
	if _, _, err := rpc.MergeTarget(rpc.TargetSFTP, rpc.TargetSpec{}, rpc.TargetSecrets{Password: "p", PrivateKey: "k"}, "", rpc.TargetSecrets{}); err == nil {
		t.Fatal("expected field error")
	} else if fe, ok := err.(*rpc.TargetFieldError); !ok || fe.Field != "secrets.password" {
		t.Fatalf("err = %#v", err)
	}
	// ErrorToken classifies *helper.Error vs non-helper errors.
	if tok := rpc.ErrorToken(&rpc.Error{Code: rpc.CodeAuthFailed, Message: "detail"}, "fallback"); tok != rpc.CodeAuthFailed {
		t.Fatalf("tok = %q", tok)
	}
	if tok := rpc.ErrorToken(errors.New("boom"), "fallback"); tok != "fallback" {
		t.Fatalf("tok = %q", tok)
	}
}
