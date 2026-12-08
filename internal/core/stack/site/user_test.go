package site

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (te *testEnv) pool(name string) string {
	return filepath.Join(te.tmp, "etc/php/8.3/fpm/pool.d", name+".conf")
}

func (te *testEnv) ran(since int) string {
	return strings.Join(te.runner.Lines()[since:], "\n")
}

func addSites(t *testing.T, te *testEnv, domains ...string) {
	t.Helper()
	for _, d := range domains {
		if _, err := te.mgr.Add(context.Background(), AddOptions{Domain: d}); err != nil {
			t.Fatal(err)
		}
	}
}

func poolUser(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(b), "\nuser = ")
	u, _, _ := strings.Cut(rest, "\n")
	return u
}

func TestCollidingDomainsGetTheirOwnUsers(t *testing.T) {
	te := newTestEnv(t, false)
	addSites(t, te, "a-b.example.com", "a.b.example.com")
	first, second := poolUser(t, te.pool("a-b.example.com")), poolUser(t, te.pool("a.b.example.com"))
	if first == second || len(second) > 32 || !strings.HasPrefix(second, "site_") {
		t.Fatalf("users %q and %q", first, second)
	}
	n := len(te.runner.Calls())
	if err := te.mgr.Remove(context.Background(), "a.b.example.com", RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if got := te.ran(n); !strings.Contains(got, "userdel "+second) {
		t.Errorf("want userdel %s:\n%s", second, got)
	}
}

func TestRemoveKeepsAUserAnotherSiteRunsAs(t *testing.T) {
	te := newTestEnv(t, false)
	addSites(t, te, "a-b.example.com", "a.b.example.com")
	// Hosts set up before users were made unique share one.
	shared := "[a.b.example.com]\nuser = " + SiteUser("a-b.example.com") + "\n"
	if err := os.WriteFile(te.pool("a.b.example.com"), []byte(shared), 0o644); err != nil {
		t.Fatal(err)
	}
	n := len(te.runner.Calls())
	if err := te.mgr.Remove(context.Background(), "a-b.example.com", RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if got := te.ran(n); strings.Contains(got, "userdel") {
		t.Errorf("shared user deleted:\n%s", got)
	}
}

func TestRemoveDeletesThePanelPool(t *testing.T) {
	te := newTestEnv(t, false)
	addSites(t, te, "p.example.com")
	panel := te.pool("lemp-p.example.com")
	if err := os.WriteFile(panel, []byte("[lemp-p.example.com]\nuser = site_p_example_com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := te.mgr.Remove(context.Background(), "p.example.com", RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(panel); !os.IsNotExist(err) {
		t.Errorf("panel pool still names the deleted user: %v", err)
	}
}

func TestFixGivesFilesBackToTheSiteUser(t *testing.T) {
	te := newTestEnv(t, false)
	addSites(t, te, "f.example.com")
	n := len(te.runner.Calls())
	if err := te.mgr.Fix(context.Background(), "f.example.com", FixOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	got := te.ran(n)
	want := "chown -R site_f_example_com:nginx " + filepath.Join(te.tmp, "www/f.example.com")
	if strings.LastIndex(got, want) < strings.LastIndex(got, "chown -R root:nginx") || !strings.Contains(got, want) {
		t.Errorf("want %q after the reset:\n%s", want, got)
	}
}
