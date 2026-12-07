package php

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"meow/internal/core/distro"
	"meow/internal/core/osinfo"
	"meow/internal/core/sys"
)

const debPool = "[www]\n; Unix user/group of processes\nuser = www-data\ngroup = www-data\nlisten = /run/php/php8.3-fpm.sock\nlisten.owner = www-data\nlisten.group = www-data\n;listen.mode = 0660\npm = dynamic\n"
const debPoolWant = "[www]\n; Unix user/group of processes\nuser = nginx\ngroup = nginx\nlisten = /run/php/php8.3-fpm.sock\nlisten.owner = nginx\nlisten.group = nginx\n;listen.mode = 0660\npm = dynamic\n"
const remiPool = "[www]\nuser = apache\ngroup = apache\nlisten = /run/php-fpm/www.sock\nlisten.acl_users = apache,nginx\nlisten.acl_groups = apache\n;listen.owner = nobody\n;listen.group = nobody\n;listen.mode = 0660\n"
const remiPoolWant = "[www]\nuser = nginx\ngroup = nginx\nlisten = /run/php-fpm/www.sock\n;listen.acl_users = apache,nginx\n;listen.acl_groups = apache\nlisten.owner = nginx\nlisten.group = nginx\n;listen.mode = 0660\n"

const pool = "etc/php/8.3/fpm/pool.d/www.conf"

var installLines = []string{
	"stub repo", "stub exists php8.3-fpm", "stub install 8.3", "stub post 8.3",
	"/usr/sbin/php-fpm8.3 -t", "systemctl enable --now php8.3-fpm", "systemctl restart php8.3-fpm",
}

func TestInstallDebian(t *testing.T) {
	e := newEnv(t, false)
	e.write(t, pool, debPool, 0o644)
	must(t, e.inst.Install(context.Background(), "8.3"))
	eq(t, "lines", e.f.Lines(), installLines)
	eq(t, "pool", e.read(t, pool), debPoolWant)
	eq(t, "orig", e.read(t, pool+".orig"), debPool)
	eq(t, "install ini", e.read(t, confD+"99-lemp.ini"), "; managed by lemp\nupload_max_filesize = 64M\npost_max_size = 72M\nmax_execution_time = 60\nmax_input_time = 60\nmemory_limit = 256M\n")
}

func TestInstallRemiACL(t *testing.T) {
	e := newEnv(t, false)
	e.write(t, pool, remiPool, 0o640)
	must(t, e.inst.Install(context.Background(), "8.3"))
	eq(t, "pool", e.read(t, pool), remiPoolWant)
	st, _ := os.Stat(e.path(pool))
	eq(t, "mode kept", st.Mode().Perm(), os.FileMode(0o640))
}

func TestInstallTwiceIdempotent(t *testing.T) {
	e := newEnv(t, false)
	e.write(t, pool, remiPool, 0o644)
	must(t, e.inst.Install(context.Background(), "8.3"))
	first := e.read(t, pool)
	must(t, e.inst.Install(context.Background(), "8.3"))
	eq(t, "pool unchanged", e.read(t, pool), first)
	eq(t, "orig is the first-run original", e.read(t, pool+".orig"), remiPool)
	eq(t, "lines twice", e.f.Lines(), append(append([]string{}, installLines...), installLines...))
}

func TestInstallBadVersionBeforeAnyCommand(t *testing.T) {
	e := newEnv(t, false)
	for _, v := range []string{"", "8", "8.", "8.3.1", "x.3", "../8.3", "8.3\n", "10.1"} {
		if err := e.inst.Install(context.Background(), v); err == nil || !strings.HasPrefix(err.Error(), "Bad PHP version: ") {
			t.Errorf("%q: %v", v, err)
		}
	}
	eq(t, "no commands", e.f.Lines(), []string{})
}

func TestInstallNotAvailable(t *testing.T) {
	e := newEnv(t, false)
	e.d.exists = false
	e.inst.D = e.d
	err := e.inst.Install(context.Background(), "9.9")
	if err == nil || err.Error() != "PHP 9.9 is not available for debian 12." {
		t.Fatalf("err = %v", err)
	}
	eq(t, "stopped after the probe", e.f.Lines(), []string{"stub repo", "stub exists php9.9-fpm"})
}

func TestInstallFpmTestFailure(t *testing.T) {
	e := newEnv(t, false)
	e.write(t, pool, debPool, 0o644)
	e.f.On("/usr/sbin/php-fpm8.3 -t", sys.Result{}, errors.New("exit 1"))
	err := e.inst.Install(context.Background(), "8.3")
	if err == nil || !strings.Contains(err.Error(), "Testing the PHP-FPM configuration") {
		t.Fatalf("err = %v", err)
	}
	eq(t, "no enable", e.f.Lines()[len(e.f.Lines())-1], "/usr/sbin/php-fpm8.3 -t")
}

func TestInstallMissingPoolNamesStep(t *testing.T) {
	e := newEnv(t, false)
	err := e.inst.Install(context.Background(), "8.3")
	if err == nil || !strings.Contains(err.Error(), "edit php-fpm pool") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}

func TestInstallDryRunTouchesNothing(t *testing.T) {
	e := newEnv(t, true)
	e.write(t, pool, debPool, 0o644)
	must(t, e.inst.Install(context.Background(), "8.3"))
	eq(t, "preview only: nothing executed", e.f.Lines(), []string{})
	eq(t, "pool unchanged", e.read(t, pool), debPool)
	eq(t, "no orig", e.exists(pool+".orig"), false)
	eq(t, "no ini", e.exists(confD+"99-lemp.ini"), false)
}

