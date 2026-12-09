// Package ui is the Go port of init/lib/ui.sh: messages, steps, summaries,
// tables, a command runner with log capture, and the debug report.
package ui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"
	"meow/internal/core/applog"
	"meow/internal/core/sys"
)

// Options configures a UI. Zero values are usable except Out and Err.
type Options struct {
	Out, Err io.Writer // stdout / stderr
	LogDir   string
	LogPath  string // "" = no log file; appended, write failures are ignored
	DebugDir string // default /var/log
	TTY      bool   // spinner and table header only when true
	Colour   bool
	Unicode  bool
	DryRun   bool
	Version  string           // printed in the debug report header
	Runner   sys.Runner       // used by Run
	Now      func() time.Time // default time.Now
}

// UI prints user-facing output and keeps the log.
type UI struct {
	o         Options
	logger    *zap.Logger
	b, dim    string
	red, grn  string
	ylw, cyn  string
	rst       string
	symInfo   string
	symOK     string
	symWarn   string
	symErr    string
	symDot    string
	symRule   string
	stepN     int
	stepTotal int
	debugDone bool
	activity  func(string)
	mu        sync.Mutex
}

// New builds a UI from o.
func New(o Options) *UI {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.DebugDir == "" {
		o.DebugDir = "/var/log"
	}
	if o.Out == nil {
		o.Out = io.Discard
	}
	if o.Err == nil {
		o.Err = io.Discard
	}
	u := &UI{o: o, logger: applog.New(o.LogDir, "cli"), symInfo: "*", symOK: "+", symWarn: "!", symErr: "x", symDot: "*", symRule: "-"}
	if o.Colour {
		u.b, u.dim, u.red, u.grn = "\033[1m", "\033[2m", "\033[31m", "\033[32m"
		u.ylw, u.cyn, u.rst = "\033[33m", "\033[36m", "\033[0m"
	}
	if o.Unicode {
		u.symInfo, u.symOK, u.symWarn, u.symErr, u.symDot, u.symRule = "›", "✓", "!", "✗", "●", "─"
	}
	return u
}

func (u *UI) log(format string, a ...any) {
	if u.o.LogPath == "" {
		return
	}
	f, err := os.OpenFile(u.o.LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", u.o.Now().Format("2006-01-02 15:04:05"), fmt.Sprintf(format, a...))
}

func (u *UI) logRaw(b []byte) {
	if u.o.LogPath == "" || len(b) == 0 {
		return
	}
	f, err := os.OpenFile(u.o.LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(b)
}

// Info prints an informational line.
func (u *UI) Info(format string, a ...any) {
	m := fmt.Sprintf(format, a...)
	fmt.Fprintf(u.o.Out, "  %s%s%s %s\n", u.cyn, u.symInfo, u.rst, m)
	u.log("INFO %s", m)
}

// OK prints a success line.
func (u *UI) OK(format string, a ...any) {
	m := fmt.Sprintf(format, a...)
	fmt.Fprintf(u.o.Out, "  %s%s%s %s\n", u.grn, u.symOK, u.rst, m)
	u.log("OK %s", m)
}

// Warn prints a warning to Err.
func (u *UI) Warn(format string, a ...any) {
	m := fmt.Sprintf(format, a...)
	fmt.Fprintf(u.o.Err, "  %s%s %swarning:%s%s %s%s\n", u.ylw, u.symWarn, u.b, u.rst, u.ylw, m, u.rst)
	u.log("WARN %s", m)
}

// Fail prints err to Err; callers return errors and main prints once.
func (u *UI) Fail(err error) {
	m := err.Error()
	fmt.Fprintf(u.o.Err, "\n  %s%s %serror:%s%s %s%s\n", u.red, u.symErr, u.b, u.rst, u.red, m, u.rst)
	u.log("FATAL %s", m)
}

// DrySkip prints a dry-run preview and returns true when DryRun is set.
func (u *UI) DrySkip(what string) bool {
	if !u.o.DryRun {
		return false
	}
	u.Info("[dry-run] %s", what)
	return true
}

// Title prints a bold heading preceded by a blank line.
func (u *UI) Title(s string) {
	fmt.Fprintf(u.o.Out, "\n%s%s%s\n", u.b, s, u.rst)
}

// StepsTotal sets the step count and resets the counter.
func (u *UI) StepsTotal(n int) { u.stepTotal, u.stepN = n, 0 }

// RedirectOutput routes console output and command descriptions to a renderer
// and disables terminal spinners. The caller must have exclusive use of the
// UI until the returned function restores its output.
func (u *UI) RedirectOutput(output io.Writer, activity func(string)) func() {
	out, err, tty, previousActivity := u.o.Out, u.o.Err, u.o.TTY, u.activity
	u.o.Out, u.o.Err, u.o.TTY = output, output, false
	u.activity = activity
	return func() {
		u.o.Out, u.o.Err, u.o.TTY = out, err, tty
		u.activity = previousActivity
	}
}

// Step prints "[n/N] text".
func (u *UI) Step(s string) {
	u.stepN++
	fmt.Fprintf(u.o.Out, "\n%s[%d/%d]%s %s%s%s\n", u.dim, u.stepN, u.stepTotal, u.rst, u.b, s, u.rst)
	u.log("STEP %d/%d %s", u.stepN, u.stepTotal, s)
	u.logger.Info("installation step", zap.String("operation", s), zap.Int("step", u.stepN), zap.Int("total", u.stepTotal))
}

// Summary prints an aligned key/value block; empty values are skipped and
// values are never logged.
func (u *UI) Summary(title string, kv ...string) {
	w := 0
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			w = max(w, utf8.RuneCountInString(kv[i]))
		}
	}
	rule := strings.Repeat(u.symRule, 44)
	fmt.Fprintf(u.o.Out, "\n  %s%s%s %s%s%s %s%s%s\n", u.dim, u.symRule+u.symRule, u.rst, u.b, title, u.rst, u.dim, rule, u.rst)
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == "" {
			continue
		}
		pad := strings.Repeat(" ", w-utf8.RuneCountInString(kv[i]))
		fmt.Fprintf(u.o.Out, "    %s%s%s%s  %s\n", u.dim, kv[i], pad, u.rst, kv[i+1])
	}
	u.log("SUMMARY %s", title)
}

