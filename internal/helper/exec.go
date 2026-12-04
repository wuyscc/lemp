package helper

import (
	"bytes"
	"context"
	"io"
	"os/exec"
	"syscall"
	"time"
)

// Executor runs a program with argv (never through a shell).
type Executor interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
	// RunInput is Run with stdin (used to feed SQL to the DB client so it
	// never appears in argv).
	RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error)
}

// OSExecutor runs real commands with a fixed minimal environment.
type OSExecutor struct{}

func (OSExecutor) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	return OSExecutor{}.RunInput(ctx, nil, name, args...)
}

func (OSExecutor) RunInput(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	return cmd.CombinedOutput()
}

// StreamExecutor is an Executor that can also run a program with streamed
// stdin/stdout (database dumps and restores are too large for memory). It
// returns the tail of stderr. Backups need it; others do not.
type StreamExecutor interface {
	RunStream(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) ([]byte, error)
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

func (OSExecutor) RunStream(ctx context.Context, stdin io.Reader, stdout io.Writer, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdin, cmd.Stdout = stdin, stdout
	stderr := &tailBuf{max: 4096}
	cmd.Stderr = stderr
	err := cmd.Run()
	return stderr.b, err
}

// ToolExecutor runs a long job (a `meow` subcommand) with an explicit,
// complete environment, feeding every line of its combined stdout and stderr
// to onLine as it appears. It returns the exit code (-1 if the program did
// not run to an exit) and an error for any non-zero or abnormal end. tools.run
// needs it; an Executor without it disables tools.
type ToolExecutor interface {
	RunTool(ctx context.Context, env []string, onLine func(string), name string, args ...string) (int, error)
}

// lineWriter splits what is written to it into lines. A carriage return
// ends a line too (progress output), a final partial line is flushed by Flush.
type lineWriter struct {
	on  func(string)
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' || b == '\r' {
			w.Flush()
			continue
		}
		if len(w.buf) < 8192 { // one runaway line cannot grow without bound
			w.buf = append(w.buf, b)
		}
	}
	return len(p), nil
}

func (w *lineWriter) Flush() {
	if len(w.buf) > 0 {
		w.on(string(w.buf))
		w.buf = w.buf[:0]
	}
}

// RunTool starts the program in its own process group and kills the whole
// group when ctx ends, so a cancelled job leaves no stray children.
func (OSExecutor) RunTool(ctx context.Context, env []string, onLine func(string), name string, args ...string) (int, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	w := &lineWriter{on: onLine}
	cmd.Stdout, cmd.Stderr = w, w // one writer: exec uses a single pipe, so lines keep their order
	err := cmd.Run()
	w.Flush()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() >= 0 {
			return ee.ExitCode(), err
		}
		return -1, err
	}
	return 0, nil
}
