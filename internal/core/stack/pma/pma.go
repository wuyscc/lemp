//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/pma.sh)

// Package pma manages phpMyAdmin at /pma behind nginx basic auth.
package pma

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"meow/internal/core/render"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	"meow/templates"
)

const (
	defaultDir    = "/usr/share/phpmyadmin"
	defaultVarDir = "/var/lib/phpmyadmin"
	versionURL    = "https://www.phpmyadmin.net/home_page/version.json"
)

var versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// HTTPDoer performs HTTP requests (for example *http.Client).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Distro is what pma needs from the distro adapter.
type Distro interface {
	PHPSock(ver string) string
	SELinuxPath(ctx context.Context, dir, typ string) error
}

// Manager installs, attaches, and removes phpMyAdmin.
type Manager struct {
	Dir           string // default /usr/share/phpmyadmin
	VarDir        string // default /var/lib/phpmyadmin
	Root          string
	Version       string // injected MEOW_PMA_VERSION
	HTTP          HTTPDoer
	Runner        sys.Runner
	UI            *ui.UI
	Prompter      *ui.Prompter
	Distro        Distro
	Layout        nginx.Layout
	Vhosts        site.Vhosts
	Txn           *txn.Txn
	Login         *login.Manager
	DefaultPHP    string
	WebUser       string // default nginx.WebUser
	ConfirmRemove bool   // skip interactive REMOVE confirmation prompt
	Rand          io.Reader
}

func (m *Manager) dir() string {
	d := m.Dir
	if d == "" {
		d = defaultDir
	}
	if m.Root == "" {
		return d
	}
	return filepath.Join(m.Root, d)
}

func (m *Manager) varDir() string {
	d := m.VarDir
	if d == "" {
		d = defaultVarDir
	}
	if m.Root == "" {
		return d
	}
	return filepath.Join(m.Root, d)
}

func (m *Manager) webUser() string {
	if m.WebUser != "" {
		return m.WebUser
	}
	return nginx.WebUser
}

func (m *Manager) ui() *ui.UI {
	if m.UI != nil {
		return m.UI
	}
	return ui.New(ui.Options{Runner: m.Runner})
}

func (m *Manager) randReader() io.Reader {
	if m.Rand != nil {
		return m.Rand
	}
	return rand.Reader
}

func (m *Manager) run(ctx context.Context, desc string, c sys.Cmd) error {
	if m.UI != nil {
		return m.UI.Run(ctx, desc, c)
	}
	_, err := m.Runner.Run(ctx, c)
	return err
}

func (m *Manager) cmdRunner(desc string) sys.Runner {
	return sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		return sys.Result{}, m.run(ctx, desc, c)
	})
}

// Installed reports whether phpMyAdmin's index.php exists.
func (m *Manager) Installed() bool {
	st, err := os.Stat(filepath.Join(m.dir(), "index.php"))
	return err == nil && !st.IsDir()
}