func TestPoolEditNoTrailingNewline(t *testing.T) {
	eq(t, "kept", editPoolText("; user = x\nfoo = 1"), "user = nginx\nfoo = 1")
	eq(t, "not a user line", editPoolText("username = x\n;  group=y\n"), "username = x\ngroup = nginx\n")
}

// A fresh server in dry-run: the repo is only previewed, so the availability
// probe must not run (and fail) for real.
func TestInstallDryRunRealDebianDistroFreshServer(t *testing.T) {
	e := newEnv(t, true)
	e.f.On("apt-cache policy php8.3-fpm", sys.Result{}, errors.New("exit 1"))
	d, err := distro.New(distro.Options{
		Info:   osinfo.Info{ID: "debian", Version: "12", Family: "debian"},
		Root:   e.root,
		Runner: e.f,
		UI:     e.u,
	})
	if err != nil {
		t.Fatal(err)
	}
	inst := e.inst
	inst.D = d
	inst.Ini = Ini{D: d, Root: e.root}
	if err := inst.Install(context.Background(), "8.3"); err != nil {
		t.Fatalf("dry-run install: %v", err)
	}
	for _, l := range e.f.Lines() { // only read-only probes may run
		if !strings.HasPrefix(l, "apt-cache policy ") {
			t.Errorf("mutating command in dry-run: %q", l)
		}
	}
}

func TestInstallCancelledIsNotUnavailable(t *testing.T) {
	e := newEnv(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	e.d.exists = false
	e.inst.D = cancelOnExists{e.d, cancel}
	err := e.inst.Install(ctx, "8.3")
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "not available") {
		t.Fatalf("err = %v", err)
	}
}

type cancelOnExists struct {
	stubDistro
	cancel context.CancelFunc
}

func (c cancelOnExists) PkgExists(ctx context.Context, p string) bool {
	c.cancel()
	return false
}

type fullStubDistro struct {
	stubDistro
	extErr map[string]error
}

func (s fullStubDistro) PkgInstall(ctx context.Context, _ string, pkgs ...string) error {
	return s.mark(ctx, "pkg-install "+strings.Join(pkgs, " "))
}

func (s fullStubDistro) PkgRemove(ctx context.Context, _ string, pkgs ...string) error {
	return s.mark(ctx, "pkg-remove "+strings.Join(pkgs, " "))
}

func (s fullStubDistro) PHPExtPkg(_ context.Context, ver, ext string) (string, error) {
	if err := s.extErr[ext]; err != nil {
		return "", err
	}
	return "php" + ver + "-" + ext, nil
}

func (s fullStubDistro) PHPCLI(ver string) string { return "php" + ver }

func TestRemove(t *testing.T) {
	e := newEnv(t, false)
	e.inst.D = fullStubDistro{stubDistro: e.d}
	must(t, e.inst.Remove(context.Background(), "8.2"))
	eq(t, "remove lines", e.f.Lines(), []string{
		"systemctl disable --now php8.2-fpm",
		"stub pkg-remove php8.2-fpm",
	})

	if err := e.inst.Remove(context.Background(), "bad"); err == nil || !strings.HasPrefix(err.Error(), "Bad PHP version: ") {
		t.Fatalf("err = %v", err)
	}
}

func TestListExt(t *testing.T) {
	e := newEnv(t, false)
	e.inst.D = fullStubDistro{stubDistro: e.d}
	e.f.On("php8.3 -m", sys.Result{Stdout: []byte("[PHP Modules]\nxml\nCore\n\nredis\nCore\n\n[Zend Modules]\nZend OPcache\n")}, nil)
	got, err := e.inst.ListExt(context.Background(), "8.3")
	must(t, err)
	eq(t, "modules", got, []string{"Core", "redis", "xml"})

	e.f.On("php8.2 -m", sys.Result{}, errors.New("not found"))
	if _, err := e.inst.ListExt(context.Background(), "8.2"); err == nil {
		t.Fatal("expected error")
	}
}

func TestAddAndRemoveExt(t *testing.T) {
	e := newEnv(t, false)
	e.inst.D = fullStubDistro{
		stubDistro: e.d,
		extErr:     map[string]error{"missing": errors.New("not found")},
	}

	// Resolution error aborts before any install
	if err := e.inst.AddExt(context.Background(), "8.3", []string{"redis", "missing"}); err == nil {
		t.Fatal("expected error for missing ext")
	}
	eq(t, "no commands on resolution failure", e.f.Lines(), []string{})

	// AddExt installs deduplicated packages and restarts FPM
	must(t, e.inst.AddExt(context.Background(), "8.3", []string{"redis", "imagick", "redis"}))
	eq(t, "add ext lines", e.f.Lines(), []string{
		"stub pkg-install php8.3-redis php8.3-imagick",
		"systemctl restart php8.3-fpm",
	})

	// RemoveExt removes packages and restarts FPM
	must(t, e.inst.RemoveExt(context.Background(), "8.3", []string{"redis"}))
	eq(t, "remove ext lines", e.f.Lines()[2:], []string{
		"stub pkg-remove php8.3-redis",
		"systemctl restart php8.3-fpm",
	})
}
