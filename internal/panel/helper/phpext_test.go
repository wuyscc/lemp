package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"meow/internal/core/isolation"
	"meow/internal/core/state"
	"meow/internal/core/sys"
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
	for _, tc := range []struct {
		action, command string
		extensions      []string
	}{
		{rpc.ActionPHPExtAdd, "add --php 8.3 -- redis imagick", []string{"redis", "imagick"}},
		{rpc.ActionPHPExtRemove, "remove --php 8.3 -- redis", []string{"redis"}},
	} {
		fx.calls = nil
		r := do(s, tc.action, rpc.PHPExtArgs{PHP: "8.3", Extensions: tc.extensions})
		wantCode(t, r, "")
		var job rpc.ToolRunResult
		if err := json.Unmarshal(r.Data, &job); err != nil || job.Job == "" {
			t.Fatalf("expected job id, got %s (%v)", r.Data, err)
		}
		s.tools.Wait()
		st, err := s.tools.Status(job.Job, 0)
		if err != nil || st.State != rpc.ToolOK {
			t.Fatalf("job state=%q, err=%v, out=%q", st.State, err, st.Output)
		}
		if len(fx.calls) != 1 {
			t.Fatalf("expected one host command, got %v", fx.calls)
		}
		line := strings.Join(fx.calls[0], " ")
		if !strings.HasPrefix(line, "systemd-run --wait --pipe --collect ") ||
			!strings.Contains(line, "--property=RuntimeMaxSec=1800000000us") ||
			!strings.HasSuffix(line, "/usr/local/bin/meow php ext "+tc.command) {
			t.Fatalf("unexpected host command: %s", line)
		}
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

func TestPHPExtHostJobCancellationAndDiagnostics(t *testing.T) {
	s, _ := newPHPExtServer(t)
	var unit string
	var stopped bool
	started := make(chan struct{})
	s.cfg.Runner = sys.RunnerFunc(func(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
		switch cmd.Name {
		case "systemd-run":
			for _, a := range cmd.Args {
				if name, ok := strings.CutPrefix(a, "--unit="); ok {
					unit = name
				}
			}
			_, _ = io.WriteString(cmd.Stdout, "Installing PHP extensions\n")
			close(started)
			<-ctx.Done()
			_, _ = io.WriteString(cmd.Stderr, "E: Repository https://user:secret@example.com/php is unavailable\n")
			return sys.Result{}, ctx.Err()
		case "systemctl":
			stopped = ctx.Err() == nil && unit != "" && reflect.DeepEqual(cmd.Args, []string{"stop", unit})
		}
		return sys.Result{}, nil
	})
	r := do(s, rpc.ActionPHPExtAdd, rpc.PHPExtArgs{PHP: "8.3", Extensions: []string{"redis"}})
	wantCode(t, r, "")
	var job rpc.ToolRunResult
	if err := json.Unmarshal(r.Data, &job); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("host command did not start")
	}
	s.tools.Close()
	st, err := s.tools.Status(job.Job, 0)
	if err != nil || st.State != rpc.ToolFailed || !stopped ||
		!strings.Contains(st.Output, "E: Repository https://***@example.com/php is unavailable") ||
		strings.Contains(st.Output, "secret") {
		t.Fatalf("status = %+v, stopped = %v, error = %v", st, stopped, err)
	}
}

func TestParseCurrentIni(t *testing.T) {
	got := parseCurrentIni("memory_limit => -1 => 128M\nupload_max_filesize => 32M => 32M\nPATH => private\nmax_input_vars => malformed\n")
	if len(got) != 2 || got["memory_limit"] != "-1" || got["upload_max_filesize"] != "32M" {
		t.Fatalf("unexpected settings: %v", got)
	}
}

func TestPHPRemoveJobStatus(t *testing.T) {
	s, fx := newPHPExtServer(t)
	store := state.Store{Root: s.cfg.Root}
	env := state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: "/etc/nginx", WebUser: "www-data",
		PHP: []state.PHP{{Ver: "8.3", FPMService: "php8.3-fpm"}},
	}
	if err := store.WriteEnv(env); err != nil {
		t.Fatal(err)
	}
	check := func(args rpc.PHPVersionArgs, wantCodeValue, wantOutput string) {
		t.Helper()
		r := do(s, rpc.ActionPHPRemove, args)
		wantCode(t, r, "")
		var job rpc.ToolRunResult
		if err := json.Unmarshal(r.Data, &job); err != nil || job.Job == "" {
			t.Fatalf("expected job id, got %s (%v)", r.Data, err)
		}
		s.tools.Wait()
		r = do(s, rpc.ActionToolsStatus, rpc.ToolStatusArgs{Job: job.Job})
		wantCode(t, r, "")
		var status rpc.ToolStatusResult
		if err := json.Unmarshal(r.Data, &status); err != nil {
			t.Fatal(err)
		}
		if status.State != rpc.ToolFailed || status.ErrorCode != wantCodeValue || !strings.Contains(status.Output, wantOutput) {
			t.Fatalf("job status = %s, want failed, error_code %q, output containing %q", r.Data, wantCodeValue, wantOutput)
		}
	}
	check(rpc.PHPVersionArgs{PHP: "8.3"}, "", "it is the only installed PHP version")

	env.PHP = append(env.PHP, state.PHP{Ver: "8.2", FPMService: "php8.2-fpm"})
	if err := store.WriteEnv(env); err != nil {
		t.Fatal(err)
	}
	vhost := filepath.Join(s.cfg.Root, "etc/nginx/conf.d/example.com.conf")
	if err := os.MkdirAll(filepath.Dir(vhost), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vhost, []byte("# meow-lemp: type=php php=8.2\n# root: /meow/example.com/public_html\nserver {\n    server_name example.com;\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := isolation.RegistryAt(s.cfg.Root).Put(isolation.Entry{Domain: "example.com", User: "s_example_com", ID: "s1", UID: 1000, State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}

	check(rpc.PHPVersionArgs{PHP: "8.2"}, rpc.CodePHPInUse, "PHP 8.2 is in use by site(s): example.com (use --force to remove anyway)")
	fx.fail["systemctl disable --now php8.2-fpm"] = errors.New("exit 1")
	check(rpc.PHPVersionArgs{PHP: "8.2", Force: true}, "", "disable php8.2-fpm: Failed: Disabling and stopping php8.2-fpm")
}
