package hostlock

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A child started with GO_HOSTLOCK_HOLDER=<path> takes that lock, prints
// "ready" and then holds it until it is killed.
func TestMain(m *testing.M) {
	if path := os.Getenv("GO_HOSTLOCK_HOLDER"); path != "" {
		SetProcessOp("meow holder test")
		if _, _, err := Acquire(context.Background(), Spec{Path: path, Label: "the test lock", Rank: RankConfig}, Options{}); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Println("ready")
		time.Sleep(time.Hour)
	}
	os.Exit(m.Run())
}

func testSpec(t *testing.T) Spec {
	t.Helper()
	return Spec{Path: Path(t.TempDir(), "config"), Label: "the nginx/PHP configuration", Rank: RankConfig}
}

func mustAcquire(t *testing.T, ctx context.Context, s Spec) (context.Context, func()) {
	t.Helper()
	ctx, release, err := Acquire(ctx, s, Options{})
	if err != nil {
		t.Fatalf("Acquire(%s): %v", s.Path, err)
	}
	t.Cleanup(release)
	return ctx, release
}

func TestPathAndPresetSpecs(t *testing.T) {
	root := t.TempDir()
	if got, want := Path(root, "config"), filepath.Join(root, "var/lib/lemp/locks/config.lock"); got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
	if s := Config(root); s.Path != Path(root, "config") || s.Rank != RankConfig || s.Dir || s.Label == "" {
		t.Fatalf("Config(root) = %+v", s)
	}
	if s := State(root); s.Path != Path(root, "state") || s.Rank != RankState || s.Dir || s.Label == "" {
		t.Fatalf("State(root) = %+v", s)
	}
}

func TestLockFilePermissions(t *testing.T) {
	root := t.TempDir()
	mustAcquire(t, context.Background(), Config(root))
	st, err := os.Stat(Path(root, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("lock file mode = %v, want 0600", st.Mode().Perm())
	}
	st, err = os.Stat(filepath.Dir(Path(root, "config")))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0700 {
		t.Fatalf("lock dir mode = %v, want 0700", st.Mode().Perm())
	}
}

func TestSecondAcquireWaitsForRelease(t *testing.T) {
	s := testSpec(t)
	_, release := mustAcquire(t, WithOp(context.Background(), "meow site add example.com"), s)

	var (
		mu     sync.Mutex
		calls  int
		seen   Holder
		waited time.Duration
	)
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, rel, err := Acquire(context.Background(), s, Options{
			Wait: 10 * time.Second,
			OnWait: func(h Holder, d time.Duration) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				seen, waited = h, d
			},
		})
		if err == nil {
			rel()
		}
		done <- err
	}()

	time.Sleep(1300 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("second Acquire returned while the lock was held: %v", err)
	default:
	}
	release()
	if err := <-done; err != nil {
		t.Fatalf("second Acquire after release: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 1300*time.Millisecond {
		t.Fatalf("second Acquire returned after %v", elapsed)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Fatalf("OnWait called %d times, want 1", calls)
	}
	if seen.PID != os.Getpid() || seen.Op != "meow site add example.com" || !seen.Alive {
		t.Fatalf("OnWait holder = %+v", seen)
	}
	if waited < time.Second {
		t.Fatalf("OnWait waited = %v, want >= 1s", waited)
	}
}

func TestTimeoutNamesHolder(t *testing.T) {
	s := testSpec(t)
	mustAcquire(t, WithOp(context.Background(), "meow site add example.com"), s)

	_, _, err := Acquire(context.Background(), s, Options{Wait: 200 * time.Millisecond})
	var busy *BusyError
	if !errors.As(err, &busy) || !errors.Is(err, ErrBusy) {
		t.Fatalf("Acquire error = %v, want BusyError", err)
	}
	if busy.Holder == nil || busy.Holder.PID != os.Getpid() || busy.Holder.Op != "meow site add example.com" {
		t.Fatalf("holder = %+v", busy.Holder)
	}
	if !busy.Self {
		t.Fatal("Self = false for a lock held by this process")
	}
	msg := err.Error()
	for _, want := range []string{
		"the nginx/PHP configuration",
		"held by this process",
		`"meow site add example.com"`,
		fmt.Sprintf("pid %d", os.Getpid()),
		"gave up after 200ms",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not contain %q", msg, want)
		}
	}
}

