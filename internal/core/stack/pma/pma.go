//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/pma.sh)

// Package pma manages phpMyAdmin on its own domain behind nginx basic auth.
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

	"meow/internal/core/isolation"
	"meow/internal/core/render"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	"meow/templates"
)

const (
	// User is the dedicated system account for phpMyAdmin.
	User = "meow-pma"

	// PoolFile is the PHP-FPM pool filename for phpMyAdmin (underscore cannot be a domain).
	PoolFile = "meow_pma.conf"

	// StateKey is the installer state key storing phpMyAdmin's domain.
	StateKey = "pma_domain"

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
	PHPPoolFile(ver string) string
	PHPFPMService(ver string) string
	SELinuxPath(ctx context.Context, dir, typ string) error
}

// Accounts creates and removes the dedicated phpMyAdmin system user.
type Accounts interface {
	AddPMA(ctx context.Context) error
	RemovePMA(ctx context.Context) error
}

// Manager installs and removes phpMyAdmin on its own domain.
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
	State         state.Store
	DefaultPHP    string
	WebUser       string // default isolation.WebUser
	Accounts      Accounts
	ConfirmRemove bool // skip interactive REMOVE confirmation prompt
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
	return isolation.WebUser
}

func (m *Manager) poolPath() string {
	if m.Distro == nil || m.DefaultPHP == "" {
		return ""
	}
	poolDir := filepath.Dir(m.Distro.PHPPoolFile(m.DefaultPHP))
	if m.Root != "" {
		poolDir = filepath.Join(m.Root, poolDir)
	}
	return filepath.Join(poolDir, PoolFile)
}

func (m *Manager) sockPath() string {
	sockDir := "/run/php"
	if m.Distro != nil && m.DefaultPHP != "" {
		sockDir = filepath.Dir(m.Distro.PHPSock(m.DefaultPHP))
	}
	return filepath.Join(sockDir, "meow-pma.sock")
}

