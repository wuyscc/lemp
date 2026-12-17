package txn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type fakeHost struct{ calls []string }

func (h *fakeHost) NginxFixLabels(context.Context) error {
	h.calls = append(h.calls, "fixlabels")
	return nil
}
func (h *fakeHost) PHPFPMBin(v string) string     { return "php-fpm" + v }
func (h *fakeHost) PHPFPMService(v string) string { return "php" + v + "-fpm" }
func (h *fakeHost) Reload(_ context.Context, s string) error {
	h.calls = append(h.calls, "reload "+s)
	return nil
}
func (h *fakeHost) Restart(_ context.Context, s string) error {
	h.calls = append(h.calls, "restart "+s)
	return nil
}

// svcCalls returns host calls except fixlabels.
func (h *fakeHost) svcCalls() string {
	var o []string
	for _, c := range h.calls {
		if c != "fixlabels" {
			o = append(o, c)
		}
	}
	return strings.Join(o, ",")
}

type env struct {
	t    *Txn
	f    *sys.Fake
	h    *fakeHost
	a, n string
}

func setup(t *testing.T, dry bool) *env {
	t.Helper()
	d := t.TempDir()
	f := sys.NewFake()
	h := &fakeHost{}
	u := ui.New(ui.Options{DryRun: dry, LogPath: filepath.Join(d, "log"), Runner: f})
	e := &env{t: New(f, u, h, h), f: f, h: h, a: filepath.Join(d, "a.conf"), n: filepath.Join(d, "new.conf")}
	if err := os.WriteFile(e.a, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) edit(t *testing.T) {
	t.Helper()
	if err := e.t.Begin(context.Background(), e.a, e.n); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(e.a, []byte("changed"), 0o644)
	os.WriteFile(e.n, []byte("created"), 0o644)
}

func (e *env) state() string {
	a, _ := os.ReadFile(e.a)
	n, err := os.ReadFile(e.n)
	if err != nil {
		return string(a) + " absent"
	}
	return string(a) + " " + string(n)
}

func (e *env) fail(line string) {
	e.f.On(line, sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: line}, Code: 1})
}

func TestCommitNginxKeepsAndReloads(t *testing.T) {
	e := setup(t, false)
	e.edit(t)
	if err := e.t.Commit(context.Background(), false, "nginx"); err != nil {
		t.Fatal(err)
	}
	if e.state() != "changed created" || e.h.svcCalls() != "reload nginx" {
		t.Fatalf("%q %q", e.state(), e.h.svcCalls())
	}
	if !strings.Contains(strings.Join(e.h.calls, ","), "fixlabels") {
		t.Fatal("fix labels not called")
	}
}

func TestNginxRejectionRollsBack(t *testing.T) {
	e := setup(t, false)
	e.fail("nginx -t")
	e.edit(t)
	err := e.t.Commit(context.Background(), false, "nginx")
	if err == nil || !strings.Contains(err.Error(), "nginx rejected the new configuration; the change was rolled back") {
		t.Fatalf("err = %v", err)
	}
	if e.state() != "orig absent" || e.h.svcCalls() != "" {
		t.Fatalf("%q %q", e.state(), e.h.svcCalls())
	}
	if !strings.Contains(strings.Join(e.h.calls, ","), "fixlabels") {
		t.Fatal("fix labels must run on failure too")
	}
}

func TestRejectionReportsLogPathAndTail(t *testing.T) {
	d := t.TempDir()
	f := sys.NewFake()
	var errb strings.Builder
	lp := filepath.Join(d, "log")
	u := ui.New(ui.Options{LogPath: lp, Runner: f, Err: &errb})
	tx := New(f, u, &fakeHost{}, &fakeHost{})
	f.On("nginx -t", sys.Result{Stderr: []byte("nginx: [emerg] unknown directive \"bogus\"\n"), ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "nginx -t"}, Code: 1})
	a := filepath.Join(d, "a.conf")
	os.WriteFile(a, []byte("o"), 0o644)
	if err := tx.Begin(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	err := tx.Commit(context.Background(), false, "nginx")
	if err == nil || !strings.Contains(err.Error(), "(details: "+lp+")") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(errb.String(), "unknown directive") {
		t.Fatalf("Err = %q", errb.String())
	}
}

