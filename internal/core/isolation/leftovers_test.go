package isolation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

const killLine = `sh -c [ "$(id -u)" = "$1" ] && kill -9 -1 sh 990`

// A removed site may have been hacked: what it left running must not carry
// over to the next account of its UID, whatever state the site is in.
func TestRemoveKillsTheProcessesOfAnActiveSite(t *testing.T) {
	h := newFakeHost(t)
	e, p := h.provision(t)
	if err := h.provisioner().Activate(e.Domain); err != nil {
		t.Fatal(err)
	}
	proc := fakeProc(t, h.root, 100, e.UID, "S (sleeping)")
	pr := h.provisioner()
	pr.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		res, err := h.Run(ctx, c)
		if c.Name == "sh" {
			_ = os.RemoveAll(proc)
			return res, &sys.ExitError{Cmd: c, Code: 1}
		}
		return res, err
	})
	n := len(h.Lines())
	if err := pr.Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	lines := h.since(n)
	kill := slices.Index(lines, killLine)
	back := slices.Index(lines, "chown -R root:root "+p.Base)
	del := slices.Index(lines, "userdel "+e.User)
	// Handing the files back while the user can still write would miss some.
	if kill < 0 || back < kill || del < back {
		t.Errorf("commands:\n%s", strings.Join(lines, "\n"))
	}
	assertNotRegistered(t, h.root)
}

// userdel succeeds while the user still has processes, which the next account
// of the UID would then own.
func TestRemoveKeepsTheAccountWhileItsProcessesRun(t *testing.T) {
	h := newFakeHost(t)
	e, _ := h.provision(t)
	if err := h.provisioner().Activate(e.Domain); err != nil {
		t.Fatal(err)
	}
	fakeProc(t, h.root, 4242, e.UID, "S (sleeping)")
	err := h.provisioner().Remove(context.Background(), testDomain)
	if err == nil || !strings.Contains(err.Error(), "4242") || !strings.Contains(err.Error(), "run the command again") {
		t.Fatalf("err = %v", err)
	}
	if h.ran("userdel") || h.accounts[e.User] != e.UID {
		t.Errorf("account deleted: %v", h.Lines())
	}
	if _, ok, err := RegistryAt(h.root).Get(testDomain); err != nil || !ok {
		t.Errorf("entry dropped: %v", err)
	}
}

// A provisioning entry left by an interrupted add is removed the same way.
func TestProvisionAgainKillsWhatTheInterruptedRunLeft(t *testing.T) {
	h := newFakeHost(t)
	h.provision(t)
	n := len(h.Lines())
	h.provision(t)
	lines := h.since(n)
	if k, d := slices.Index(lines, killLine), slices.Index(lines, "userdel s_a_example_com_e6d88828f9"); k < 0 || d < k {
		t.Errorf("commands:\n%s", strings.Join(lines, "\n"))
	}
}

func TestUndoKillsBeforeUserdel(t *testing.T) {
	h := newFakeHost(t)
	h.labelErr = errors.New("boom")
	if _, _, err := h.provisioner().Provision(context.Background(), testDomain, ""); err == nil {
		t.Fatal("Provision succeeded")
	}
	lines := h.Lines()
	if k, d := slices.Index(lines, killLine), slices.Index(lines, "userdel s_a_example_com_e6d88828f9"); k < 0 || d < k {
		t.Errorf("commands:\n%s", strings.Join(lines, "\n"))
	}
}

// The account must outlive its pool, or PHP-FPM stops every site of that
// version.
func TestRemoveKeepsTheAccountWhileAPoolNamesIt(t *testing.T) {
	h := newFakeHost(t)
	e, _ := h.provision(t)
	pr := h.provisioner()
	pr.Pools = func(domain string) ([]string, error) {
		if domain != testDomain {
			t.Errorf("Pools(%q)", domain)
		}
		return []string{"/etc/php/8.3/fpm/pool.d/meow-a.example.com.conf"}, nil
	}
	err := pr.Remove(context.Background(), testDomain)
	if err == nil || !strings.Contains(err.Error(), "meow-a.example.com.conf") {
		t.Fatalf("err = %v", err)
	}
	if h.ran("userdel") || h.accounts[e.User] != e.UID {
		t.Errorf("account deleted: %v", h.Lines())
	}
	if _, ok, _ := RegistryAt(h.root).Get(testDomain); !ok {
		t.Error("entry dropped")
	}
}

// leftoverHost is a provisioned site whose UID is the test's own, so that the
// files the test makes belong to the site's user.
func leftoverHost(t *testing.T) (*fakeHost, Entry) {
	t.Helper()
	h := newFakeHost(t)
	e, _ := h.provision(t)
	e.UID = os.Getuid()
	h.accounts[e.User] = e.UID
	if err := RegistryAt(h.root).Put(e); err != nil {
		t.Fatal(err)
	}
	return h, e
}

