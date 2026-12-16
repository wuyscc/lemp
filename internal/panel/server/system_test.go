package server

import (
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

func TestSystemRoutesRequireAuth(t *testing.T) {
	se := newSiteEnv(t)
	for _, r := range [][2]string{{"GET", "/api/v1/system/metrics"}, {"GET", "/api/v1/services"}, {"POST", "/api/v1/services/nginx/restart"},
		{"GET", "/api/v1/logs"}, {"GET", "/api/v1/logs/nginx-access"}, {"GET", "/api/v1/logs/nginx-access/stream"}} {
		if res, _ := do(t, se.app, r[0], r[1], "", "", true); res.StatusCode != 401 {
			t.Errorf("%v: %d", r, res.StatusCode)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatal(se.h.calls)
	}
}

func TestMetrics(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "GET", "/api/v1/system/metrics", nil)
	d, _ := out["data"].(map[string]any)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	for _, k := range []string{"cpu_percent", "cores", "mem", "swap", "disk", "load", "uptime_seconds"} {
		if _, ok := d[k]; !ok {
			t.Errorf("missing %s in %v", k, d)
		}
	}
	if len(se.h.calls) != 0 {
		t.Fatal("metrics must not use the helper")
	}
}

func TestServicesList(t *testing.T) {
	se := newSiteEnv(t)
	rows := []rpc.Service{
		{UnitInfo: rpc.UnitInfo{Unit: "nginx", Kind: "nginx"}, Status: "active", TestConfig: true},
		{UnitInfo: rpc.UnitInfo{Unit: "php8.3-fpm", Kind: "php-fpm"}, Status: "failed", TestConfig: true},
		{UnitInfo: rpc.UnitInfo{Unit: "php8.2-fpm", Kind: "php-fpm"}, Status: "inactive", TestConfig: true},
		{UnitInfo: rpc.UnitInfo{Unit: "mariadb", Kind: "database"}, Status: "active"},
	}
	se.h.on = func(action string, _ any) (any, bool) { return rows, action == rpc.ActionSvcList }
	code, out := se.req(t, "GET", "/api/v1/services", nil)
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	got := map[string]string{}
	for _, r := range rowsOf(out) {
		got[r["unit"].(string)] = r["status"].(string) + "/" + r["kind"].(string)
	}
	want := map[string]string{"nginx": "active/nginx", "php8.3-fpm": "failed/php-fpm", "php8.2-fpm": "inactive/php-fpm", "mariadb": "active/database"}
	if !reflect.DeepEqual(got, want) || rowsOf(out)[0]["test_config"] != true {
		t.Fatalf("%v", out)
	}
	if !slices.Equal(se.h.calls, []string{rpc.ActionSvcList}) {
		t.Fatalf("helper calls: %v", se.h.calls)
	}
	rows[0].Status = "unknown"
	code, out = se.req(t, "GET", "/api/v1/services", nil)
	if code != 200 || rowsOf(out)[0]["status"] != "unknown" {
		t.Fatalf("%d %v", code, out)
	}
}

func TestServicesShowsReadOnlyInventoryWithoutGrantingControl(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, _ any) (any, bool) {
		if action == rpc.ActionSvcList {
			return []rpc.Service{
				{UnitInfo: rpc.UnitInfo{Unit: "clamav-freshclam.service", Name: "ClamAV signature updates", Kind: "clamav"}, Status: "active", ReadOnly: true},
			}, true
		}
		return nil, false
	}
	code, body := se.req(t, "GET", "/api/v1/services", nil)
	if code != 200 || !slices.ContainsFunc(rowsOf(body), func(row map[string]any) bool {
		return row["unit"] == "clamav-freshclam.service" && row["read_only"] == true
	}) {
		t.Fatalf("missing observed service: %d %v", code, body)
	}
	code, _ = se.req(t, "POST", "/api/v1/services/clamav-freshclam.service/restart", nil)
	if code != 404 {
		t.Fatalf("observed service exposed mutation: %d", code)
	}
}

