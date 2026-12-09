// Package sys abstracts command execution so callers can be tested with a Fake.
package sys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"os/user"
	"strings"
	"time"
)

// Cmd describes a command to run.
type Cmd struct {
	Name   string
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer // if non-nil, stdout streams here instead of Result.Stdout
	Stderr io.Writer // if non-nil, stderr streams here instead of Result.Stderr
	Env    []string
	Dir    string
	// User runs the command as this account instead of the caller. A Runner
	// that starts processes and cannot do that must fail, never run it anyway.
	User string
}

// String returns "name arg arg"; it never includes Stdin or Env.
func (c Cmd) String() string {
	return strings.Join(append([]string{c.Name}, c.Args...), " ")
}

// Result is the captured output of a finished command.
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Runner runs commands.
type Runner interface {
	Run(ctx context.Context, c Cmd) (Result, error)
}

// ExitError is returned when the process starts and exits non-zero.
type ExitError struct {
	Cmd  Cmd
	Code int
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("%s: exit status %d", e.Cmd, e.Code)
}

// Exec is a Runner backed by os/exec. Env nil inherits, except with User set,
// when it is UserEnv of the account; Stdin nil is empty.
type Exec struct{}

// Run implements Runner.
func (Exec) Run(ctx context.Context, c Cmd) (Result, error) {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Stdin = c.Stdin
	cmd.Dir = c.Dir
	if c.Env != nil {
		cmd.Env = append([]string(nil), c.Env...)
	}
	cmd.WaitDelay = 2 * time.Second
	run := cmd.Run
	if c.User != "" {
		account, err := user.Lookup(c.User)
		if err != nil {
			return Result{}, fmt.Errorf("%s: %w", c, err)
		}
		if err := asAccount(cmd, c, account); err != nil {
			return Result{}, fmt.Errorf("%s: %w", c, err)
		}
		run = func() error { return runDetached(cmd) }
	}
	var out, errb bytes.Buffer
	var errTail *tailBuf
	cmd.Stdout = c.Stdout
	if cmd.Stdout == nil {
		cmd.Stdout = &out
	}
	cmd.Stderr = &errb
	if c.Stderr != nil {
		cmd.Stderr = c.Stderr
	} else if c.Stdout != nil {
		errTail = &tailBuf{max: 4096}
		cmd.Stderr = errTail
	}
	err := run()
	stderr := errb.Bytes()
	if errTail != nil {
		stderr = errTail.b
	}
	res := Result{Stdout: out.Bytes(), Stderr: stderr}
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			res.ExitCode = -1
			return res, fmt.Errorf("%s: %w", c, cerr)
		}
		if errors.Is(err, context.Canceled) {
			return res, fmt.Errorf("%s: %w", c, err)
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
			return res, &ExitError{Cmd: c, Code: res.ExitCode}
		}
		return res, err
	}
	return res, nil
}

// tailBuf keeps the last max bytes written to it.
type tailBuf struct {
	max int
	b   []byte
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = t.b[len(t.b)-t.max:]
	}
	return len(p), nil
}