func mkdirMode(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, mode); err != nil {
		t.Fatal(err)
	}
}

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// The crontab of a deleted user stays in cron's spool, and cron runs it again
// for the next account of the name. at keeps its jobs by UID.
func TestRemoveDropsTheCrontabAndAtJobsFirst(t *testing.T) {
	h, e := leftoverHost(t)
	at := filepath.Join(h.root, "var/spool/cron/atjobs")
	mkdirMode(t, at, os.ModeSticky|0o770)
	crontab := filepath.Join(h.root, "var/spool/cron/crontabs", e.User)
	rhelCrontab := filepath.Join(h.root, "var/spool/cron", e.User)
	job := filepath.Join(at, "a0000101a2b3c4")
	for _, f := range []string{crontab, rhelCrontab, job} {
		touch(t, f)
	}
	// Another user's crontab, and a directory that happens to have a user's name.
	other := filepath.Join(h.root, "var/spool/cron/crontabs/someone")
	touch(t, other)
	pr := h.provisioner()
	pr.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		if c.Name == "sh" && (exists(crontab) || exists(rhelCrontab) || exists(job)) {
			t.Error("killed before the schedules were dropped")
		}
		return h.Run(ctx, c)
	})
	if err := pr.Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{crontab, rhelCrontab, job} {
		if exists(f) {
			t.Errorf("%s is left", f)
		}
	}
	if !exists(other) || !exists(at) {
		t.Error("removed what is not the user's")
	}
}

// Only the user's own top-level entries go; symlinks are removed, never
// followed.
func TestRemoveDropsTheUsersTempFiles(t *testing.T) {
	h, _ := leftoverHost(t)
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret")
	touch(t, secret)
	for _, d := range []string{"tmp", "var/tmp", "dev/shm"} {
		mkdirMode(t, filepath.Join(h.root, d), os.ModeSticky|0o777)
	}
	private := filepath.Join(h.root, "tmp/systemd-private-abc-php8.4-fpm.service-xyz")
	mkdirMode(t, private, 0o700)
	mkdirMode(t, filepath.Join(private, "tmp"), os.ModeSticky|0o777)
	var gone []string
	for _, f := range []string{"tmp/sess", "var/tmp/x", "dev/shm/seg", "tmp/dir/deep/file", filepath.Join(filepath.Base(private), "tmp/f")} {
		if strings.HasPrefix(f, "systemd-private") {
			f = "tmp/" + f
		}
		touch(t, filepath.Join(h.root, f))
		gone = append(gone, filepath.Join(h.root, f))
	}
	for link, target := range map[string]string{"tmp/link": outside, "tmp/dir/deep/link": outside, "dev/shm/flink": secret} {
		if err := os.Symlink(target, filepath.Join(h.root, link)); err != nil {
			t.Fatal(err)
		}
		gone = append(gone, filepath.Join(h.root, link))
	}
	if err := h.provisioner().Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	for _, f := range gone {
		if exists(f) {
			t.Errorf("%s is left", f)
		}
	}
	// The private directory is root's on a host; here it is the test's, so
	// the pass over tmp takes it too.
	if !exists(secret) || !exists(filepath.Join(h.root, "tmp")) {
		t.Error("removed something outside the user's entries")
	}
}

func TestRemoveKeepsTempFilesOfOthers(t *testing.T) {
	h, e := leftoverHost(t)
	e.UID = os.Getuid() + 1 // the files below are not this user's
	h.accounts[e.User] = e.UID
	if err := RegistryAt(h.root).Put(e); err != nil {
		t.Fatal(err)
	}
	mkdirMode(t, filepath.Join(h.root, "tmp"), os.ModeSticky|0o777)
	mine := filepath.Join(h.root, "tmp/theirs")
	touch(t, mine)
	if err := h.provisioner().Remove(context.Background(), testDomain); err != nil {
		t.Fatal(err)
	}
	if !exists(mine) {
		t.Error("removed another user's file")
	}
}

// Others could swap entries in a directory that is writable and not sticky.
func TestRemoveOwnedRefusesAnUnsafeDirectory(t *testing.T) {
	dir := t.TempDir()
	mkdirMode(t, dir, 0o777)
	f := filepath.Join(dir, "f")
	touch(t, f)
	if err := removeOwned(dir, os.Getuid(), true); err == nil {
		t.Error("no error")
	}
	if !exists(f) {
		t.Error("removed a file")
	}
}