// Table prints "A|B|C" rows left-aligned; the header row only on a TTY.
func (u *UI) Table(rows ...string) {
	var w []int
	split := make([][]string, len(rows))
	for r, row := range rows {
		split[r] = strings.Split(row, "|")
		for i, c := range split[r] {
			if i >= len(w) {
				w = append(w, 0)
			}
			w[i] = max(w[i], utf8.RuneCountInString(c))
		}
	}
	for r, cells := range split {
		if r == 0 && !u.o.TTY {
			continue
		}
		var sb strings.Builder
		if r == 0 {
			sb.WriteString(u.b)
		}
		for i, c := range cells {
			sb.WriteString(c)
			if i != len(cells)-1 {
				sb.WriteString(strings.Repeat(" ", w[i]-utf8.RuneCountInString(c)) + "  ")
			}
		}
		if r == 0 {
			sb.WriteString(u.rst)
		}
		sb.WriteByte('\n')
		_, _ = io.WriteString(u.o.Out, sb.String())
	}
}

// Dot returns a coloured status marker: "active" green, "" dim, else red.
func (u *UI) Dot(state string) string {
	c := u.red
	switch state {
	case "active":
		c = u.grn
	case "":
		c = u.dim
	}
	return c + u.symDot + u.rst
}

func (u *UI) spin(desc string, t0 time.Time, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	frames := []string{"|", "/", "-", `\`}
	if u.o.Unicode {
		frames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for i := 0; ; i++ {
		fmt.Fprintf(u.o.Out, "\r\033[K  %s%s%s %s %s(%ds)%s", u.cyn, frames[i%len(frames)], u.rst, desc, u.dim, int(time.Since(t0).Seconds()), u.rst)
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// Run runs c through the Runner, appending its output to the log. On a TTY it
// shows a spinner. On failure it prints the last 15 log lines to Err, writes
// the debug report and returns "Failed: desc (full log: PATH)".
func (u *UI) Run(ctx context.Context, desc string, c sys.Cmd) error {
	return u.run(ctx, desc, c, false)
}

// RunWithDiagnostics includes captured output when the caller has no log file.
// Use it for commands whose output is safe to show to the operator.
func (u *UI) RunWithDiagnostics(ctx context.Context, desc string, c sys.Cmd) error {
	return u.run(ctx, desc, c, true)
}

func (u *UI) run(ctx context.Context, desc string, c sys.Cmd, diagnostics bool) error {
	if u.DrySkip(fmt.Sprintf("%s: %s", desc, c)) {
		return nil
	}
	if u.activity != nil {
		u.activity(desc)
	}
	u.log("INFO %s", desc)
	u.log("RUN %s", c)
	u.logger.Info("command started", zap.String("program", filepath.Base(c.Name)), zap.String("operation", desc))
	t0 := time.Now()
	var stop, done chan struct{}
	if u.o.TTY {
		stop, done = make(chan struct{}), make(chan struct{})
		go u.spin(desc, t0, stop, done)
	} else {
		fmt.Fprintf(u.o.Out, "  %s%s%s %s\n", u.cyn, u.symInfo, u.rst, desc)
	}
	res, err := u.o.Runner.Run(ctx, c)
	if c.User != "" {
		// A site's own code wrote this, and it goes to root's terminal.
		res.Stdout, res.Stderr = printable(res.Stdout), printable(res.Stderr)
	}
	fields := []zap.Field{zap.String("program", filepath.Base(c.Name)), zap.String("operation", desc), zap.Duration("elapsed", time.Since(t0))}
	if err != nil {
		var exit *sys.ExitError
		if errors.As(err, &exit) {
			fields = append(fields, zap.Int("exit_code", exit.Code))
		}
		u.logger.Error("command failed", fields...)
	} else {
		u.logger.Info("command completed", fields...)
	}
	u.logRaw(res.Stdout)
	u.logRaw(res.Stderr)
	if done != nil {
		close(stop)
		<-done
		fmt.Fprint(u.o.Out, "\r\033[K")
	}
	col, sym := u.grn, u.symOK
	if err != nil {
		col, sym = u.red, u.symErr
	}
	fmt.Fprintf(u.o.Out, "  %s%s%s %s %s(%ds)%s\n", col, sym, u.rst, desc, u.dim, int(time.Since(t0).Seconds()), u.rst)
	if err == nil {
		return nil
	}
	if tail := u.TailLog(15); tail != "" {
		fmt.Fprintf(u.o.Err, "%s  --- last 15 log lines ---%s\n", u.dim, u.rst)
		fmt.Fprint(u.o.Err, tail)
	}
	if diagnostics && u.o.LogPath == "" {
		if tail := u.Tail(string(res.Stdout)+string(res.Stderr), 15); strings.TrimSpace(tail) != "" {
			u.ErrRaw(tail)
		}
		return fmt.Errorf("failed: %s: %w", desc, err)
	}
	code := "?"
	var ee *sys.ExitError
	if errors.As(err, &ee) {
		code = fmt.Sprint(ee.Code)
	}
	u.DebugReportFailed("Failed: "+desc, fmt.Sprintf("%s (exit %s)", filepath.Base(c.Name), code))
	//lint:ignore ST1005 message text is mandated by the brief (matches bash)
	return fmt.Errorf("Failed: %s (full log: %s)", desc, u.LogPath())
}

// LogPath is the log file path ("" = none).
func (u *UI) LogPath() string {
	if u.o.LogDir != "" {
		return applog.Path(u.o.LogDir, u.o.Now())
	}
	return u.o.LogPath
}

// TailLog returns the last n lines of the log file, each newline-terminated;
// "" when there is no log or it cannot be read.
func (u *UI) TailLog(n int) string {
	if u.o.LogPath == "" {
		return ""
	}
	b, err := os.ReadFile(u.o.LogPath)
	if err != nil {
		return ""
	}
	return tailLines(string(b), n)
}

// ErrRaw writes s verbatim to Err.
func (u *UI) ErrRaw(s string) { fmt.Fprint(u.o.Err, s) }

// Tail returns the last n lines of s (see TailLog).
func (u *UI) Tail(s string, n int) string { return tailLines(s, n) }

// tailLines returns the last n lines of s, each newline-terminated.
func tailLines(s string, n int) string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return ""
	}
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n") + "\n"
}

// DryRun reports whether dry-run mode is on.
func (u *UI) DryRun() bool { return u.o.DryRun }

// LogOutput appends raw command output to the log file (no-op without a LogPath).
func (u *UI) LogOutput(b []byte) { u.logRaw(b) }

// Stdout is the writer for normal output (prompts print here).
func (u *UI) Stdout() io.Writer { return u.o.Out }

// Styles returns the bold, dim, cyan and reset escape codes ("" without colour).
func (u *UI) Styles() (b, dim, cyn, rst string) { return u.b, u.dim, u.cyn, u.rst }

// WriteFile atomically writes data to path, creating parent directories.
// It does nothing in dry-run.
func (u *UI) WriteFile(path string, data []byte, mode os.FileMode) error {
	if u.DryRun() {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return sys.WriteFile(path, data, mode)
}

// MkdirAll creates dir and its parents. It does nothing in dry-run.
func (u *UI) MkdirAll(dir string, mode os.FileMode) error {
	if u.DryRun() {
		return nil
	}
	return os.MkdirAll(dir, mode)
}

// FetchTmp downloads url into a fresh temp file next to dest via curl and
// returns the temp path; on failure nothing is left behind. In dry-run the
// command is only previewed and "" is returned.
func (u *UI) FetchTmp(ctx context.Context, desc, url, dest string) (string, error) {
	if u.DryRun() {
		return "", u.Run(ctx, desc, sys.Cmd{Name: "curl", Args: []string{"-fsSL", url, "-o", dest}})
	}
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("%s: %w", desc, err)
	}
	tmp, err := os.CreateTemp(dir, ".meow-dl-*")
	if err != nil {
		return "", fmt.Errorf("%s: %w", desc, err)
	}
	name := tmp.Name()
	tmp.Close()
	if err := u.Run(ctx, desc, sys.Cmd{Name: "curl", Args: []string{"-fsSL", url, "-o", name}}); err != nil {
		os.Remove(name)
		return "", err
	}
	return name, nil
}

// Download fetches url to dest (mode 0644) atomically. In dry-run it is only
// previewed.
func (u *UI) Download(ctx context.Context, desc, url, dest string) error {
	tmp, err := u.FetchTmp(ctx, desc, url, dest)
	if err != nil || tmp == "" {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%s: %w", desc, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%s: %w", desc, err)
	}
	return nil
}
