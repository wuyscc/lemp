package txn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

// configBusy reports whether another holder has root's configuration lock.
func configBusy(t *testing.T, root string) bool {
	t.Helper()
	_, release, err := hostlock.Acquire(context.Background(), hostlock.Config(root), hostlock.Options{})
	if err == nil {
		release()
		return false
	}
	if !errors.Is(err, hostlock.ErrBusy) {
		t.Fatalf("probing the config lock: %v", err)
	}
	return true
}

// probeHost records whether the config lock was held at each reload.
type probeHost struct {
	fakeHost
	t        *testing.T
	root     string
	failNext bool
	held     []bool
}

func (h *probeHost) Reload(ctx context.Context, s string) error {
	_ = h.fakeHost.Reload(ctx, s)
	h.held = append(h.held, configBusy(h.t, h.root))
	if h.failNext {
		h.failNext = false
		return errors.New("reload boom")
	}
	return nil
}

func changeStep(path string) Step {
	return func() (func() error, bool, error) {
		prev, _ := os.ReadFile(path)
		if err := os.WriteFile(path, []byte("new"), 0o644); err != nil {
			return nil, false, err
		}
		return func() error { return os.WriteFile(path, prev, 0o644) }, true, nil
	}
}

func TestConfigLockIsHeldUntilEveryExit(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error
		ok   bool
	}{
		{"commit", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			if err := tx.Begin(ctx, file); err != nil {
				t.Fatal(err)
			}
			during()
			return tx.Commit(ctx, false, "nginx")
		}, true},
		{"rollback", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			if err := tx.Begin(ctx, file); err != nil {
				t.Fatal(err)
			}
			during()
			return tx.Rollback()
		}, true},
		{"rejected check", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			f.On("nginx -t", sys.Result{ExitCode: 1}, &sys.ExitError{Cmd: sys.Cmd{Name: "nginx"}, Code: 1})
			if err := tx.Begin(ctx, file); err != nil {
				t.Fatal(err)
			}
			during()
			return tx.Commit(ctx, false, "nginx")
		}, false},
		{"passing check then commit", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			if err := tx.Begin(ctx, file); err != nil {
				t.Fatal(err)
			}
			if err := tx.Check(ctx, "nginx"); err != nil {
				t.Fatal(err)
			}
			during() // a passing Check keeps the lock
			return tx.Commit(ctx, false, "nginx")
		}, true},
		{"no change", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			noop := func() (func() error, bool, error) { during(); return nil, false, nil }
			return tx.Transact(ctx, false, []Step{noop}, "nginx")
		}, true},
		{"failed step", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			boom := func() (func() error, bool, error) { during(); return nil, false, errors.New("boom") }
			return tx.Transact(ctx, false, []Step{changeStep(file), boom}, "nginx")
		}, false},
		{"failed reload", func(t *testing.T, tx *Txn, f *sys.Fake, h *probeHost, file string, during func()) error {
			h.failNext = true
			step := func() (func() error, bool, error) { during(); return changeStep(file)() }
			err := tx.Transact(ctx, false, []Step{step}, "nginx")
			if len(h.held) != 2 || !h.held[0] || !h.held[1] {
				t.Fatalf("config lock held at reload and re-apply = %v, want both", h.held)
			}
			return err
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "site.conf")
			if err := os.WriteFile(file, []byte("orig"), 0o644); err != nil {
				t.Fatal(err)
			}
			f := sys.NewFake()
			h := &probeHost{t: t, root: root}
			tx := New(f, nil, h, h).WithLock(root)
			checked := false
			during := func() {
				checked = true
				if !configBusy(t, root) {
					t.Fatal("config lock is free during the transaction")
				}
			}
			err := tc.run(t, tx, f, h, file, during)
			if (err == nil) != tc.ok {
				t.Fatalf("err = %v, want ok=%v", err, tc.ok)
			}
			if !checked {
				t.Fatal("the transaction never ran the probe")
			}
			if configBusy(t, root) {
				t.Fatal("config lock still held after the transaction ended")
			}
		})
	}
}

func TestLockingIsOffUntilWithLock(t *testing.T) {
	h := &fakeHost{}
	tx := New(sys.NewFake(), nil, h, h)
	if tx.Locking() {
		t.Fatal("New turned locking on")
	}
	if !tx.WithLock(t.TempDir()).Locking() {
		t.Fatal("WithLock left locking off")
	}
}

