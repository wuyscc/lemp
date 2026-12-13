package site

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/sys"
)

func renderedSnippet(t *testing.T, name, domain string) snippets.Rendered {
	t.Helper()
	r, err := snippets.Render(name, domain, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// writeSnippets writes the files nginx.snippet.apply would for domain.
func writeSnippets(t *testing.T, te *testEnv, domain string, names ...string) []string {
	t.Helper()
	var out []string
	for _, n := range names {
		r := renderedSnippet(t, n, domain)
		p := filepath.Join(te.mgr.Layout.VhostDir(), snippets.ServerFile(domain, n))
		writeTestFile(t, p, r.Server)
		out = append(out, p)
		if r.HTTP != "" {
			p := filepath.Join(te.mgr.Layout.VhostDir(), snippets.HTTPFile(domain, n))
			writeTestFile(t, p, r.HTTP)
			out = append(out, p)
		}
	}
	return out
}

func TestRemoveDeletesTheSitesSnippetFiles(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	owned := writeSnippets(t, te, isoDomain, "gzip", "rate-limit")
	dir := filepath.Join(te.mgr.Layout.VhostDir(), SnippetDir)
	edited := filepath.Join(dir, isoDomain+"--cors.conf")
	writeTestFile(t, edited, "add_header X-Edited 1;\n")
	// A disabled site keeps its registry entry and its snippet files.
	if err := isolation.RegistryAt(te.tmp).Put(isolation.Entry{Domain: "kept.example.com", ID: "01", User: isolation.DefaultUser("kept.example.com"), UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}
	disabled := writeSnippets(t, te, "kept.example.com", "gzip")
	orphans := writeSnippets(t, te, "gone.example.com", "gzip", "rate-limit")
	te.svc.reloads = nil

	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, append(owned, orphans...)...)
	for _, p := range append(disabled, edited) {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s removed: %v", p, err)
		}
	}
	if out := te.out.String() + te.errOut.String(); !strings.Contains(out, edited+" was edited by hand") {
		t.Errorf("no notice for the hand-edited file:\n%s", out)
	}
	if !slices.Contains(te.svc.reloads, "reload nginx") {
		t.Errorf("reloads %q", te.svc.reloads)
	}
}

func TestRemoveKeepsSnippetFilesWhenNginxRejects(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	owned := writeSnippets(t, te, isoDomain, "rate-limit")
	before := map[string]string{}
	for _, p := range owned {
		before[p] = readFile(t, p)
	}
	te.runner.On("nginx -t", sys.Result{}, errors.New("broken"))
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err == nil {
		t.Fatal("Remove succeeded")
	}
	for p, want := range before {
		if b, err := os.ReadFile(p); err != nil || string(b) != want {
			t.Errorf("%s not restored: %v", p, err)
		}
	}
}

// A site whose vhost is already gone (disabled) still has its snippet files
// removed, tested by nginx.
func TestRemoveWithoutVhostDeletesSnippetFiles(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	if err := os.Remove(te.mgr.Layout.Vhost(isoDomain)); err != nil {
		t.Fatal(err)
	}
	owned := writeSnippets(t, te, isoDomain, "gzip")
	te.runner.On("nginx -t", sys.Result{}, errors.New("broken"))
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err == nil {
		t.Fatal("snippet removal was not tested by nginx")
	}
	te.runner.On("nginx -t", sys.Result{}, nil)
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	assertGone(t, owned...)
}

// A failed sweep of older files is a notice; the removal stands. The site
// has no vhost and no snippet files of its own, so only the sweep runs nginx.
func TestRemoveSurvivesAFailedSweep(t *testing.T) {
	te, _, _ := addIsolatedSite(t, AddOptions{})
	if err := os.Remove(te.mgr.Layout.Vhost(isoDomain)); err != nil {
		t.Fatal(err)
	}
	orphans := writeSnippets(t, te, "gone.example.com", "gzip")
	te.runner.On("nginx -t", sys.Result{}, errors.New("include of a gone file"))
	if err := te.mgr.Remove(context.Background(), isoDomain, RemoveOptions{Yes: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := isolation.RegistryAt(te.tmp).Get(isoDomain); ok {
		t.Error("site not retired")
	}
	if _, err := os.Stat(orphans[0]); err != nil {
		t.Errorf("orphan removed by a failed sweep: %v", err)
	}
	if out := te.out.String() + te.errOut.String(); !strings.Contains(out, "Could not remove the snippet files of sites deleted earlier") {
		t.Errorf("no notice:\n%s", out)
	}
}
