package isolation

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
)

// modeOf returns the permission and setgid bits of path, not following a link.
func modeOf(t *testing.T, path string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode() & (fs.ModePerm | fs.ModeSetgid | fs.ModeSetuid | fs.ModeSticky)
}

func mustWrite(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, nil, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func TestChmodTree(t *testing.T) {
	code, outside := t.TempDir(), t.TempDir()
	probe := filepath.Join(outside, "setgid")
	if err := os.Mkdir(probe, 0o700); err != nil {
		t.Fatal(err)
	}
	// Some temporary directories silently clear setgid. Probe the filesystem
	// independently so supported filesystems still require the bit.
	if err := os.Chmod(probe, 0o750|fs.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	dirMode := 0o750 | (modeOf(t, probe) & fs.ModeSetgid)

	secret := filepath.Join(outside, "secret")
	mustWrite(t, secret, 0o600)
	if err := os.Chmod(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(code, "a", "b")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(sub, "index.php")
	mustWrite(t, deep, 0o777)
	for link, target := range map[string]string{"file": secret, "dir": outside, "dangling": "/nowhere"} {
		if err := os.Symlink(target, filepath.Join(sub, link)); err != nil {
			t.Fatal(err)
		}
	}
	fifo := filepath.Join(code, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- chmodTree(code, 0o2750, 0o640) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("chmodTree blocked")
	}
	for path, want := range map[string]fs.FileMode{
		code: dirMode, filepath.Join(code, "a"): dirMode, sub: dirMode,
		deep: 0o640, fifo: 0o600, secret: 0o600, outside: 0o700,
	} {
		if got := modeOf(t, path); got != want {
			t.Errorf("%s mode = %v, want %v", path, got, want)
		}
	}
}

func TestChmodTreeRefusesALink(t *testing.T) {
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "code")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := chmodTree(link, 0o2750, 0o640); err == nil {
		t.Error("expected an error")
	}
	if got := modeOf(t, outside); got != 0o700 {
		t.Errorf("target mode = %v", got)
	}
}

// The site keeps swapping its files and directories for links to elsewhere
// while root walks them.
func TestChmodTreeDuringSwaps(t *testing.T) {
	code, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "f")
	mustWrite(t, secret, 0o600)
	if err := os.Chmod(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	// Many entries, each a link about half of the time.
	var files, dirs []string
	for i := range 8 {
		files = append(files, filepath.Join(code, fmt.Sprint("f", i)))
		dirs = append(dirs, filepath.Join(code, fmt.Sprint("d", i)))
		mustWrite(t, files[i], 0o600)
		if err := os.Mkdir(dirs[i], 0o700); err != nil {
			t.Fatal(err)
		}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	spare := t.TempDir() // outside the walk, on the same filesystem
	swap := func(path, target string) {
		defer wg.Done()
		real, link := filepath.Join(spare, filepath.Base(path)), filepath.Join(spare, filepath.Base(path)+".link")
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Rename(path, real)
			_ = os.Symlink(target, link)
			_ = os.Rename(link, path)
			runtime.Gosched()
			_ = os.Rename(path, link)
			_ = os.Rename(real, path)
			_ = os.Remove(link)
			runtime.Gosched()
		}
	}
	for i := range files {
		wg.Add(2)
		go swap(files[i], secret)
		go swap(dirs[i], outside)
	}
	for start := time.Now(); time.Since(start) < 2*time.Second; {
		if err := chmodTree(code, 0o2750, 0o640); err != nil {
			t.Error(err)
			break
		}
		if modeOf(t, secret) != 0o600 || modeOf(t, outside) != 0o700 {
			break
		}
	}
	close(stop)
	wg.Wait()
	if got := modeOf(t, outside); got != 0o700 {
		t.Errorf("outside mode = %v", got)
	}
	if got := modeOf(t, secret); got != 0o600 {
		t.Errorf("secret mode = %v", got)
	}
}
