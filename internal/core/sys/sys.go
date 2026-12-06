// Package sys abstracts command execution so callers can be tested with a Fake.
package sys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Cmd describes a command to run.
type Cmd struct {
	Name   string
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer // if non-nil, stdout streams here instead of Result.Stdout
	Env    []string
	Dir    string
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

// Exec is a Runner backed by os/exec. Env nil inherits; Stdin nil is empty.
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
	var out, errb bytes.Buffer
	var errTail *tailBuf
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
		errTail = &tailBuf{max: 4096}
		cmd.Stderr = errTail
	} else {
		cmd.Stdout = &out
		cmd.Stderr = &errb
	}
	err := cmd.Run()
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