func TestServiceActions(t *testing.T) {
	se := newSiteEnv(t)
	var ops []string
	se.h.on = func(action string, args any) (any, bool) {
		if a, ok := args.(rpc.SvcControlArgs); ok && a.Unit == "nginx" && a.WithStatus &&
			slices.Contains([]string{"start", "stop", "restart", "reload"}, a.Op) {
			ops = append(ops, a.Op+" "+a.Unit)
			return rpc.SvcControlResult{Service: &rpc.Service{UnitInfo: rpc.UnitInfo{Unit: "nginx", Kind: "nginx"}, Status: "active"}}, true
		}
		return nil, false
	}
	for _, a := range []string{"start", "stop", "restart", "reload"} {
		code, out := se.req(t, "POST", "/api/v1/services/nginx/"+a, nil)
		if d, _ := out["data"].(map[string]any); code != 200 || d["unit"] != "nginx" || d["status"] != "active" {
			t.Fatalf("%s: %d %v", a, code, out)
		}
	}
	if !reflect.DeepEqual(ops, []string{"start nginx", "stop nginx", "restart nginx", "reload nginx"}) {
		t.Fatal(ops)
	}
	for _, u := range []string{"sshd", "php8.4-fpm", "nginx.service", "..%2Fetc"} {
		if code, out := se.req(t, "POST", "/api/v1/services/"+u+"/restart", nil); code != 404 {
			t.Errorf("%s: %d %v", u, code, out)
		}
	}
	for _, a := range []string{"status", "kill", "enable", "RESTART"} {
		if code, out := se.req(t, "POST", "/api/v1/services/nginx/"+a, nil); code != 422 {
			t.Errorf("%s: %d %v", a, code, out)
		}
	}
	se.h.fail[rpc.ActionSvcControl] = errors.New("systemctl: secret detail")
	code, out := se.req(t, "POST", "/api/v1/services/nginx/restart", nil)
	if _, msg, _ := errOf(out); code != 502 || strings.Contains(msg, "secret") {
		t.Fatalf("%d %v", code, out)
	}
	// CSRF guard still applies.
	if res, _ := do(t, se.app, "POST", "/api/v1/services/nginx/stop", "", se.tok, false); res.StatusCode != 403 {
		t.Fatalf("csrf: %d", res.StatusCode)
	}
}

func TestServiceTestConfig(t *testing.T) {
	se := newSiteEnv(t)
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionSvcTest {
			a := args.(rpc.SvcTestArgs)
			if a.Unit == "nginx" {
				return rpc.SvcTestResult{OK: true, Output: "nginx: test is successful"}, true
			}
			if a.Unit == "php8.3-fpm" {
				return rpc.SvcTestResult{OK: false, Output: "ERROR: syntax error"}, true
			}
		}
		return nil, false
	}

	code, out := se.req(t, "POST", "/api/v1/services/nginx/test", nil)
	if d, _ := out["data"].(map[string]any); code != 200 || d["ok"] != true || d["output"] != "nginx: test is successful" {
		t.Fatalf("nginx: %d %v", code, out)
	}

	code, out = se.req(t, "POST", "/api/v1/services/php8.3-fpm/test", nil)
	if d, _ := out["data"].(map[string]any); code != 200 || d["ok"] != false || d["output"] != "ERROR: syntax error" {
		t.Fatalf("php-fpm: %d %v", code, out)
	}

	if code, out := se.req(t, "POST", "/api/v1/services/mariadb/test", nil); code != 422 {
		t.Fatalf("mariadb: %d %v", code, out)
	}
	if code, out := se.req(t, "POST", "/api/v1/services/sshd/test", nil); code != 404 {
		t.Fatalf("sshd: %d %v", code, out)
	}

	se.h.fail[rpc.ActionSvcTest] = &rpc.Error{Code: rpc.CodeInvalidArgs, Message: "unsupported"}
	if code, out := se.req(t, "POST", "/api/v1/services/nginx/test", nil); code != 422 {
		t.Fatalf("invalid args: %d %v", code, out)
	}
	se.h.fail[rpc.ActionSvcTest] = errors.New("helper down")
	if code, out := se.req(t, "POST", "/api/v1/services/nginx/test", nil); code != 502 {
		t.Fatalf("helper err: %d %v", code, out)
	}
	if res, _ := do(t, se.app, "POST", "/api/v1/services/nginx/test", "", se.tok, false); res.StatusCode != 403 {
		t.Fatalf("csrf: %d", res.StatusCode)
	}
}

