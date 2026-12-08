package helper

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func logServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "access.log"), []byte("GET /a\nGET /B 500\nGET /c\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "error.log"), []byte("boom\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "Bad_Name.access.log"), []byte("x\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "other.txt"), []byte("x\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "php.log"), []byte("fpm\n"), 0o644))
	p, _ := isolation.PathsFor(dir, "example.com")
	must(os.MkdirAll(p.NginxLogs, 0o755))
	must(os.WriteFile(filepath.Join(p.NginxLogs, "access.log"), []byte("site line\n"), 0o644))
	must(os.MkdirAll(filepath.Join(dir, "etc/meow-lemp"), 0o755))
	must(isolation.RegistryAt(dir).Put(isolation.Entry{
		Domain: "example.com", ID: "00112233", User: "s_example_com",
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
	}))
	s, err := New(Config{Root: dir, Units: []string{"nginx"}, Runner: &fakeExec{}, LogDir: dir, Logs: []rpc.LogFile{
		{ID: "nginx-access", Label: "nginx access", Group: "nginx", Path: filepath.Join(dir, "access.log")},
		{ID: "nginx-error", Label: "nginx error", Group: "nginx", Path: filepath.Join(dir, "error.log")},
		{ID: "php-8.3", Label: "PHP 8.3 FPM", Group: "php-fpm", Path: filepath.Join(dir, "php.log")},
		{ID: "db", Label: "mariadb", Group: "database", Path: filepath.Join(dir, "missing.log")},
	}})
	must(err)
	return s, dir
}

