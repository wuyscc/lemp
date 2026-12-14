package state

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"meow/internal/core/hostlock"
)

func newStore(t *testing.T) Store {
	t.Helper()
	return Store{
		Root:    t.TempDir(),
		Version: "test",
		Now:     func() time.Time { return time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC) },
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func testPHP() PHP {
	return PHP{
		Ver:        "8.3",
		FPMService: "php8.3-fpm",
		FPMBin:     "/usr/sbin/php-fpm8.3",
		PoolDir:    "/etc/php/8.3/fpm/pool.d",
		IniDir:     "/etc/php/8.3/fpm/conf.d",
		SockDir:    "/run/php",
	}
}

func TestStorePaths(t *testing.T) {
	s := newStore(t)
	if s.File() != filepath.Join(s.Root, "etc/meow-lemp/state") {
		t.Fatal(s.File())
	}
	if s.EnvFile() != filepath.Join(s.Root, "etc/lemp/env.json") {
		t.Fatal(s.EnvFile())
	}
	if (Store{}).File() != "/etc/meow-lemp/state" {
		t.Fatal("empty root")
	}
}

func TestGetWithoutFile(t *testing.T) {
	if v := newStore(t).Get("version"); v != "" {
		t.Fatalf("got %q", v)
	}
}

func TestWriteInstalled(t *testing.T) {
	s := newStore(t)
	if err := s.WriteInstalled(true); err != nil {
		t.Fatal(err)
	}
	if exists(s.File()) {
		t.Fatal("dry run wrote file")
	}
	if err := s.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	want := "installed=2026-12-05\nversion=test\n"
	if got := read(t, s.File()); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if s.Get("version") != "test" {
		t.Fatal("get")
	}
}

func TestSet(t *testing.T) {
	s := newStore(t)
	if err := s.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("acme_email", "a@example.com"); err != nil {
		t.Fatal(err)
	}
	if s.Get("acme_email") != "a@example.com" {
		t.Fatal("append")
	}
	if err := s.Set("acme_email", "b@example.com"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(read(t, s.File()), "acme_email="); n != 1 || s.Get("acme_email") != "b@example.com" {
		t.Fatalf("replace: %d", n)
	}
	if s.Get("version") != "test" {
		t.Fatal("other keys kept")
	}
}

func TestUnsetAndFilePath(t *testing.T) {
	s := Store{Root: t.TempDir(), FilePath: filepath.Join(t.TempDir(), "custom-state")}
	if err := s.Unset("acme_email"); err != nil {
		t.Fatalf("unset missing file: %v", err)
	}
	if err := s.Set("version", "test"); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("acme_email", "a@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.Unset("missing"); err != nil {
		t.Fatal(err)
	}
	if s.Get("acme_email") != "a@example.com" || s.Get("version") != "test" {
		t.Fatal("existing keys lost after unsetting missing key")
	}
	if err := s.Unset("acme_email"); err != nil {
		t.Fatal(err)
	}
	if s.Get("acme_email") != "" {
		t.Fatalf("acme_email still set: %q", s.Get("acme_email"))
	}
	if s.Get("version") != "test" {
		t.Fatal("other keys lost after unset")
	}
	if err := s.Unset("version"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, s.File()); got != "" {
		t.Fatalf("expected empty file after unsetting last key, got %q", got)
	}
}

func TestWriteEnvExactAndOldEnvWithSitesRootLoads(t *testing.T) {
	s := newStore(t)
	in := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: s.Root + "/nginx",
		WebUser: "nginx", DBEngine: "mariadb", DBService: "mariadb", PHP: []PHP{testPHP()}}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	p := `{"ver":"8.3","fpm_service":"php8.3-fpm","fpm_bin":"/usr/sbin/php-fpm8.3","pool_dir":"/etc/php/8.3/fpm/pool.d","ini_dir":"/etc/php/8.3/fpm/conf.d","sock_dir":"/run/php"}`
	want := `{"family":"debian","os":"debian 12","nginx_conf_dir":"` + s.Root + `/nginx","web_user":"nginx","php":[` + p + `],"db":{"engine":"mariadb","service":"mariadb"}}`
	got := strings.TrimSuffix(read(t, s.EnvFile()), "\n")
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(got, "sites_root") {
		t.Fatal("env.json must not contain sites_root")
	}

	// An old env.json containing sites_root still loads cleanly.
	old := `{"family":"debian","os":"debian 12","nginx_conf_dir":"/etc/nginx","sites_root":"/srv/old","web_user":"nginx","php":[],"db":null}` + "\n"
	if err := os.WriteFile(s.EnvFile(), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	e, err := s.LoadEnv()
	if err != nil {
		t.Fatalf("old env.json failed to load: %v", err)
	}
	if e.Family != "debian" || e.WebUser != "nginx" {
		t.Fatalf("unexpected env: %+v", e)
	}
}

func TestUpdatePHP(t *testing.T) {
	s := newStore(t)
	if err := os.MkdirAll(filepath.Dir(s.EnvFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.EnvFile(), []byte(`{"family":"debian","os":"debian 12","nginx_conf_dir":"/etc/nginx","web_user":"nginx","php":[{"ver":"8.3"},{"ver":"8.2"}],"db":{"engine":"mysql","service":"mysql"}}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	env, err := s.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpdatePHP(env, env.PHP[:1]); err != nil {
		t.Fatal(err)
	}
	reloaded, err := s.LoadEnv()
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.PHP) != 1 || reloaded.PHP[0].Ver != "8.3" {
		t.Fatalf("reloaded = %+v", reloaded)
	}
}

func TestConcurrentSetsOnDistinctKeysAllSurvive(t *testing.T) {
	s := newStore(t)
	if err := s.WriteInstalled(false); err != nil {
		t.Fatal(err)
	}
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Go(func() {
			errs <- s.Set(fmt.Sprintf("key%d", i), fmt.Sprintf("v%d", i))
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range n {
		if got, want := s.Get(fmt.Sprintf("key%d", i)), fmt.Sprintf("v%d", i); got != want {
			t.Fatalf("key%d = %q, want %q (lost update)", i, got, want)
		}
	}
	if s.Get("version") != "test" {
		t.Fatal("version lost")
	}
}

func TestConcurrentSetIfUnsetExactlyOneWins(t *testing.T) {
	s := newStore(t)
	const n = 10
	var wg sync.WaitGroup
	var mu sync.Mutex
	var winners []string
	for i := range n {
		wg.Go(func() {
			v := fmt.Sprintf("u%d@example.com", i)
			won, err := s.SetIfUnset("acme_email", v)
			if err != nil {
				t.Error(err)
				return
			}
			if won {
				mu.Lock()
				winners = append(winners, v)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("winners = %v, want exactly one", winners)
	}
	if got := s.Get("acme_email"); got != winners[0] {
		t.Fatalf("acme_email = %q, want winner %q", got, winners[0])
	}
	if won, err := s.SetIfUnset("acme_email", "late@example.com"); err != nil || won {
		t.Fatalf("SetIfUnset on a set key = (%v, %v), want (false, nil)", won, err)
	}
}

func TestSetWaitsForStateLock(t *testing.T) {
	s := newStore(t)
	_, release, err := hostlock.Acquire(context.Background(), hostlock.State(s.Root), hostlock.Options{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Set("k", "v") }()
	select {
	case err := <-done:
		t.Fatalf("Set returned %v while the state lock was held", err)
	case <-time.After(200 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s.Get("k") != "v" {
		t.Fatal("Set after release")
	}
}

func TestUpdatePHPListEditsFreshFile(t *testing.T) {
	s := newStore(t)
	in := EnvInput{Family: "debian", OSID: "debian", OSVersion: "12", NginxDir: "/etc/nginx",
		WebUser: "nginx", DBEngine: "mariadb", PHP: []PHP{testPHP()}}
	if err := s.WriteEnv(in); err != nil {
		t.Fatal(err)
	}
	env, err := s.UpdatePHPList(func(phps []PHP) ([]PHP, error) {
		return append(phps, PHP{Ver: "8.4", FPMService: "php8.4-fpm"}), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(env.PHP) != 2 || env.PHP[1].Ver != "8.4" || env.DB.Engine != "mariadb" {
		t.Fatalf("env = %+v", env)
	}
	boom := errors.New("boom")
	if _, err := s.UpdatePHPList(func([]PHP) ([]PHP, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("edit error = %v, want boom", err)
	}
	reloaded, err := s.LoadEnv()
	if err != nil || len(reloaded.PHP) != 2 {
		t.Fatalf("a failed edit changed env.json: %+v, %v", reloaded, err)
	}
}
