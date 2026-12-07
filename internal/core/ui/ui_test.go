package ui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
)

type env struct {
	u        *UI
	out, err *bytes.Buffer
	dir, log string
	fake     *sys.Fake
}

func newEnv(t *testing.T, mod func(*Options)) *env {
	t.Helper()
	dir := t.TempDir()
	e := &env{out: &bytes.Buffer{}, err: &bytes.Buffer{}, dir: dir, log: filepath.Join(dir, "log"), fake: sys.NewFake()}
	o := Options{
		Out: e.out, Err: e.err, LogPath: e.log, DebugDir: dir, Runner: e.fake,
		Now: func() time.Time { return time.Date(2026, 12, 5, 10, 11, 12, 0, time.UTC) },
	}
	if mod != nil {
		mod(&o)
	}
	e.u = New(o)
	return e
}

func (e *env) logText(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(e.log)
	return string(b)
}

func eq(t *testing.T, name, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %q want %q", name, got, want)
	}
}

func TestPlainMessages(t *testing.T) {
	e := newEnv(t, nil)
	e.u.Info("hi")
	e.u.OK("done")
	eq(t, "info+ok", e.out.String(), "  * hi\n  + done\n")
	e.u.Warn("careful")
	eq(t, "warn", e.err.String(), "  ! warning: careful\n")
	if strings.Contains(e.out.String()+e.err.String(), "\033") {
		t.Error("escape bytes without colour")
	}
	if !strings.Contains(e.logText(t), "2026-12-05 10:11:12 INFO hi\n") {
		t.Errorf("log: %q", e.logText(t))
	}
}

func TestColourAndUnicode(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Colour, o.Unicode, o.TTY = true, true, true })
	e.u.Info("x")
	eq(t, "colour info", e.out.String(), "  \033[36m›\033[0m x\n")
}

func TestStepCounter(t *testing.T) {
	e := newEnv(t, nil)
	e.u.StepsTotal(3)
	e.u.Step("one")
	e.u.Step("two")
	eq(t, "steps", e.out.String(), "\n[1/3] one\n\n[2/3] two\n")
}

func TestTitle(t *testing.T) {
	e := newEnv(t, nil)
	e.u.Title("T")
	eq(t, "title", e.out.String(), "\nT\n")
}

func TestSummarySkipsEmptyAndAligns(t *testing.T) {
	e := newEnv(t, nil)
	e.u.Summary("Site", "URL", "http://a/", "Empty", "", "Files", "/x")
	want := "\n  -- Site " + strings.Repeat("-", 44) + "\n    URL    http://a/\n    Files  /x\n"
	eq(t, "summary", e.out.String(), want)
}

func TestSummaryValuesNotLogged(t *testing.T) {
	e := newEnv(t, nil)
	e.u.Summary("Site", "Password", "s3cretvalue")
	if strings.Contains(e.logText(t), "s3cretvalue") {
		t.Error("value logged")
	}
	if !strings.Contains(e.logText(t), "SUMMARY Site") {
		t.Error("summary not logged")
	}
}

func TestTable(t *testing.T) {
	e := newEnv(t, nil)
	e.u.Table("A|B", "aa|b", "c|dd")
	eq(t, "table", e.out.String(), "aa  b\nc   dd\n")
	e2 := newEnv(t, func(o *Options) { o.TTY = true })
	e2.u.Table("A|B", "aa|b", "c|dd")
	eq(t, "table tty", e2.out.String(), "A   B\naa  b\nc   dd\n")
}

func TestDot(t *testing.T) {
	e := newEnv(t, nil)
	eq(t, "dot", e.u.Dot("active"), "*")
	c := newEnv(t, func(o *Options) { o.Colour = true })
	eq(t, "green", c.u.Dot("active"), "\033[32m*\033[0m")
	eq(t, "dim", c.u.Dot(""), "\033[2m*\033[0m")
	eq(t, "red", c.u.Dot("failed"), "\033[31m*\033[0m")
}

func TestRunOK(t *testing.T) {
	e := newEnv(t, nil)
	err := e.u.Run(context.Background(), "say hello", sys.Cmd{Name: "echo", Args: []string{"hello"}})
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "out", e.out.String(), "  * say hello\n  + say hello (0s)\n")
	if !strings.Contains(e.logText(t), "RUN echo hello") {
		t.Errorf("log: %q", e.logText(t))
	}
}

func TestRunAppendsOutputToLog(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.On("echo hi", sys.Result{Stdout: []byte("OUTLINE\n"), Stderr: []byte("ERRLINE\n")}, nil)
	_ = e.u.Run(context.Background(), "x", sys.Cmd{Name: "echo", Args: []string{"hi"}})
	l := e.logText(t)
	if !strings.Contains(l, "OUTLINE\n") || !strings.Contains(l, "ERRLINE\n") {
		t.Errorf("log: %q", l)
	}
}