func writeLog(t *testing.T, se *siteEnv, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(se.logDir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLogsListAndTail(t *testing.T) {
	se := newSiteEnv(t)
	writeLog(t, se, "access.log", "one\nTWO\nthree\n")
	root := filepath.Dir(se.www)
	p, _ := isolation.PathsFor(root, "example.com")
	os.MkdirAll(p.NginxLogs, 0o755)
	os.WriteFile(filepath.Join(p.NginxLogs, "error.log"), []byte("site err\n"), 0o644)
	isolation.RegistryAt(root).Put(isolation.Entry{Domain: "example.com", ID: "00112233", User: "s_example_com", UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive})
	code, out := se.req(t, "GET", "/api/v1/logs", nil)
	if code != 200 || len(rowsOf(out)) != 2 || strings.Contains(fmt.Sprint(out), se.logDir) {
		t.Fatalf("%d %v", code, out)
	}
	lines := func(url string) (int, []any) {
		code, out := se.req(t, "GET", url, nil)
		d, _ := out["data"].(map[string]any)
		l, _ := d["lines"].([]any)
		return code, l
	}
	if code, l := lines("/api/v1/logs/nginx-access"); code != 200 || len(l) != 3 {
		t.Fatalf("%d %v", code, l)
	}
	if code, l := lines("/api/v1/logs/nginx-access?lines=1"); code != 200 || len(l) != 1 || l[0] != "three" {
		t.Fatalf("%d %v", code, l)
	}
	if code, l := lines("/api/v1/logs/nginx-access?q=two"); code != 200 || len(l) != 1 || l[0] != "TWO" {
		t.Fatalf("%d %v", code, l)
	}
	if code, l := lines("/api/v1/logs/nginx-access?lines=99999"); code != 200 || len(l) != 3 {
		t.Fatalf("cap: %d %v", code, l)
	}
	for _, id := range []string{"site:example.com:error", "site%3Aexample.com%3Aerror"} {
		if code, l := lines("/api/v1/logs/" + id); code != 200 || len(l) != 1 || l[0] != "site err" {
			t.Fatalf("site log %s: %d %v", id, code, l)
		}
	}
	for _, u := range []string{"/api/v1/logs/nginx-access?lines=abc", "/api/v1/logs/nginx-access?lines=0", "/api/v1/logs/nginx-access?q=" + strings.Repeat("a", 101)} {
		if code, _ := lines(u); code != 422 {
			t.Errorf("%s: %d", u, code)
		}
	}
	for _, u := range []string{"/api/v1/logs/nope", "/api/v1/logs/UPPER", "/api/v1/logs/%2Fetc%2Fpasswd", "/api/v1/logs/..%2F..%2Fetc%2Fpasswd", "/api/v1/logs/site:..:access", "/api/v1/logs/site%253Aexample.com%253Aerror", "/api/v1/logs/%00"} {
		if code, _ := lines(u); code != 404 {
			t.Errorf("%s: %d", u, code)
		}
	}
}

func TestLogsSymlinkEscape(t *testing.T) {
	se := newSiteEnv(t)
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("root:x\n"), 0o600)
	os.Symlink(secret, filepath.Join(se.logDir, "access.log"))
	code, out := se.req(t, "GET", "/api/v1/logs/nginx-access", nil)
	if code != 422 || strings.Contains(fmt.Sprint(out), "root:x") {
		t.Fatalf("%d %v", code, out)
	}
}

func TestLogStream(t *testing.T) {
	oldP, oldH, oldM := logPoll, logHeartbeat, logMaxStream
	logPoll, logHeartbeat, logMaxStream = 20*time.Millisecond, 30*time.Millisecond, 400*time.Millisecond
	defer func() { logPoll, logHeartbeat, logMaxStream = oldP, oldH, oldM }()
	se := newSiteEnv(t)
	writeLog(t, se, "access.log", "old\n")
	go func() {
		time.Sleep(150 * time.Millisecond)
		f, _ := os.OpenFile(filepath.Join(se.logDir, "access.log"), os.O_APPEND|os.O_WRONLY, 0)
		f.WriteString("fresh\n")
		f.Close()
	}()
	req := httptest.NewRequest("GET", "/api/v1/logs/nginx-access/stream", nil)
	req.Header.Set("Cookie", "lemp_session="+se.tok)
	res, err := se.app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second, FailOnTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	body := string(b)
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content-type %q", ct)
	}
	for _, want := range []string{"event: ready", `event: lines` + "\n" + `data: ["fresh"]`, ": ping", "event: end"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %q", want, body)
		}
	}
	if strings.Contains(body, "old") {
		t.Errorf("stream replayed existing lines: %q", body)
	}
	// Site logs work with both raw IDs and the browser's encoded IDs.
	paths, _ := isolation.PathsFor(filepath.Dir(se.www), "example.com")
	if err := os.MkdirAll(paths.NginxLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(paths.NginxLogs, "error.log"), []byte("site err\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := isolation.RegistryAt(filepath.Dir(se.www)).Put(isolation.Entry{Domain: "example.com", ID: "00112233", User: "s_example_com", UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"site:example.com:error", "site%3Aexample.com%3Aerror"} {
		req := httptest.NewRequest("GET", "/api/v1/logs/"+id+"/stream", nil)
		req.Header.Set("Cookie", "lemp_session="+se.tok)
		res, err := se.app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second, FailOnTimeout: true})
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || !strings.Contains(string(b), "event: ready") {
			t.Fatalf("site stream %s: %d %s (%v)", id, res.StatusCode, b, err)
		}
	}

	// Unknown log: normal 404 envelope, no stream.
	if res, _ := do(t, se.app, "GET", "/api/v1/logs/nope/stream", "", se.tok, true); res.StatusCode != 404 {
		t.Fatalf("%d", res.StatusCode)
	}
}

func TestLogStreamEndsOnHelperError(t *testing.T) {
	oldP := logPoll
	logPoll = 10 * time.Millisecond
	defer func() { logPoll = oldP }()
	se := newSiteEnv(t)
	writeLog(t, se, "access.log", "x\n")
	n := 0
	se.h.on = func(action string, args any) (any, bool) {
		if action == rpc.ActionLogTail {
			if n++; n > 1 {
				se.h.fail[action] = errors.New("gone")
			}
		}
		return nil, false
	}
	req := httptest.NewRequest("GET", "/api/v1/logs/nginx-access/stream", nil)
	req.Header.Set("Cookie", "lemp_session="+se.tok)
	res, err := se.app.Test(req, fiber.TestConfig{Timeout: 5 * time.Second, FailOnTimeout: true})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(b), "event: fail") || strings.Contains(string(b), "gone") {
		t.Fatalf("%q", b)
	}
}