func TestRejectionWithoutLogIncludesOutput(t *testing.T) {
	f := sys.NewFake()
	u := ui.New(ui.Options{Runner: f})
	tx := New(f, u, &fakeHost{}, &fakeHost{})
	f.On("nginx -t", sys.Result{Stderr: []byte("nginx: [emerg] unknown directive \"bogus\"\n"), ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "nginx -t"}, Code: 1})
	err := tx.Commit(context.Background(), false, "nginx")
	if err == nil || !strings.Contains(err.Error(), "unknown directive") {
		t.Fatalf("err = %v", err)
	}
}

func TestCommitPHPFPMReloadsAndRestarts(t *testing.T) {
	e := setup(t, false)
	e.edit(t)
	if err := e.t.Commit(context.Background(), false, "php-fpm:8.3"); err != nil {
		t.Fatal(err)
	}
	if e.h.svcCalls() != "reload php8.3-fpm" {
		t.Fatal(e.h.svcCalls())
	}
	if got := e.f.Lines(); len(got) != 1 || got[0] != "php-fpm8.3 -t" {
		t.Fatalf("%v", got)
	}
	e = setup(t, false)
	e.edit(t)
	if err := e.t.Commit(context.Background(), true, "php-fpm:8.2"); err != nil {
		t.Fatal(err)
	}
	if e.h.svcCalls() != "restart php8.2-fpm" {
		t.Fatal(e.h.svcCalls())
	}
}

func TestPHPFPMRejectionRollsBackAll(t *testing.T) {
	e := setup(t, false)
	e.fail("php-fpm8.3 -t")
	e.edit(t)
	err := e.t.Commit(context.Background(), false, "nginx", "php-fpm:8.3")
	if err == nil || !strings.Contains(err.Error(), "PHP-FPM 8.3 rejected the new configuration; the change was rolled back") {
		t.Fatalf("err = %v", err)
	}
	if e.state() != "orig absent" || e.h.svcCalls() != "" {
		t.Fatalf("%q %q", e.state(), e.h.svcCalls())
	}
}

func TestCheckRejectionRollsBackBeforeLaterEdit(t *testing.T) {
	e := setup(t, false)
	e.fail("php-fpm8.3 -t")
	e.edit(t)
	if err := e.t.Check(context.Background(), "php-fpm:8.3"); err == nil {
		t.Fatal("want error")
	}
	if e.state() != "orig absent" {
		t.Fatal(e.state())
	}
}

func TestCheckPassKeepsChangeOpen(t *testing.T) {
	e := setup(t, false)
	e.edit(t)
	ctx := context.Background()
	if err := e.t.Check(ctx, "php-fpm:8.3"); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(e.a, []byte("later"), 0o644)
	e.fail("nginx -t")
	if err := e.t.Commit(ctx, false, "nginx"); err == nil {
		t.Fatal("want error")
	}
	if e.state() != "orig absent" {
		t.Fatal(e.state())
	}
}