func TestDryRunTakesNoLock(t *testing.T) {
	root := t.TempDir()
	h := &fakeHost{}
	u := ui.New(ui.Options{DryRun: true, Runner: sys.NewFake()})
	tx := New(sys.NewFake(), u, h, h).WithLock(root).WithDryRun(true)
	if err := tx.Begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if configBusy(t, root) {
		t.Fatal("a dry run took the config lock")
	}
}

func TestDryRunIsSetOnTheTxnNotReadFromTheUI(t *testing.T) {
	root := t.TempDir()
	h := &fakeHost{}
	u := ui.New(ui.Options{DryRun: true, Runner: sys.NewFake()})
	tx := New(sys.NewFake(), u, h, h).WithLock(root)
	if err := tx.Begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if !configBusy(t, root) {
		t.Fatal("a Txn without WithDryRun skipped the config lock because its UI is in dry-run mode")
	}
}

func TestBusyConfigLockNamesTheHolder(t *testing.T) {
	root := t.TempDir()
	_, release, err := hostlock.Acquire(hostlock.WithOp(context.Background(), "meow site add other.com"), hostlock.Config(root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	h := &fakeHost{}
	tx := New(sys.NewFake(), nil, h, h).WithLock(root).
		WithLockWait(func(context.Context) time.Duration { return 50 * time.Millisecond })

	err = tx.Begin(context.Background())
	var busy *hostlock.BusyError
	if !errors.As(err, &busy) || !strings.Contains(err.Error(), `"meow site add other.com"`) {
		t.Fatalf("Begin = %v, want busy naming the holder", err)
	}
	if err := tx.Transact(context.Background(), false, nil, "nginx"); !errors.Is(err, hostlock.ErrBusy) {
		t.Fatalf("Transact = %v, want busy", err)
	}
	if tx.dir != "" {
		t.Fatal("a busy Begin left a snapshot open")
	}
}

func TestLockReentersForBegin(t *testing.T) {
	root := t.TempDir()
	h := &fakeHost{}
	tx := New(sys.NewFake(), nil, h, h).WithLock(root).
		WithLockWait(func(context.Context) time.Duration { return 0 })
	ctx, unlock, err := tx.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Begin(ctx); err != nil {
		t.Fatalf("Begin under Lock: %v", err)
	}
	if err := tx.Commit(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !configBusy(t, root) {
		t.Fatal("ending the transaction released the outer Lock")
	}
	unlock()
	if configBusy(t, root) {
		t.Fatal("config lock held after unlock")
	}
}

// orderLog records runner and service calls from several transactions.
type orderLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *orderLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
}

type orderRunner struct {
	log  *orderLog
	name string
}

func (r orderRunner) Run(_ context.Context, c sys.Cmd) (sys.Result, error) {
	r.log.add(r.name + ": " + c.String())
	return sys.Result{}, nil
}

type orderHost struct {
	log  *orderLog
	name string
}

func (h orderHost) NginxFixLabels(context.Context) error { return nil }
func (h orderHost) PHPFPMBin(v string) string            { return "php-fpm" + v }
func (h orderHost) PHPFPMService(v string) string        { return "php" + v + "-fpm" }
func (h orderHost) Reload(_ context.Context, s string) error {
	h.log.add(h.name + ": reload " + s)
	return nil
}
func (h orderHost) Restart(_ context.Context, s string) error {
	h.log.add(h.name + ": restart " + s)
	return nil
}

func TestConcurrentTransactionsCheckOnlyAfterTheFirstCommits(t *testing.T) {
	root := t.TempDir()
	log := &orderLog{}
	newTxn := func(name string) *Txn {
		return New(orderRunner{log, name}, nil, orderHost{log, name}, orderHost{log, name}).WithLock(root)
	}
	first, second := newTxn("first"), newTxn("second")
	a, b := filepath.Join(root, "a.conf"), filepath.Join(root, "b.conf")

	ctx := context.Background()
	if err := first.Begin(ctx, a); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- second.Transact(ctx, false, []Step{changeStep(b)}, "nginx")
	}()
	time.Sleep(200 * time.Millisecond) // the second txn is now waiting for the lock
	if err := os.WriteFile(a, []byte("first"), 0o644); err != nil {
		t.Fatal(err)
	}
	log.add("first: wrote a.conf")
	if err := first.Commit(ctx, false, "nginx"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	want := []string{
		"first: wrote a.conf",
		"first: nginx -t",
		"first: reload nginx",
		"second: nginx -t",
		"second: reload nginx",
	}
	if strings.Join(log.lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("calls:\n%s\nwant:\n%s", strings.Join(log.lines, "\n"), strings.Join(want, "\n"))
	}
}