func tail(t *testing.T, s *Server, a rpc.LogTailArgs) rpc.LogTailResult {
	t.Helper()
	r := do(s, rpc.ActionLogTail, a)
	wantCode(t, r, "")
	var res rpc.LogTailResult
	if err := json.Unmarshal(r.Data, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLogList(t *testing.T) {
	s, _ := logServer(t)
	r := do(s, rpc.ActionLogList, struct{}{})
	wantCode(t, r, "")
	var res rpc.LogListResult
	json.Unmarshal(r.Data, &res)
	var ids []string
	for _, l := range res.Logs {
		ids = append(ids, l.ID)
	}
	// Missing files, invalid domains and non-log files are not listed.
	if got := strings.Join(ids, ","); got != "nginx-access,nginx-error,php-8.3,site:example.com:access" {
		t.Fatal(got)
	}
	if strings.Contains(string(r.Data), ".log") {
		t.Fatalf("paths leaked: %s", r.Data)
	}
}

func TestLogTail(t *testing.T) {
	s, _ := logServer(t)
	if res := tail(t, s, rpc.LogTailArgs{ID: "nginx-access"}); strings.Join(res.Lines, "|") != "GET /a|GET /B 500|GET /c" || res.Offset != 25 {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, rpc.LogTailArgs{ID: "nginx-access", Lines: 2}); strings.Join(res.Lines, "|") != "GET /B 500|GET /c" {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, rpc.LogTailArgs{ID: "nginx-access", Q: "b"}); strings.Join(res.Lines, "|") != "GET /B 500" {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, rpc.LogTailArgs{ID: "site:example.com:access"}); strings.Join(res.Lines, "|") != "site line" {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, rpc.LogTailArgs{ID: "nginx-access", Q: "zzz"}); res.Lines == nil || len(res.Lines) != 0 {
		t.Fatalf("%+v", res)
	}
}

func TestLogTailLargeFileDropsCutLine(t *testing.T) {
	s, dir := logServer(t)
	var b strings.Builder
	for i := 0; b.Len() < tailWindow+5000; i++ {
		fmt.Fprintf(&b, "line-%07d\n", i)
	}
	os.WriteFile(filepath.Join(dir, "error.log"), []byte(b.String()), 0o644)
	res := tail(t, s, rpc.LogTailArgs{ID: "nginx-error", Lines: rpc.MaxTailLines})
	if len(res.Lines) != rpc.MaxTailLines || !strings.HasPrefix(res.Lines[0], "line-") || len(res.Lines[0]) != 12 {
		t.Fatalf("%d %q", len(res.Lines), res.Lines[0])
	}
}

func TestLogFollow(t *testing.T) {
	s, dir := logServer(t)
	first := tail(t, s, rpc.LogTailArgs{ID: "nginx-error"})
	p := filepath.Join(dir, "error.log")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("one\ntwo\npart")
	res := tail(t, s, rpc.LogTailArgs{ID: "nginx-error", Follow: true, From: first.Offset})
	if strings.Join(res.Lines, "|") != "one|two" || res.Offset != first.Offset+8 {
		t.Fatalf("%+v", res)
	}
	f.WriteString("ial\n")
	f.Close()
	res = tail(t, s, rpc.LogTailArgs{ID: "nginx-error", Follow: true, From: res.Offset})
	if strings.Join(res.Lines, "|") != "partial" {
		t.Fatalf("%+v", res)
	}
	again := tail(t, s, rpc.LogTailArgs{ID: "nginx-error", Follow: true, From: res.Offset})
	if len(again.Lines) != 0 || again.Offset != res.Offset {
		t.Fatalf("%+v", again)
	}
	// Truncation/rotation restarts from the beginning.
	os.WriteFile(p, []byte("new\n"), 0o644)
	if rot := tail(t, s, rpc.LogTailArgs{ID: "nginx-error", Follow: true, From: 9999}); strings.Join(rot.Lines, "|") != "new" || rot.Offset != 4 {
		t.Fatalf("%+v", rot)
	}
}

func TestLogRejects(t *testing.T) {
	s, dir := logServer(t)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("root:x\n"), 0o600)
	os.Remove(filepath.Join(dir, "error.log"))
	if err := os.Symlink(secret, filepath.Join(dir, "error.log")); err != nil {
		t.Fatal(err)
	}
	evilPaths, _ := isolation.PathsFor(dir, "evil.example.com")
	os.MkdirAll(evilPaths.NginxLogs, 0o755)
	os.Symlink(secret, filepath.Join(evilPaths.NginxLogs, "error.log"))
	isolation.RegistryAt(dir).Put(isolation.Entry{
		Domain: "evil.example.com", ID: "44556677", User: "s_evil_example_com",
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive,
	})
	wantCode(t, do(s, rpc.ActionLogTail, rpc.LogTailArgs{ID: "nginx-error"}), rpc.CodePathEscape)
	wantCode(t, do(s, rpc.ActionLogTail, rpc.LogTailArgs{ID: "site:evil.example.com:error"}), rpc.CodePathEscape)
	for _, id := range []string{"", "../../etc/passwd", "/etc/passwd", "nginx-access/../x", "site:../x:access", "nope", "db"} {
		wantCode(t, do(s, rpc.ActionLogTail, rpc.LogTailArgs{ID: id}), rpc.CodeNotFound)
	}
	for _, a := range []rpc.LogTailArgs{{ID: "nginx-access", Lines: -1}, {ID: "nginx-access", Lines: rpc.MaxTailLines + 1},
		{ID: "nginx-access", Q: strings.Repeat("a", rpc.MaxQueryLen+1)}, {ID: "nginx-access", From: -1}, {ID: "nginx-access", Q: "a\nb"}} {
		wantCode(t, do(s, rpc.ActionLogTail, a), rpc.CodeInvalidArgs)
	}
	wantCode(t, do(s, rpc.ActionLogTail, map[string]any{"id": "nginx-access", "path": "/etc/passwd"}), rpc.CodeInvalidArgs)
}

func TestLogsFor(t *testing.T) {
	e := &state.Env{Family: "rhel", PHP: []state.PHP{{Ver: "8.3"}}, DB: state.DB{Engine: "mariadb", Service: "mariadb"}}
	got := LogsFor(e)
	if len(got) != 4 || got[2].Path != "/var/opt/remi/php83/log/php-fpm/error.log" || got[3].Path != "/var/log/mariadb/mariadb.log" {
		t.Fatalf("%+v", got)
	}
	e = &state.Env{Family: "debian", PHP: []state.PHP{{Ver: "8.3"}}}
	if got := LogsFor(e); len(got) != 3 || got[2].Path != "/var/log/php8.3-fpm.log" {
		t.Fatalf("%+v", got)
	}
}

func TestLogsIsolatedCatalogueAndSymlinkRefused(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")
	paths, _ := isolation.PathsFor(f.root, "a.example.com")

	for _, p := range []string{
		filepath.Join(paths.NginxLogs, "access.log"),
		filepath.Join(paths.NginxLogs, "error.log"),
		filepath.Join(paths.PHPLogs, "error.log"),
	} {
		if err := os.WriteFile(p, []byte("line1\n"), 0o640); err != nil {
			t.Fatal(err)
		}
	}

	res := do(f.s, rpc.ActionLogList, struct{}{})
	wantCode(t, res, "")
	var list rpc.LogListResult
	if err := json.Unmarshal(res.Data, &list); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range list.Logs {
		ids[l.ID] = true
	}
	for _, want := range []string{"site:a.example.com:access", "site:a.example.com:error", "site:a.example.com:php"} {
		if !ids[want] {
			t.Errorf("log.list missing %q in %+v", want, list.Logs)
		}
	}

	// Replace logs/php/error.log with a symlink pointing outside; tailing must fail with no content.
	secret := filepath.Join(f.root, "secret")
	os.WriteFile(secret, []byte("root:x:0:0\n"), 0o600)
	phpLog := filepath.Join(paths.PHPLogs, "error.log")
	os.Remove(phpLog)
	os.Symlink(secret, phpLog)

	tailRes := do(f.s, rpc.ActionLogTail, rpc.LogTailArgs{ID: "site:a.example.com:php"})
	wantCode(t, tailRes, rpc.CodePathEscape)
	if strings.Contains(string(tailRes.Data), "root:x") {
		t.Fatal("leaked symlink target content")
	}
}