func TestFailFastReturnsImmediately(t *testing.T) {
	s := testSpec(t)
	mustAcquire(t, context.Background(), s)

	start := time.Now()
	_, _, err := Acquire(context.Background(), s, Options{})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("Acquire error = %v, want ErrBusy", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("fail-fast Acquire took %v", elapsed)
	}
	if strings.Contains(err.Error(), "gave up") {
		t.Fatalf("fail-fast error %q mentions a wait", err)
	}
}

func TestReentryThroughContext(t *testing.T) {
	s := testSpec(t)
	ctx, _ := mustAcquire(t, context.Background(), s)
	if !Held(ctx, s.Path) {
		t.Fatal("Held = false in the acquiring ctx")
	}
	if Held(context.Background(), s.Path) {
		t.Fatal("Held = true in an unrelated ctx")
	}

	inner, innerRelease, err := Acquire(ctx, s, Options{})
	if err != nil {
		t.Fatalf("re-entrant Acquire: %v", err)
	}
	if !Held(inner, s.Path) {
		t.Fatal("Held = false after re-entry")
	}
	innerRelease()

	// Rule C: WithoutCancel keeps the token.
	if !Held(context.WithoutCancel(ctx), s.Path) {
		t.Fatal("Held = false through context.WithoutCancel")
	}
	// The outer acquisition still excludes a sibling ctx.
	if _, _, err := Acquire(context.Background(), s, Options{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("sibling Acquire after inner release = %v, want ErrBusy", err)
	}
}

func TestSiblingContextsExcludeEachOther(t *testing.T) {
	s := testSpec(t)
	parent := WithOp(context.Background(), "panel: site add example.com")
	_, release := mustAcquire(t, parent, s)

	// A sibling derived from the same parent does not carry the token.
	if _, _, err := Acquire(parent, s, Options{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("sibling Acquire = %v, want ErrBusy", err)
	}
	release()
	if _, rel, err := Acquire(parent, s, Options{}); err != nil {
		t.Fatalf("Acquire after release: %v", err)
	} else {
		rel()
	}
}

func TestReleasedTokenIsNotHeld(t *testing.T) {
	s := testSpec(t)
	ctx, release := mustAcquire(t, context.Background(), s)
	release()
	release() // idempotent
	if Held(ctx, s.Path) {
		t.Fatal("Held = true after release")
	}
	other := testSpec(t)
	other.Rank = RankSite
	if _, rel, err := Acquire(ctx, other, Options{}); err != nil {
		t.Fatalf("lower-rank Acquire after release: %v", err)
	} else {
		rel()
	}
}

func TestCancelStopsWait(t *testing.T) {
	s := testSpec(t)
	mustAcquire(t, context.Background(), s)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, _, err := Acquire(ctx, s, Options{Wait: 10 * time.Second})
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Acquire error = %v, want context.Canceled", err)
		}
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("Acquire error = %v does not name the holder", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire did not stop after cancel")
	}
}

func TestLockOrder(t *testing.T) {
	root := t.TempDir()
	site := func(domain string) Spec {
		return Spec{Path: filepath.Join(root, "site-locks", domain), Label: "site " + domain, Rank: RankSite}
	}

	t.Run("lower rank under higher", func(t *testing.T) {
		ctx, _ := mustAcquire(t, context.Background(), Config(root))
		_, _, err := Acquire(ctx, site("a.example"), Options{})
		if !errors.Is(err, ErrLockOrder) {
			t.Fatalf("Acquire = %v, want ErrLockOrder", err)
		}
	})
	t.Run("two site locks", func(t *testing.T) {
		ctx, _ := mustAcquire(t, context.Background(), site("a.example"))
		_, _, err := Acquire(ctx, site("b.example"), Options{})
		if !errors.Is(err, ErrLockOrder) {
			t.Fatalf("Acquire = %v, want ErrLockOrder", err)
		}
	})
	t.Run("in order", func(t *testing.T) {
		ctx, _ := mustAcquire(t, context.Background(), site("a.example"))
		ctx, _ = mustAcquire(t, ctx, Config(root))
		mustAcquire(t, ctx, State(root))
	})
	t.Run("helper mutex marker", func(t *testing.T) {
		ctx := MarkHelperMutex(context.Background())
		if _, _, err := Acquire(ctx, site("a.example"), Options{}); !errors.Is(err, ErrLockOrder) {
			t.Fatalf("site under helper mutex = %v, want ErrLockOrder", err)
		}
		mustAcquire(t, ctx, Config(root))
	})
}

func TestDirLockWithHolderFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "etc/meow-lemp")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s := Spec{Path: dir, Dir: true, HolderFile: Path(root, "install"), Label: "the stack installation", Rank: RankInstall}
	_, release := mustAcquire(t, WithOp(context.Background(), "meow install"), s)

	raw, err := os.ReadFile(s.HolderFile)
	if err != nil {
		t.Fatalf("holder file: %v", err)
	}
	if !strings.Contains(string(raw), `"meow install"`) {
		t.Fatalf("holder file = %s", raw)
	}

	_, _, err = Acquire(context.Background(), s, Options{})
	var busy *BusyError
	if !errors.As(err, &busy) || busy.Holder == nil || busy.Holder.Op != "meow install" {
		t.Fatalf("Acquire = %v, holder %+v", err, busy)
	}

	release()
	if _, err := os.Stat(s.HolderFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("holder file after release: %v", err)
	}
	if _, rel, err := Acquire(context.Background(), s, Options{}); err != nil {
		t.Fatalf("Acquire after release: %v", err)
	} else {
		rel()
	}
}

