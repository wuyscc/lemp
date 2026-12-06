package sys

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestExecRunsAndCaptures(t *testing.T) {
	r, err := Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo out; echo err >&2"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Stdout) != "out\n" || string(r.Stderr) != "err\n" {
		t.Fatalf("got %q %q", r.Stdout, r.Stderr)
	}
}

func TestExecExitError(t *testing.T) {
	r, err := Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo o; echo e >&2; exit 3"}})
	var ee *ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("want *ExitError, got %v", err)
	}
	if ee.Code != 3 || r.ExitCode != 3 {
		t.Fatalf("codes %d %d", ee.Code, r.ExitCode)
	}
	if string(r.Stdout) != "o\n" || string(r.Stderr) != "e\n" {
		t.Fatalf("output %q %q", r.Stdout, r.Stderr)
	}
}

func TestExecStdinAndEnv(t *testing.T) {
	r, err := Exec{}.Run(context.Background(), Cmd{Name: "cat", Stdin: strings.NewReader("hi")})
	if err != nil || string(r.Stdout) != "hi" {
		t.Fatalf("cat: %q %v", r.Stdout, err)
	}
	r, err = Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo $X"}, Env: []string{"X=1"}})
	if err != nil || string(r.Stdout) != "1\n" {
		t.Fatalf("env: %q %v", r.Stdout, err)
	}
}

func TestExecMissingBinary(t *testing.T) {
	_, err := Exec{}.Run(context.Background(), Cmd{Name: "definitely-not-a-binary-xyz"})
	var ee *ExitError
	if err == nil || errors.As(err, &ee) {
		t.Fatalf("want non-ExitError error, got %v", err)
	}
}

func TestFakeRecordsAndMatches(t *testing.T) {
	f := NewFake()
	f.On("a b", Result{Stdout: []byte("x")}, nil)
	f.On("bad", Result{ExitCode: 2}, &ExitError{Cmd: Cmd{Name: "bad"}, Code: 2})
	f.On("a b", Result{Stdout: []byte("y")}, nil) // replaces

	r, err := f.Run(context.Background(), Cmd{Name: "a", Args: []string{"b"}, Stdin: strings.NewReader("in")})
	if err != nil || string(r.Stdout) != "y" {
		t.Fatalf("%q %v", r.Stdout, err)
	}
	r, err = f.Run(context.Background(), Cmd{Name: "other"})
	if err != nil || len(r.Stdout) != 0 {
		t.Fatalf("unmatched: %q %v", r.Stdout, err)
	}
	r, err = f.Run(context.Background(), Cmd{Name: "bad"})
	var ee *ExitError
	if !errors.As(err, &ee) || r.ExitCode != 2 {
		t.Fatalf("bad: %v %d", err, r.ExitCode)
	}
	lines := f.Lines()
	if len(lines) != 3 || lines[0] != "a b" || lines[1] != "other" || lines[2] != "bad" {
		t.Fatalf("lines %v", lines)
	}
	if len(f.Calls()) != 3 {
		t.Fatal("calls")
	}
	st := f.Stdins()
	if len(st) != 3 || string(st[0]) != "in" || len(st[1]) != 0 {
		t.Fatalf("stdins %q", st)
	}
}

func TestCmdStringHidesStdin(t *testing.T) {
	c := Cmd{Name: "n", Args: []string{"a", "b"}, Stdin: strings.NewReader("secret"), Env: []string{"K=secret"}}
	if got := c.String(); got != "n a b" {
		t.Fatalf("%q", got)
	}
}

func TestExecCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Exec{}.Run(ctx, Cmd{Name: "sh", Args: []string{"-c", "sleep 5"}})
	var ee *ExitError
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ee) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("too slow")
	}
}

func TestExecEnvVerbatim(t *testing.T) {
	t.Setenv("PARENT_VAR", "yes")
	r, _ := Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo ${PARENT_VAR-unset}"}, Env: []string{"X=1"}})
	if string(r.Stdout) != "unset\n" {
		t.Fatalf("Env non-nil leaked parent: %q", r.Stdout)
	}
	r, _ = Exec{}.Run(context.Background(), Cmd{Name: "sh", Args: []string{"-c", "echo ${PARENT_VAR-unset}"}})
	if string(r.Stdout) != "yes\n" {
		t.Fatalf("Env nil did not inherit: %q", r.Stdout)
	}
}

func TestExecStreamStdout(t *testing.T) {
	var buf strings.Builder
	r, err := Exec{}.Run(context.Background(), Cmd{
		Name:   "sh",
		Args:   []string{"-c", "echo streamed; echo errline >&2"},
		Stdout: &buf,
	})
	if err != nil {
		t.Fatal(err)
	}
	if buf.String() != "streamed\n" || len(r.Stdout) != 0 || string(r.Stderr) != "errline\n" {
		t.Fatalf("got buf=%q stdout=%q stderr=%q", buf.String(), r.Stdout, r.Stderr)
	}
}