func TestRunFailure(t *testing.T) {
	e := newEnv(t, nil)
	c := sys.Cmd{Name: "sh", Args: []string{"-c", "echo oops >&2; exit 3"}}
	e.fake.On(c.String(), sys.Result{Stderr: []byte("oops\n"), ExitCode: 3}, &sys.ExitError{Cmd: c, Code: 3})
	if err := os.WriteFile(e.log, []byte("db password: hunter2 and $apr1$abc$def\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := e.u.Run(context.Background(), "break it", c)
	if err == nil || err.Error() != "Failed: break it (full log: "+e.log+")" {
		t.Fatalf("err: %v", err)
	}
	if !strings.Contains(e.out.String(), "  x break it (0s)\n") {
		t.Errorf("non-TTY failure completion missing from Out: %q", e.out.String())
	}
	if !strings.Contains(e.err.String(), "  --- last 15 log lines ---\n") {
		t.Errorf("log tail header missing from Err: %q", e.err.String())
	}
	if !strings.Contains(e.err.String(), "oops") {
		t.Errorf("log tail missing from Err: %q", e.err.String())
	}
	files, _ := filepath.Glob(filepath.Join(e.dir, "meow-lemp-debug-*.log"))
	if len(files) != 1 {
		t.Fatalf("debug files: %v", files)
	}
	st, _ := os.Stat(files[0])
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	b, _ := os.ReadFile(files[0])
	s := string(b)
	if !strings.Contains(s, "failed command: "+c.String()+" (exit 3)") {
		t.Errorf("report: %s", s)
	}
	if strings.Contains(s, "hunter2") || strings.Contains(s, "apr1") {
		t.Errorf("secrets leaked: %s", s)
	}
	if !strings.Contains(e.err.String(), "Debug report: "+files[0]) {
		t.Errorf("Err: %q", e.err.String())
	}
}

func TestRunNonExitError(t *testing.T) {
	e := newEnv(t, nil)
	e.fake.On("x", sys.Result{}, errors.New("boom"))
	err := e.u.Run(context.Background(), "d", sys.Cmd{Name: "x"})
	if err == nil || !strings.HasPrefix(err.Error(), "Failed: d") {
		t.Fatalf("err: %v", err)
	}
}

func TestRunFailureWithoutLogSkipsTailHeader(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.LogPath = "" })
	e.fake.On("x", sys.Result{}, errors.New("boom"))
	_ = e.u.Run(context.Background(), "d", sys.Cmd{Name: "x"})
	if strings.Contains(e.err.String(), "last 15 log lines") {
		t.Errorf("unexpected tail header without log: %q", e.err.String())
	}
}

func TestDrySkip(t *testing.T) {
	e := newEnv(t, nil)
	if e.u.DrySkip("hello") || e.out.Len() != 0 {
		t.Error("should be silent")
	}
	d := newEnv(t, func(o *Options) { o.DryRun = true })
	if !d.u.DrySkip("hello") {
		t.Error("should skip")
	}
	eq(t, "dry", d.out.String(), "  * [dry-run] hello\n")
}

func TestRunDry(t *testing.T) {
	d := newEnv(t, func(o *Options) { o.DryRun = true })
	if err := d.u.Run(context.Background(), "do it", sys.Cmd{Name: "false"}); err != nil {
		t.Fatal(err)
	}
	eq(t, "dry run", d.out.String(), "  * [dry-run] do it: false\n")
	if len(d.fake.Calls()) != 0 {
		t.Error("runner called")
	}
}

func TestFail(t *testing.T) {
	e := newEnv(t, nil)
	e.u.Fail(errors.New("bad"))
	eq(t, "fail", e.err.String(), "\n  x error: bad\n")
}

func TestSpinnerOnlyOnTTY(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.TTY = true })
	if err := e.u.Run(context.Background(), "spin", sys.Cmd{Name: "true"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.out.String(), "\r\033[K") || !strings.Contains(e.out.String(), "spin") {
		t.Errorf("out: %q", e.out.String())
	}
}

func TestWriteFileAndMkdir(t *testing.T) {
	e := newEnv(t, nil)
	d := t.TempDir()
	p := filepath.Join(d, "a", "b", "f")
	if err := e.u.WriteFile(p, []byte("x"), 0o640); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "x" {
		t.Errorf("content %q", b)
	}
	if err := e.u.MkdirAll(filepath.Join(d, "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "m")); err != nil {
		t.Error(err)
	}
}

func TestDryRunFileOpsTouchNothing(t *testing.T) {
	d := t.TempDir()
	e := newEnv(t, func(o *Options) { o.DryRun = true })
	ctx := context.Background()
	if !e.u.DryRun() {
		t.Fatal("dry-run not reported")
	}
	if err := e.u.WriteFile(filepath.Join(d, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.u.MkdirAll(filepath.Join(d, "m"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.u.Download(ctx, "Fetching", "https://x/y", filepath.Join(d, "k")); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(d); len(es) != 0 {
		t.Errorf("dry-run created %v", es)
	}
	if len(e.fake.Calls()) != 0 {
		t.Errorf("dry-run ran %v", e.fake.Lines())
	}
	if !strings.Contains(e.out.String(), "[dry-run] Fetching: curl -fsSL https://x/y -o "+filepath.Join(d, "k")) {
		t.Errorf("no preview: %q", e.out.String())
	}
}

func TestDownload(t *testing.T) {
	d := t.TempDir()
	dest := filepath.Join(d, "sub", "key")
	e := newEnv(t, nil)
	if err := e.u.Download(context.Background(), "Fetching", "https://x/y", dest); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Errorf("dest missing: %v", err)
	}
	if len(e.fake.Calls()) != 1 || e.fake.Calls()[0].Name != "curl" {
		t.Errorf("calls %v", e.fake.Lines())
	}
	if es, _ := os.ReadDir(filepath.Dir(dest)); len(es) != 1 {
		t.Errorf("leftovers %v", es)
	}
}