func TestDirLockNeedsExistingDir(t *testing.T) {
	s := Spec{Path: filepath.Join(t.TempDir(), "missing"), Dir: true, Label: "the stack installation", Rank: RankInstall}
	if _, _, err := Acquire(context.Background(), s, Options{}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Acquire = %v, want ErrNotExist", err)
	}
}

// holdRaw locks path on a raw fd and writes body as the holder record, the
// way a crashed or foreign process would leave it.
func holdRaw(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestUnknownHolder(t *testing.T) {
	cases := map[string]string{
		"dead pid":    fmt.Sprintf(`{"pid":%d,"op":"meow site add example.com","since":"2026-01-01T00:00:00Z"}`, deadPID(t)),
		"unparseable": "{not json",
		"empty":       "",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			s := testSpec(t)
			holdRaw(t, s.Path, body)
			_, _, err := Acquire(context.Background(), s, Options{})
			var busy *BusyError
			if !errors.As(err, &busy) {
				t.Fatalf("Acquire = %v, want BusyError", err)
			}
			if busy.Holder != nil && busy.Holder.Alive {
				t.Fatalf("holder = %+v, want unknown", busy.Holder)
			}
			if busy.Self {
				t.Fatal("Self = true for an unknown holder")
			}
			if !strings.Contains(err.Error(), "an unknown process") {
				t.Fatalf("error %q does not name an unknown process", err)
			}
		})
	}
}

func TestSubprocessHolder(t *testing.T) {
	s := testSpec(t)
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "GO_HOSTLOCK_HOLDER="+s.Path)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("child said %q: %v", line, err)
	}

	_, _, err = Acquire(context.Background(), s, Options{Wait: 300 * time.Millisecond})
	var busy *BusyError
	if !errors.As(err, &busy) {
		t.Fatalf("Acquire = %v, want BusyError", err)
	}
	if busy.Self || busy.Holder == nil || busy.Holder.PID != cmd.Process.Pid || !busy.Holder.Alive {
		t.Fatalf("holder = %+v self=%v, want child pid %d", busy.Holder, busy.Self, cmd.Process.Pid)
	}
	want := fmt.Sprintf(`the nginx/PHP configuration is locked by "meow holder test" (pid %d, running `, cmd.Process.Pid)
	if !strings.HasPrefix(err.Error(), want) || !strings.HasSuffix(err.Error(), "; gave up after 300ms") {
		t.Fatalf("error = %q, want prefix %q", err, want)
	}

	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if _, rel, err := Acquire(context.Background(), s, Options{Wait: 5 * time.Second}); err != nil {
		t.Fatalf("Acquire after killing the child: %v", err)
	} else {
		rel()
	}
}