// EnsureSnippet renders and writes the /pma nginx snippet for phpVer and
// returns its path.
func (m *Manager) EnsureSnippet(phpVer string) (string, error) {
	dir := m.Layout.Snippets()
	f := filepath.Join(dir, "pma.conf")
	if phpVer != m.DefaultPHP {
		f = filepath.Join(dir, "pma-"+phpVer+".conf")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	sock := ""
	if m.Distro != nil {
		sock = m.Distro.PHPSock(phpVer)
	}
	body, err := render.FS(templates.FS, "pma.conf", map[string]string{
		"SOCK":     sock,
		"HTPASSWD": m.Layout.Htpasswd("pma"),
	})
	if err != nil {
		return "", err
	}
	if err := sys.WriteFile(f, []byte(body), 0o644); err != nil {
		return "", err
	}
	return f, nil
}

// Install downloads, verifies, unpacks, and configures phpMyAdmin, creates its
// basic-auth login if missing, and ensures the default PHP snippet.
func (m *Manager) Install(ctx context.Context) error {
	u := m.ui()
	pmaDir := m.dir()
	varDir := m.varDir()
	ht := m.Layout.Htpasswd("pma")

	if u.DrySkip(fmt.Sprintf("install phpMyAdmin to %s, htpasswd %s", pmaDir, ht)) {
		return nil
	}
	u.Title("phpMyAdmin")

	if m.Installed() {
		u.OK("phpMyAdmin already installed - keeping it")
	} else {
		if err := m.downloadAndConfigure(ctx, pmaDir, varDir); err != nil {
			return err
		}
	}

	if st, err := os.Stat(ht); err == nil && st.Size() > 0 {
		u.OK("Keeping the existing %s", ht)
	} else {
		if m.Login == nil {
			return errors.New("login manager is not configured")
		}
		if _, err := m.Login.Create("pma"); err != nil {
			return err
		}
	}

	if _, err := m.EnsureSnippet(m.DefaultPHP); err != nil {
		return err
	}

	credsPath := "credentials"
	if m.Login != nil && m.Login.Store != nil && m.Login.Store.Path != "" {
		credsPath = m.Login.Store.Path
	}
	u.Summary("phpMyAdmin",
		"Login", fmt.Sprintf("pma (password in %s)", credsPath),
		"Next", "meow pma attach DOMAIN",
	)
	return nil
}

func (m *Manager) downloadAndConfigure(ctx context.Context, pmaDir, varDir string) error {
	u := m.ui()
	ver := m.Version
	if ver == "" {
		var err error
		ver, err = m.fetchLatestVersion(ctx)
		if err != nil {
			return errors.New("Could not determine the latest phpMyAdmin version (set MEOW_PMA_VERSION).")
		}
	}
	if !versionRe.MatchString(ver) {
		return errors.New("Could not determine the latest phpMyAdmin version (set MEOW_PMA_VERSION).")
	}

	url := fmt.Sprintf("https://files.phpmyadmin.net/phpMyAdmin/%s/phpMyAdmin-%s-all-languages.tar.gz", ver, ver)
	tmp, err := os.MkdirTemp("", "meow-pma-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	tgz := filepath.Join(tmp, "pma.tar.gz")
	u.Info("Downloading phpMyAdmin %s", ver)
	gotSum, err := m.downloadAndHash(ctx, url, tgz)
	if err != nil {
		return err
	}
	sumBody, err := m.fetchBytes(ctx, url+".sha256")
	want := ""
	if err == nil {
		if fields := strings.Fields(string(sumBody)); len(fields) > 0 {
			want = fields[0]
		}
	}
	if want == "" || want != gotSum {
		return errors.New("phpMyAdmin checksum mismatch - not installing.")
	}
	u.OK("phpMyAdmin checksum verified")

	tmpDir := filepath.Join(varDir, "tmp")
	if err := os.MkdirAll(pmaDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	if err := m.run(ctx, "Unpacking phpMyAdmin", sys.Cmd{
		Name: "tar",
		Args: []string{"-xzf", tgz, "-C", pmaDir, "--strip-components=1"},
	}); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(pmaDir, "setup")); err != nil {
		return err
	}

	var secretBytes [16]byte
	if _, err := io.ReadFull(m.randReader(), secretBytes[:]); err != nil {
		return err
	}
	secret := hex.EncodeToString(secretBytes[:])
	cfg := fmt.Sprintf(`<?php
$cfg['blowfish_secret'] = '%s';
$i = 1;
$cfg['Servers'][$i]['auth_type'] = 'cookie';
$cfg['Servers'][$i]['host'] = 'localhost';
$cfg['Servers'][$i]['AllowNoPassword'] = false;
$cfg['TempDir'] = '/var/lib/phpmyadmin/tmp';
`, secret)
	if err := sys.WriteFile(filepath.Join(pmaDir, "config.inc.php"), []byte(cfg), 0o640); err != nil {
		return err
	}

	webUser := m.webUser()
	if err := sys.SetWebTreePerms(ctx, m.cmdRunner("Setting permissions on "+pmaDir), pmaDir, "root", webUser, "750", "640"); err != nil {
		return err
	}
	if err := sys.ChownR(ctx, m.cmdRunner("Setting ownership on "+tmpDir), tmpDir, webUser, webUser); err != nil {
		return err
	}
	if err := m.run(ctx, "Setting permissions on "+tmpDir, sys.Cmd{Name: "chmod", Args: []string{"770", tmpDir}}); err != nil {
		return err
	}
	if m.Distro != nil {
		if err := m.Distro.SELinuxPath(ctx, varDir, ""); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) fetchLatestVersion(ctx context.Context) (string, error) {
	b, err := m.fetchBytes(ctx, versionURL)
	if err != nil {
		return "", err
	}
	var payload struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return "", err
	}
	return payload.Version, nil
}

func (m *Manager) fetchBytes(ctx context.Context, url string) ([]byte, error) {
	if m.HTTP == nil {
		return nil, errors.New("HTTP client is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func (m *Manager) downloadAndHash(ctx context.Context, url, dest string) (string, error) {
	if m.HTTP == nil {
		return "", errors.New("HTTP client is not configured")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Attach adds the /pma snippet include to an existing meow-lemp vhost.
func (m *Manager) Attach(ctx context.Context, domain string) error {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !site.ValidDomain(domain) {
		return errors.New("Usage: meow pma attach DOMAIN")
	}
	conf := m.Layout.Vhost(domain)
	if _, err := os.Stat(conf); err != nil {
		return fmt.Errorf("No site %s. Create it first: meow site add %s", domain, domain)
	}
	if !m.Vhosts.IsOurs(domain) {
		return fmt.Errorf("%s was not made by meow-lemp.", conf)
	}
	if _, isolated, err := site.IsolatedSite(m.Root, m.Vhosts, domain); err != nil {
		return err
	} else if isolated {
		return fmt.Errorf("%s is an isolated site: phpMyAdmin under its domain would share its origin with the site's own code, which could then read and drive a logged-in phpMyAdmin session. Attach /pma to an ordinary site instead.", domain)
	}
	phpv, err := m.Vhosts.Get(domain, "php")
	if err != nil {
		return err
	}
	if phpv == "" {
		return fmt.Errorf("%s runs no PHP, so it cannot serve /pma.", domain)
	}
	if !m.Installed() {
		return errors.New("phpMyAdmin is not installed. Run 'meow pma install' first.")
	}
	u := m.ui()
	if u.DrySkip("attach /pma to " + domain) {
		return nil
	}
	snip, err := m.EnsureSnippet(phpv)
	if err != nil {
		return err
	}
	if m.Vhosts.IncludeHas(domain, snip) {
		u.OK("%s already has /pma", domain)
		return nil
	}
	if err := m.Txn.Begin(conf); err != nil {
		return err
	}
	if err := m.Vhosts.IncludeAdd(domain, snip); err != nil {
		_ = m.Txn.Rollback()
		return err
	}
	if err := m.Txn.Commit(ctx, false, "nginx"); err != nil {
		return err
	}
	u.OK("phpMyAdmin is at http://%s/pma/", domain)
	return nil
}

// Remove prompts for confirmation, strips /pma includes from all managed
// vhosts, deletes snippets and htpasswd inside an nginx transaction, and
// removes the phpMyAdmin directories.
func (m *Manager) Remove(ctx context.Context) error {
	u := m.ui()
	if !m.ConfirmRemove {
		if m.Prompter == nil {
			return ui.ErrNoInput
		}
		ok, err := m.Prompter.AskYN("REMOVE", "Remove phpMyAdmin and its /pma login?", false)
		if err != nil {
			return err
		}
		if !ok {
			u.Info("Cancelled.")
			return nil
		}
	}
	if u.DrySkip("remove phpMyAdmin") {
		return nil
	}

	sites, err := m.Vhosts.List()
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	confs := make([]string, 0, len(sites))
	for _, d := range sites {
		confs = append(confs, m.Layout.Vhost(d))
	}
	snippets, _ := filepath.Glob(filepath.Join(m.Layout.Snippets(), "pma*.conf"))
	ht := m.Layout.Htpasswd("pma")

	snap := make([]string, 0, len(confs)+len(snippets)+1)
	snap = append(snap, confs...)
	snap = append(snap, snippets...)
	snap = append(snap, ht)

	if err := m.Txn.Begin(snap...); err != nil {
		return err
	}
	for _, d := range sites {
		if len(snippets) > 0 {
			if err := m.Vhosts.IncludeRemove(d, snippets...); err != nil {
				_ = m.Txn.Rollback()
				return err
			}
		}
	}
	if err := os.Remove(ht); err != nil && !os.IsNotExist(err) {
		_ = m.Txn.Rollback()
		return err
	}
	for _, s := range snippets {
		if err := os.Remove(s); err != nil && !os.IsNotExist(err) {
			_ = m.Txn.Rollback()
			return err
		}
	}
	if err := m.Txn.Commit(ctx, false, "nginx"); err != nil {
		return err
	}

	if err := clearInstallDir(m.dir()); err != nil {
		return err
	}
	if err := clearInstallDir(m.varDir()); err != nil {
		return err
	}
	u.OK("phpMyAdmin removed")
	return nil
}

func clearInstallDir(dir string) error {
	if _, err := os.Lstat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := root.RemoveAll(entry.Name()); err != nil {
			return err
		}
	}
	return nil
}
