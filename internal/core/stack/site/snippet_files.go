package site

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/txn"
)

// SnippetDir is the directory, relative to conf.d, of the panel's snippet
// files (snippets.ServerFile and snippets.HTTPFile).
const SnippetDir = "snippets"

// snippetHeadBytes is how much of a snippet file is read to find its owner:
// the header is the first line.
const snippetHeadBytes = 4096

// snippetFile is one regular *.conf file in conf.d/snippets.
type snippetFile struct {
	Base string // name inside conf.d/snippets
	// Domain is the site the panel wrote the file for (snippets.FileOwner);
	// "" for a file without a matching header, which is never removed.
	Domain string
}

// listSnippetFiles lists conf.d/snippets. A missing directory has none; the
// directory is opened inside conf.d, so a symlink out of it is an error.
func listSnippetFiles(vhostDir string) ([]snippetFile, error) {
	r, err := os.OpenRoot(vhostDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer r.Close()
	ents, err := fs.ReadDir(r.FS(), SnippetDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []snippetFile
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".conf") {
			continue
		}
		head, err := readSnippetHead(r, path.Join(SnippetDir, e.Name()))
		if err != nil {
			return nil, err
		}
		d, _ := snippets.FileOwner(e.Name(), head)
		out = append(out, snippetFile{Base: e.Name(), Domain: d})
	}
	return out, nil
}

func readSnippetHead(r *os.Root, name string) (string, error) {
	f, err := r.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, snippetHeadBytes))
	return string(b), err
}

// LiveSites answers whether a domain still has a site: a registry entry or a
// vhost file in conf.d. A disabled site keeps its registry entry (and its
// snippet files, which re-enabling includes again), so only a domain with
// neither is gone.
type LiveSites struct {
	Registry isolation.Registry
	VhostDir string
	reg      map[string]bool
}

// Has reports whether domain has a site. The registry is read once per value.
func (l *LiveSites) Has(domain string) (bool, error) {
	if l.reg == nil {
		list, err := l.Registry.List()
		if err != nil {
			return false, err
		}
		l.reg = make(map[string]bool, len(list))
		for _, e := range list {
			l.reg[e.Domain] = true
		}
	}
	if l.reg[domain] {
		return true, nil
	}
	_, err := os.Lstat(filepath.Join(l.VhostDir, domain+".conf"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// removeSnippet removes conf.d/snippets/base only when, read inside the
// transaction, it still carries the header of a snippet of domain and still
// passes also (nil: no further check).
func removeSnippet(dir, base, domain string, also func() bool) txn.Step {
	return txn.RootRemoveIf(dir, base, func(b []byte) bool {
		d, ok := snippets.FileOwner(base, string(b))
		return ok && d == domain && (also == nil || also())
	})
}

func (m *Manager) snippetDir() string { return filepath.Join(m.Layout.VhostDir(), SnippetDir) }

// siteSnippets returns the steps that remove the snippet files the panel
// wrote for domain, and the files of domain's shape that lack the header (a
// hand edit) and are kept. The panel's snippet state is in the site's row,
// which the panel deletes with the site.
func (m *Manager) siteSnippets(domain string) (steps []txn.Step, kept []string, err error) {
	files, err := listSnippetFiles(m.Layout.VhostDir())
	if err != nil {
		return nil, nil, err
	}
	dir := m.snippetDir()
	for _, f := range files {
		switch {
		case f.Domain == domain:
			steps = append(steps, removeSnippet(dir, f.Base, domain, nil))
		case f.Domain == "" && snippets.SiteFile(domain, f.Base):
			kept = append(kept, filepath.Join(dir, f.Base))
		}
	}
	return steps, kept, nil
}

// sweepSnippets removes the snippet files the panel wrote for domains that no
// longer have a site (LiveSites), left by deletions before snippet files were
// removed with their site. It is its own transaction, tested and reloaded
// like any nginx change: a hand-written config that still includes one of
// them makes it roll back and report, never fail a site removal. It returns
// the files it removed.
func (m *Manager) sweepSnippets(ctx context.Context) ([]string, error) {
	files, err := listSnippetFiles(m.Layout.VhostDir())
	if err != nil {
		return nil, err
	}
	live := &LiveSites{Registry: isolation.RegistryAt(m.State.Root), VhostDir: m.Layout.VhostDir()}
	dir := m.snippetDir()
	var steps []txn.Step
	var removed []string
	for _, f := range files {
		if f.Domain == "" {
			continue
		}
		has, err := live.Has(f.Domain)
		if err != nil {
			return nil, err
		}
		if has {
			continue
		}
		d := f.Domain
		gone := func() bool { // again inside the transaction, under the config lock
			has, err := (&LiveSites{Registry: live.Registry, VhostDir: live.VhostDir}).Has(d)
			return err == nil && !has
		}
		step, name := removeSnippet(dir, f.Base, d, gone), filepath.Join(dir, f.Base)
		steps = append(steps, func() (func() error, bool, error) {
			undo, changed, err := step()
			if changed {
				removed = append(removed, name)
			}
			return undo, changed, err
		})
	}
	if len(steps) == 0 {
		return nil, nil
	}
	if m.Txn == nil {
		return nil, errors.New("transaction manager is required")
	}
	if err := m.Txn.Transact(ctx, false, steps, "nginx"); err != nil {
		return nil, err
	}
	return removed, nil
}
