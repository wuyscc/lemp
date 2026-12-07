package helper

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

func newPHPExtServer(t *testing.T) (*Server, *fakeExec) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc", "os-release"), []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fx := &fakeExec{out: map[string][]byte{}, fail: map[string]error{}}
	s, err := New(Config{
		AllowedUIDs: []uint32{uint32(os.Getuid())},
		PHP:         []state.PHP{{Ver: "8.3"}},
		Root:        root,
		Runner:      fx,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, fx
}

func TestPHPExtList(t *testing.T) {
	s, fx := newPHPExtServer(t)
	fx.out["php8.3 -m"] = []byte("[PHP Modules]\nxml\nCore\nredis\n\n[Zend Modules]\nZend OPcache\n")

	r := do(s, rpc.ActionPHPExtList, rpc.PHPExtListArgs{PHP: "8.3"})
	wantCode(t, r, "")
	var res rpc.PHPExtListResult
	if err := json.Unmarshal(r.Data, &res); err != nil {
		t.Fatal(err)
	}
	want := []string{"Core", "redis", "xml"}
	if !reflect.DeepEqual(res.Extensions, want) {
		t.Fatalf("got %v, want %v", res.Extensions, want)
	}

	// Uninstalled PHP version.
	r = do(s, rpc.ActionPHPExtList, rpc.PHPExtListArgs{PHP: "8.2"})
	wantCode(t, r, rpc.CodeInvalidArgs)

	// Command failure.
	fx.fail["php8.3 -m"] = errors.New("exit 1")
	r = do(s, rpc.ActionPHPExtList, rpc.PHPExtListArgs{PHP: "8.3"})
	wantCode(t, r, rpc.CodeExecFailed)
}

func TestPHPExtAddAndRemove(t *testing.T) {
	s, fx := newPHPExtServer(t)
	fx.on = func(c call) ([]byte, error, bool) {
		// apt-cache policy checks package availability
		if len(c) >= 3 && c[0] == "apt-cache" && c[1] == "policy" {
			if strings.HasSuffix(c[2], "-missing") {
				return []byte("Candidate: (none)\n"), nil, true
			}
			return []byte(c[2] + ":\n  Installed: (none)\n  Candidate: 1.0\n"), nil, true
		}
		return nil, nil, false
	}

	// Add valid extensions (async job).
	r := do(s, rpc.ActionPHPExtAdd, rpc.PHPExtArgs{PHP: "8.3", Extensions: []string{"redis", "imagick"}})
	wantCode(t, r, "")
	var jobRes rpc.ToolRunResult
	if err := json.Unmarshal(r.Data, &jobRes); err != nil || jobRes.Job == "" {
		t.Fatalf("expected job id, got %s (%v)", string(r.Data), err)
	}
	s.tools.Wait()
	st, err := s.tools.Status(jobRes.Job, 0)
	if err != nil || st.State != "ok" {
		t.Fatalf("add job state=%q, err=%v, out=%q", st.State, err, st.Output)
	}
	var sawInstall, sawRestart bool
	for _, c := range fx.calls {
		line := strings.Join(c, " ")
		if strings.Contains(line, "apt-get install") && strings.Contains(line, "php8.3-redis") && strings.Contains(line, "php8.3-imagick") {
			sawInstall = true
		}
		if line == "systemctl restart php8.3-fpm" {
			sawRestart = true
		}
	}
	if !sawInstall || !sawRestart {
		t.Fatalf("expected apt-get install and systemctl restart, got calls: %v", fx.calls)
	}

	// Remove valid extension (async job).
	fx.calls = nil
	r = do(s, rpc.ActionPHPExtRemove, rpc.PHPExtArgs{PHP: "8.3", Extensions: []string{"redis"}})
	wantCode(t, r, "")
	if err := json.Unmarshal(r.Data, &jobRes); err != nil || jobRes.Job == "" {
		t.Fatalf("expected job id, got %s (%v)", string(r.Data), err)
	}
	s.tools.Wait()
	st, err = s.tools.Status(jobRes.Job, 0)
	if err != nil || st.State != "ok" {
		t.Fatalf("remove job state=%q, err=%v, out=%q", st.State, err, st.Output)
	}
	var sawRemove bool
	sawRestart = false
	for _, c := range fx.calls {
		line := strings.Join(c, " ")
		if strings.Contains(line, "apt-get remove") && strings.Contains(line, "php8.3-redis") {
			sawRemove = true
		}
		if line == "systemctl restart php8.3-fpm" {
			sawRestart = true
		}
	}
	if !sawRemove || !sawRestart {
		t.Fatalf("expected apt-get remove and systemctl restart, got calls: %v", fx.calls)
	}

	// Validation errors.
	for _, tc := range []struct {
		action string
		args   rpc.PHPExtArgs
	}{
		{rpc.ActionPHPExtAdd, rpc.PHPExtArgs{PHP: "8.2", Extensions: []string{"redis"}}},
		{rpc.ActionPHPExtAdd, rpc.PHPExtArgs{PHP: "8.3", Extensions: nil}},
		{rpc.ActionPHPExtAdd, rpc.PHPExtArgs{PHP: "8.3", Extensions: []string{"Redis"}}},
		{rpc.ActionPHPExtAdd, rpc.PHPExtArgs{PHP: "8.3", Extensions: []string{"redis;rm"}}},
		{rpc.ActionPHPExtRemove, rpc.PHPExtArgs{PHP: "8.3", Extensions: []string{"../bad"}}},
	} {
		r := do(s, tc.action, tc.args)
		wantCode(t, r, rpc.CodeInvalidArgs)
	}
}

func TestParseCurrentIni(t *testing.T) {
	got := parseCurrentIni("memory_limit => -1 => 128M\nupload_max_filesize => 32M => 32M\nPATH => private\nmax_input_vars => malformed\n")
	if len(got) != 2 || got["memory_limit"] != "-1" || got["upload_max_filesize"] != "32M" {
		t.Fatalf("unexpected settings: %v", got)
	}
}