func (m *Manager) fpmService() string {
	if m.Distro != nil && m.DefaultPHP != "" {
		return m.Distro.PHPFPMService(m.DefaultPHP)
	}
	return ""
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

func (m *Manager) ensureUser(ctx context.Context) error {
	if m.Accounts != nil {
		return m.Accounts.AddPMA(ctx)
	}
	return sys.EnsureSystemUser(ctx, m.cmdRunner("Creating "+User+" user"), User, "")
}

func (m *Manager) removeUser(ctx context.Context) error {
	if m.Accounts != nil {
		return m.Accounts.RemovePMA(ctx)
	}
	return sys.RemoveSystemUser(ctx, m.cmdRunner("Removing "+User+" user"), User)
}

// Installed reports whether phpMyAdmin's index.php exists.
func (m *Manager) Installed() bool {
	st, err := os.Stat(filepath.Join(m.dir(), "index.php"))
	return err == nil && !st.IsDir()
}

// Install downloads, verifies, unpacks, and configures phpMyAdmin on its own
// domain with a dedicated system user and PHP-FPM pool.
func (m *Manager) Install(ctx context.Context, domain string) error {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !site.ValidDomain(domain) {
		return errors.New("Usage: meow pma install --domain DOMAIN")
	}

	prevDomain := m.State.Get(StateKey)
	if domain != prevDomain {
		if _, err := os.Stat(m.Layout.Vhost(domain)); err == nil {
			return fmt.Errorf("a vhost already exists for %s", domain)
		}
	}
	if _, ok, err := isolation.RegistryAt(m.Root).Get(domain); err != nil {
		return err
	} else if ok {
		return fmt.Errorf("%s is already a registered site", domain)
	}

	u := m.ui()
	pmaDir := m.dir()
	varDir := m.varDir()
	ht := m.Layout.Htpasswd("pma")

	if u.DrySkip(fmt.Sprintf("install phpMyAdmin on %s (%s, htpasswd %s)", domain, pmaDir, ht)) {
		return nil
	}
	u.Title("phpMyAdmin")

	if err := m.ensureUser(ctx); err != nil {
		return err
	}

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

	sock := m.sockPath()
	poolBody, err := render.FS(templates.FS, "pool-pma.conf", map[string]string{
		"SOCK":    sock,
		"WEBUSER": m.webUser(),
		"DIR":     defaultDir,
		"VARDIR":  defaultVarDir,
	})
	if err != nil {
		return err
	}
	vhostBody, err := render.FS(templates.FS, "pma-vhost.conf", map[string]string{
		"DOMAIN":   domain,
		"DIR":      defaultDir,
		"HTPASSWD": ht,
		"SOCK":     sock,
	})
	if err != nil {
		return err
	}

	poolPath := m.poolPath()
	newVhost := m.Layout.Vhost(domain)
	snap := []string{newVhost}
	if poolPath != "" {
		snap = append(snap, poolPath)
	}
	if prevDomain != "" && prevDomain != domain {
		snap = append(snap, m.Layout.Vhost(prevDomain))
	}

	if err := m.Txn.Begin(ctx, snap...); err != nil {
		return err
	}
	if poolPath != "" {
		if err := os.MkdirAll(filepath.Dir(poolPath), 0o755); err != nil {
			_ = m.Txn.Rollback()
			return err
		}
		if err := sys.WriteFile(poolPath, []byte(poolBody), 0o644); err != nil {
			_ = m.Txn.Rollback()
			return err
		}
	}
	if err := m.Vhosts.Write(domain, "pma", m.DefaultPHP, pmaDir, vhostBody); err != nil {
		_ = m.Txn.Rollback()
		return err
	}
	if prevDomain != "" && prevDomain != domain {
		if err := os.Remove(m.Layout.Vhost(prevDomain)); err != nil && !os.IsNotExist(err) {
			_ = m.Txn.Rollback()
			return err
		}
	}

	services := []string{"nginx"}
	if svc := m.fpmService(); svc != "" {
		services = []string{svc, "nginx"}
	}
	if err := m.Txn.Commit(ctx, false, services...); err != nil {
		return err
	}

	if err := m.State.Set(StateKey, domain); err != nil {
		return err
	}

	credsPath := "credentials"
	if m.Login != nil && m.Login.Store != nil && m.Login.Store.Path != "" {
		credsPath = m.Login.Store.Path
	}
	u.Summary("phpMyAdmin",
		"URL", "http://"+domain+"/",
		"Login", fmt.Sprintf("pma (password in %s)", credsPath),
		"Next", "meow ssl "+domain,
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
	sessDir := filepath.Join(varDir, "sessions")
	if err := os.MkdirAll(pmaDir, 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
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
	cfgPath := filepath.Join(pmaDir, "config.inc.php")
	if err := sys.WriteFile(cfgPath, []byte(cfg), 0o640); err != nil {
		return err
	}

	if err := sys.SetWebTreePerms(ctx, m.cmdRunner("Setting permissions on "+pmaDir), pmaDir, "root", User, "750", "640"); err != nil {
		return err
	}
	if err := sys.ChownR(ctx, m.cmdRunner("Setting ownership on "+varDir), varDir, User, User); err != nil {
		return err
	}
	if err := m.run(ctx, "Setting permissions on "+varDir, sys.Cmd{
		Name: "chmod", Args: []string{"0700", varDir, tmpDir, sessDir},
	}); err != nil {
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

// Remove prompts for confirmation, deletes phpMyAdmin's vhost, pool, and
// htpasswd inside a transaction, clears its files, and removes meow-pma.
func (m *Manager) Remove(ctx context.Context) error {
	u := m.ui()
	if !m.ConfirmRemove {
		if m.Prompter == nil {
			return ui.ErrNoInput
		}
		ok, err := m.Prompter.AskYN("REMOVE", "Remove phpMyAdmin and its login?", false)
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

	domain := m.State.Get(StateKey)
	ht := m.Layout.Htpasswd("pma")
	poolPath := m.poolPath()

	var snap []string
	if domain != "" {
		snap = append(snap, m.Layout.Vhost(domain))
	}
	if poolPath != "" {
		snap = append(snap, poolPath)
	}
	snap = append(snap, ht)

	if err := m.Txn.Begin(ctx, snap...); err != nil {
		return err
	}
	if domain != "" {
		if err := os.Remove(m.Layout.Vhost(domain)); err != nil && !os.IsNotExist(err) {
			_ = m.Txn.Rollback()
			return err
		}
	}
	if poolPath != "" {
		if err := os.Remove(poolPath); err != nil && !os.IsNotExist(err) {
			_ = m.Txn.Rollback()
			return err
		}
	}
	if err := os.Remove(ht); err != nil && !os.IsNotExist(err) {
		_ = m.Txn.Rollback()
		return err
	}

	services := []string{"nginx"}
	if svc := m.fpmService(); svc != "" {
		services = []string{svc, "nginx"}
	}
	if err := m.Txn.Commit(ctx, false, services...); err != nil {
		return err
	}

	if err := m.State.Set(StateKey, ""); err != nil {
		return err
	}
	if err := clearInstallDir(m.dir()); err != nil {
		return err
	}
	if err := clearInstallDir(m.varDir()); err != nil {
		return err
	}
	if err := m.removeUser(ctx); err != nil {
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