func TestCommitNoTargetKeeps(t *testing.T) {
	e := setup(t, false)
	e.edit(t)
	if err := e.t.Commit(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if e.state() != "changed created" || len(e.h.calls) != 0 || len(e.f.Calls()) != 0 {
		t.Fatalf("%q %v", e.state(), e.h.calls)
	}
}

func TestRollbackRestores(t *testing.T) {
	e := setup(t, false)
	e.edit(t)
	if err := e.t.Rollback(); err != nil {
		t.Fatal(err)
	}
	if e.state() != "orig absent" {
		t.Fatal(e.state())
	}
}

func TestDryRunValidatesButDoesNotReload(t *testing.T) {
	e := setup(t, true)
	e.edit(t)
	if err := e.t.Commit(context.Background(), false, "nginx"); err != nil {
		t.Fatal(err)
	}
	if got := e.f.Lines(); len(got) != 1 || got[0] != "nginx -t" {
		t.Fatalf("%v", got)
	}
	if e.h.svcCalls() != "" {
		t.Fatal(e.h.svcCalls())
	}
}

func TestRollbackPreservesMode(t *testing.T) {
	e := setup(t, false)
	if err := os.Chmod(e.a, 0o640); err != nil {
		t.Fatal(err)
	}
	e.edit(t)
	if err := e.t.Rollback(); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(e.a)
	if st.Mode().Perm() != 0o640 {
		t.Fatalf("in-place mode %v", st.Mode())
	}
	// a file deleted after Begin comes back with its original mode
	e.edit(t)
	os.Remove(e.a)
	if err := e.t.Rollback(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(e.a)
	if err != nil || st.Mode().Perm() != 0o640 {
		t.Fatalf("recreated mode %v err %v", st, err)
	}
}

func TestSecondBeginDiscardsFirst(t *testing.T) {
	e := setup(t, false)
	e.edit(t) // snapshot of orig
	first := e.t.dir
	if err := e.t.Begin(context.Background(), e.a); err != nil { // snapshot of "changed"
		t.Fatal(err)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatal("first snapshot dir not removed")
	}
	os.WriteFile(e.a, []byte("later"), 0o644)
	if err := e.t.Rollback(); err != nil {
		t.Fatal(err)
	}
	if e.state() != "changed created" {
		t.Fatal(e.state())
	}
}

type failingReloadHost struct {
	fakeHost
	failFirst bool
}

func (h *failingReloadHost) Reload(ctx context.Context, s string) error {
	_ = h.fakeHost.Reload(ctx, s)
	if h.failFirst {
		h.failFirst = false
		return errors.New("reload boom")
	}
	return nil
}

func TestTransactNilUIAndReloadFailureRollsBackAndReapplies(t *testing.T) {
	d := t.TempDir()
	f := sys.NewFake()
	h := &failingReloadHost{failFirst: true}
	tx := New(f, nil, h, h)

	p := filepath.Join(d, "site.conf")
	if err := os.WriteFile(p, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}

	step := func() (func() error, bool, error) {
		prev, _ := os.ReadFile(p)
		if err := os.WriteFile(p, []byte("new"), 0o644); err != nil {
			return nil, false, err
		}
		return func() error { return os.WriteFile(p, prev, 0o644) }, true, nil
	}

	err := tx.Transact(context.Background(), false, []Step{step}, "nginx")
	var re *ReloadError
	if !errors.As(err, &re) {
		t.Fatalf("expected ReloadError, got %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "orig" {
		t.Fatalf("expected rollback to orig, got %q", got)
	}
	if h.svcCalls() != "reload nginx,reload nginx" {
		t.Fatalf("expected reload + reapply reload, got %q", h.svcCalls())
	}
}

func TestTransactSkipsCheckWhenUnchanged(t *testing.T) {
	f := sys.NewFake()
	h := &fakeHost{}
	tx := New(f, nil, h, h)
	noop := func() (func() error, bool, error) { return nil, false, nil }
	if err := tx.Transact(context.Background(), false, []Step{noop}, "nginx"); err != nil {
		t.Fatal(err)
	}
	if len(f.Calls()) != 0 || len(h.calls) != 0 {
		t.Fatalf("expected no checks/reloads, got runner=%v host=%v", f.Calls(), h.calls)
	}
}

type nginxOnlyHost struct{ calls []string }

func (h *nginxOnlyHost) NginxFixLabels(context.Context) error {
	h.calls = append(h.calls, "fixlabels")
	return nil
}

func (h *nginxOnlyHost) Reload(_ context.Context, s string) error {
	h.calls = append(h.calls, "reload "+s)
	return nil
}

func (h *nginxOnlyHost) Restart(_ context.Context, s string) error {
	h.calls = append(h.calls, "restart "+s)
	return nil
}

func TestNginxOnlyDistroWithoutPHPDistro(t *testing.T) {
	d := t.TempDir()
	f := sys.NewFake()
	h := &nginxOnlyHost{}
	p := filepath.Join(d, "site.conf")
	if err := os.WriteFile(p, []byte("orig"), 0o644); err != nil {
		t.Fatal(err)
	}

	tx := New(f, nil, h, h)
	if err := tx.Begin(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(context.Background(), false, "nginx"); err != nil {
		t.Fatalf("nginx commit failed: %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "new" {
		t.Fatalf("got %q, want new", got)
	}
	if strings.Join(h.calls, ",") != "fixlabels,reload nginx" {
		t.Fatalf("calls = %v", h.calls)
	}

	// Targeting php-fpm without PHPDistro must roll back and return CheckError.
	if err := tx.Begin(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := tx.Commit(context.Background(), false, "php-fpm:8.3")
	var ce *CheckError
	if !errors.As(err, &ce) || ce.Target != "php-fpm:8.3" {
		t.Fatalf("expected CheckError for php-fpm:8.3, got %v", err)
	}
	if got, _ := os.ReadFile(p); string(got) != "new" {
		t.Fatalf("expected rollback to new, got %q", got)
	}
}
