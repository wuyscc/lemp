package helper

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/state"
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
	must(os.WriteFile(filepath.Join(dir, "example.com.access.log"), []byte("site line\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "Bad_Name.access.log"), []byte("x\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "other.txt"), []byte("x\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "php.log"), []byte("fpm\n"), 0o644))
	s, err := New(Config{Units: []string{"nginx"}, Runner: &fakeExec{}, LogDir: dir, Logs: []LogFile{
		{"nginx-access", "nginx access", "nginx", filepath.Join(dir, "access.log")},
		{"nginx-error", "nginx error", "nginx", filepath.Join(dir, "error.log")},
		{"php-8.3", "PHP 8.3 FPM", "php-fpm", filepath.Join(dir, "php.log")},
		{"db", "mariadb", "database", filepath.Join(dir, "missing.log")},
	}})
	must(err)
	return s, dir
}

func tail(t *testing.T, s *Server, a LogTailArgs) LogTailResult {
	t.Helper()
	r := do(s, ActionLogTail, a)
	wantCode(t, r, "")
	var res LogTailResult
	if err := json.Unmarshal(r.Data, &res); err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLogList(t *testing.T) {
	s, _ := logServer(t)
	r := do(s, ActionLogList, struct{}{})
	wantCode(t, r, "")
	var res LogListResult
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
	if res := tail(t, s, LogTailArgs{ID: "nginx-access"}); strings.Join(res.Lines, "|") != "GET /a|GET /B 500|GET /c" || res.Offset != 25 {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, LogTailArgs{ID: "nginx-access", Lines: 2}); strings.Join(res.Lines, "|") != "GET /B 500|GET /c" {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, LogTailArgs{ID: "nginx-access", Q: "b"}); strings.Join(res.Lines, "|") != "GET /B 500" {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, LogTailArgs{ID: "site:example.com:access"}); strings.Join(res.Lines, "|") != "site line" {
		t.Fatalf("%+v", res)
	}
	if res := tail(t, s, LogTailArgs{ID: "nginx-access", Q: "zzz"}); res.Lines == nil || len(res.Lines) != 0 {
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
	res := tail(t, s, LogTailArgs{ID: "nginx-error", Lines: MaxTailLines})
	if len(res.Lines) != MaxTailLines || !strings.HasPrefix(res.Lines[0], "line-") || len(res.Lines[0]) != 12 {
		t.Fatalf("%d %q", len(res.Lines), res.Lines[0])
	}
}

func TestLogFollow(t *testing.T) {
	s, dir := logServer(t)
	first := tail(t, s, LogTailArgs{ID: "nginx-error"})
	p := filepath.Join(dir, "error.log")
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("one\ntwo\npart")
	res := tail(t, s, LogTailArgs{ID: "nginx-error", Follow: true, From: first.Offset})
	if strings.Join(res.Lines, "|") != "one|two" || res.Offset != first.Offset+8 {
		t.Fatalf("%+v", res)
	}
	f.WriteString("ial\n")
	f.Close()
	res = tail(t, s, LogTailArgs{ID: "nginx-error", Follow: true, From: res.Offset})
	if strings.Join(res.Lines, "|") != "partial" {
		t.Fatalf("%+v", res)
	}
	again := tail(t, s, LogTailArgs{ID: "nginx-error", Follow: true, From: res.Offset})
	if len(again.Lines) != 0 || again.Offset != res.Offset {
		t.Fatalf("%+v", again)
	}
	// Truncation/rotation restarts from the beginning.
	os.WriteFile(p, []byte("new\n"), 0o644)
	if rot := tail(t, s, LogTailArgs{ID: "nginx-error", Follow: true, From: 9999}); strings.Join(rot.Lines, "|") != "new" || rot.Offset != 4 {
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
	os.Symlink(secret, filepath.Join(dir, "evil.example.com.error.log"))
	wantCode(t, do(s, ActionLogTail, LogTailArgs{ID: "nginx-error"}), CodePathEscape)
	wantCode(t, do(s, ActionLogTail, LogTailArgs{ID: "site:evil.example.com:error"}), CodePathEscape)
	// A symlink that stays inside the log dir is fine.
	os.Symlink("php.log", filepath.Join(dir, "ok.example.com.error.log"))
	if res := tail(t, s, LogTailArgs{ID: "site:ok.example.com:error"}); strings.Join(res.Lines, "|") != "fpm" {
		t.Fatalf("%+v", res)
	}
	for _, id := range []string{"", "../../etc/passwd", "/etc/passwd", "nginx-access/../x", "site:../x:access", "nope", "db"} {
		wantCode(t, do(s, ActionLogTail, LogTailArgs{ID: id}), CodeNotFound)
	}
	for _, a := range []LogTailArgs{{ID: "nginx-access", Lines: -1}, {ID: "nginx-access", Lines: MaxTailLines + 1},
		{ID: "nginx-access", Q: strings.Repeat("a", MaxQueryLen+1)}, {ID: "nginx-access", From: -1}, {ID: "nginx-access", Q: "a\nb"}} {
		wantCode(t, do(s, ActionLogTail, a), CodeInvalidArgs)
	}
	wantCode(t, do(s, ActionLogTail, map[string]any{"id": "nginx-access", "path": "/etc/passwd"}), CodeInvalidArgs)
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
