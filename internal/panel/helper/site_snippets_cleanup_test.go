package helper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

const cleanupDomain = "a.example.com"

// snippetSite creates cleanupDomain with gzip and rate-limit applied and
// included by its vhost, as the panel does.
func snippetSite(t *testing.T) (*isoFixture, []string) {
	t.Helper()
	f := newIsoFixture(t, true)
	f.runner.fail = map[string]error{}
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: cleanupDomain}), "")
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: cleanupDomain}), "")
	for _, n := range []string{"gzip", "rate-limit"} {
		wantCode(t, do(f.s, rpc.ActionNginxSnippetApply, rpc.NginxSnippetArgs{Domain: cleanupDomain, Name: n}), "")
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: cleanupDomain, Snippets: []string{"gzip", "rate-limit"}}), "")
	dir := filepath.Join(f.nginx, "snippets")
	owned := []string{
		filepath.Join(dir, cleanupDomain+"--gzip.conf"),
		filepath.Join(dir, cleanupDomain+"--rate-limit.conf"),
		filepath.Join(dir, cleanupDomain+"--rate-limit.http.conf"),
	}
	for _, p := range owned {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("setup: %v", err)
		}
	}
	return f, owned
}

func removeArgs() rpc.SiteRemoveArgs {
	return rpc.SiteRemoveArgs{Domain: cleanupDomain, User: isolation.DefaultUser(cleanupDomain)}
}

func TestSiteRemoveDeletesItsSnippetFiles(t *testing.T) {
	f, owned := snippetSite(t)
	dir := filepath.Join(f.nginx, "snippets")
	// A file of the site's shape without the header: edited by hand, kept.
	edited := filepath.Join(dir, cleanupDomain+"--static-cache.conf")
	// Another site's snippet stays.
	other := filepath.Join(dir, "b.example.com--gzip.conf")
	writeFile(t, edited, "expires 1d;\n")
	writeFile(t, other, "# meow-snippet: gzip domain=b.example.com\ngzip on;\n")
	if err := isolation.RegistryAt(f.root).Put(isolation.Entry{Domain: "b.example.com", ID: "0011", User: isolation.DefaultUser("b.example.com"), UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive}); err != nil {
		t.Fatal(err)
	}

	wantCode(t, do(f.s, rpc.ActionSiteRemove, removeArgs()), "")
	for _, p := range append(owned, filepath.Join(f.nginx, cleanupDomain+".conf")) {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left: %v", p, err)
		}
	}
	assertFile(t, edited, "expires 1d;\n", 0o644)
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another site's snippet was removed: %v", err)
	}
}

func TestSiteRemoveRestoresSnippetFilesWhenNginxRejects(t *testing.T) {
	f, owned := snippetSite(t)
	before := map[string]string{}
	for _, p := range owned {
		before[p] = readOr(p, "")
	}
	f.runner.fail["nginx -t"] = errors.New("exit status 1")
	if r := do(f.s, rpc.ActionSiteRemove, removeArgs()); r.Error == nil {
		t.Fatal("site.remove succeeded with nginx -t failing")
	}
	for p, want := range before {
		assertFile(t, p, want, 0o644)
	}
	if _, ok, _ := isolation.RegistryAt(f.root).Get(cleanupDomain); !ok {
		t.Error("site retired although nginx rejected the removal")
	}
}

// A file left by a deletion before snippet files went with their site is
// swept by the next removal, and listed as an orphan until then.
func TestSiteRemoveSweepsOrphanSnippetFiles(t *testing.T) {
	f, _ := snippetSite(t)
	dir := filepath.Join(f.nginx, "snippets")
	orphan := filepath.Join(dir, "gone.example.com--gzip.conf")
	writeFile(t, orphan, "# meow-snippet: gzip domain=gone.example.com\ngzip on;\n")
	// Header-less files of a gone domain are not the panel's: kept.
	handmade := filepath.Join(dir, "gone.example.com--cors.conf")
	writeFile(t, handmade, "add_header X-A b;\n")

	l := decode[rpc.NginxFileListResult](t, do(f.s, rpc.ActionNginxFileList, struct{}{}))
	states := map[string]string{}
	for _, fl := range l.Files {
		states[fl.Name] = fl.State
	}
	if states["snippets/gone.example.com--gzip.conf"] != "snippet-orphan" || states["snippets/"+cleanupDomain+"--gzip.conf"] != "snippet" || states["snippets/gone.example.com--cors.conf"] != "" {
		t.Fatalf("states %v", states)
	}
	rd := decode[rpc.NginxFileReadResult](t, do(f.s, rpc.ActionNginxFileRead, rpc.NginxFileArgs{Name: "snippets/gone.example.com--gzip.conf"}))
	if rd.State != "snippet-orphan" {
		t.Fatalf("read state %q", rd.State)
	}

	wantCode(t, do(f.s, rpc.ActionSiteRemove, removeArgs()), "")
	if _, err := os.Lstat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("orphan left: %v", err)
	}
	if _, err := os.Stat(handmade); err != nil {
		t.Errorf("hand-made file removed: %v", err)
	}
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}