func TestLockDirAncestorsStayTraversable(t *testing.T) {
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	root := t.TempDir()
	mustAcquire(t, context.Background(), Config(root))
	for rel, want := range map[string]os.FileMode{"var/lib/lemp": 0755, "var/lib/lemp/locks": 0700} {
		st, err := os.Stat(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", rel, st.Mode().Perm(), want)
		}
	}
}

func TestLooseLockDirIsTightened(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Dir(Path(root, "config"))
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	mustAcquire(t, context.Background(), Config(root))
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0700 {
		t.Fatalf("locks dir mode = %v, want 0700", st.Mode().Perm())
	}
}

func TestSymlinksAreRefused(t *testing.T) {
	t.Run("lock file", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "victim")
		if err := os.WriteFile(target, []byte("keep me"), 0644); err != nil {
			t.Fatal(err)
		}
		s := Config(root)
		if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, s.Path); err != nil {
			t.Fatal(err)
		}
		if _, rel, err := Acquire(context.Background(), s, Options{}); err == nil {
			rel()
			t.Fatal("Acquire followed a symlinked lock file")
		}
		if raw, _ := os.ReadFile(target); string(raw) != "keep me" {
			t.Fatalf("symlink target was changed to %q", raw)
		}
	})
	t.Run("locks dir", func(t *testing.T) {
		root := t.TempDir()
		elsewhere := t.TempDir()
		s := Config(root)
		if err := os.MkdirAll(filepath.Dir(filepath.Dir(s.Path)), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Dir(s.Path)); err != nil {
			t.Fatal(err)
		}
		if _, rel, err := Acquire(context.Background(), s, Options{}); err == nil {
			rel()
			t.Fatal("Acquire used a symlinked lock dir")
		}
		if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
			t.Fatalf("files created through the symlink: %v", entries)
		}
	})
	t.Run("dir lock", func(t *testing.T) {
		root := t.TempDir()
		real := filepath.Join(root, "real")
		if err := os.Mkdir(real, 0700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(root, "link")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		s := Spec{Path: link, Dir: true, Label: "the stack installation", Rank: RankInstall}
		if _, rel, err := Acquire(context.Background(), s, Options{}); err == nil {
			rel()
			t.Fatal("Acquire followed a symlinked lock dir")
		}
	})
	t.Run("lock path is a dir", func(t *testing.T) {
		s := Config(t.TempDir())
		if err := os.MkdirAll(s.Path, 0700); err != nil {
			t.Fatal(err)
		}
		if _, rel, err := Acquire(context.Background(), s, Options{}); err == nil {
			rel()
			t.Fatal("Acquire accepted a directory as a lock file")
		}
	})
}

func TestWaitingMessageNamesTheHolder(t *testing.T) {
	const label = "the nginx/PHP configuration"
	for _, c := range []struct {
		h    Holder
		want string
	}{
		{Holder{PID: 12, Op: "meow site add a.com"}, `Waiting for the nginx/PHP configuration, locked by "meow site add a.com" (pid 12)`},
		{Holder{PID: 12}, "Waiting for the nginx/PHP configuration, locked by pid 12"},
		{Holder{}, "Waiting for the nginx/PHP configuration, locked by another process"},
	} {
		if got := WaitingMessage(label, c.h); got != c.want {
			t.Errorf("WaitingMessage(%+v) = %q, want %q", c.h, got, c.want)
		}
	}
}
