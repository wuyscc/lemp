//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/wordpress.sh)

// Package wp installs WordPress sites and wp-cli.
package wp

import (
	"context"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/site"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const (
	defaultWPCLIBin = "/usr/local/bin/wp"
	wpTarURL        = "https://wordpress.org/latest.tar.gz"
	wpCLIBinURL     = "https://raw.githubusercontent.com/wp-cli/builds/gh-pages/phar/wp-cli.phar"
	wpSaltURL       = "https://api.wordpress.org/secret-key/1.1/salt/"
	passChars       = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
)

var nonAlnumRe = regexp.MustCompile(`[^a-zA-Z0-9]`)

// HTTPDoer performs HTTP requests (for example *http.Client).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Distro is what wp needs from the distro adapter.
type Distro interface {
	PHPCLI(ver string) string
}

// AdminOptions supplies non-interactive WordPress admin account details.
// When set on Manager, coreInstall runs without prompting or reading MEOW_WP_*
// environment variables.
type AdminOptions struct {
	User     string
	Email    string
	Password string
	Title    string
}

// Manager installs WordPress sites and wp-cli.
type Manager struct {
	WPCLIBin        string // default /usr/local/bin/wp
	Root            string
	HTTP            HTTPDoer
	Runner          sys.Runner
	UI              *ui.UI
	Prompter        *ui.Prompter
	Distro          Distro
	Store           *secrets.Store
	Sites           *site.Manager
	Getenv          func(string) string
	Admin           *AdminOptions
	SkipCoreInstall bool
	Rand            io.Reader
}

func (m *Manager) wpCLIBin() string {
	b := m.WPCLIBin
	if b == "" {
		b = defaultWPCLIBin
	}
	if m.Root == "" {
		return b
	}
	return filepath.Join(m.Root, b)
}

func (m *Manager) ui() *ui.UI {
	if m.UI != nil {
		return m.UI
	}
	return ui.New(ui.Options{Runner: m.Runner})
}

func (m *Manager) run(ctx context.Context, desc string, c sys.Cmd) error {
	if m.UI != nil {
		return m.UI.Run(ctx, desc, c)
	}
	_, err := m.Runner.Run(ctx, c)
	return err
}

func (m *Manager) getenv(k string) string {
	if m.Getenv != nil {
		return m.Getenv(k)
	}
	return ""
}

// Install creates a WordPress site with a provisioned database, downloads and
// verifies WordPress and wp-cli, writes wp-config.php, and optionally runs
// wp core install.
func (m *Manager) Install(ctx context.Context, opts site.AddOptions) (site.AddResult, error) {
	if m.Sites == nil {
		return site.AddResult{}, errors.New("site manager is not configured")
	}
	opts.Type = "wordpress"
	opts.DB = true
	opts.AppHook = m.appHook
	return m.Sites.Add(ctx, opts)
}

func (m *Manager) appHook(ctx context.Context, s site.Site) error {
	if err := m.downloadWP(ctx, s); err != nil {
		return err
	}
	if err := m.installWPCLI(ctx); err != nil {
		return err
	}
	if s.DBName != "" {
		if err := m.writeConfig(ctx, s.DocRoot, s.DBName, s.DBUser, s.DBPass); err != nil {
			return err
		}
		if s.User != "" {
			// wp-cli runs as the site user and must be able to read it.
			// -h: never change what a link points to.
			if _, err := m.Runner.Run(ctx, sys.Cmd{Name: "chown", Args: []string{
				"-h", s.User + ":" + isolation.WebUser, filepath.Join(s.DocRoot, "wp-config.php"),
			}}); err != nil {
				return err
			}
		}
		if err := m.coreInstall(ctx, s); err != nil {
			return err
		}
	} else {
		m.ui().Info("No database: open http://%s/ to run the WordPress setup, or re-create the site with --db", s.Domain)
	}
	return nil
}

func (m *Manager) downloadWP(ctx context.Context, s site.Site) error {
	u := m.ui()
	tmp, err := os.MkdirTemp("", "meow-wp-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	tgz := filepath.Join(tmp, "wp.tar.gz")
	u.Info("Downloading WordPress")
	gotSum, err := m.downloadAndHash(ctx, wpTarURL, tgz, sha1.New())
	if err != nil {
		return err
	}
	sumBody, err := m.fetchBytes(ctx, wpTarURL+".sha1")
	want := ""
	if err == nil {
		if fields := strings.Fields(string(sumBody)); len(fields) > 0 {
			want = fields[0]
		}
	}
	if want == "" || want != gotSum {
		return fmt.Errorf("WordPress checksum mismatch: got %s, want %s", gotSum, want)
	}
	u.OK("WordPress checksum verified")

	unpack := sys.Cmd{
		Name: "tar",
		Args: []string{"-xzf", tgz, "-C", s.DocRoot, "--strip-components=1"},
	}
	if s.User != "" {
		// The user cannot read our temp directory, so it gets an open file.
		f, err := os.Open(tgz)
		if err != nil {
			return err
		}
		defer f.Close()
		unpack = sys.Cmd{
			Name:  "tar",
			Args:  []string{"-xzf", "-", "--strip-components=1"},
			Stdin: f,
			Dir:   s.DocRoot,
			User:  s.User,
		}
	}
	return m.run(ctx, "Unpacking WordPress", unpack)
}

func (m *Manager) installWPCLI(ctx context.Context) error {
	bin := m.wpCLIBin()
	if st, err := os.Stat(bin); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
		return nil
	}
	u := m.ui()
	tmp, err := os.MkdirTemp("", "meow-wpcli-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	phar := filepath.Join(tmp, "wp-cli.phar")
	u.Info("Downloading wp-cli")
	gotSum, err := m.downloadAndHash(ctx, wpCLIBinURL, phar, sha512.New())
	if err != nil {
		return err
	}
	sumBody, err := m.fetchBytes(ctx, wpCLIBinURL+".sha512")
	want := ""
	if err == nil {
		if fields := strings.Fields(string(sumBody)); len(fields) > 0 {
			want = fields[0]
		}
	}
	if want == "" || want != gotSum {
		return fmt.Errorf("wp-cli checksum mismatch: got %s, want %s", gotSum, want)
	}

	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	data, err := os.ReadFile(phar)
	if err != nil {
		return err
	}
	if err := sys.WriteFile(bin, data, 0o755); err != nil {
		return err
	}
	u.OK("wp-cli installed: %s", bin)
	return nil
}

func (m *Manager) writeConfig(ctx context.Context, docroot, dbName, dbUser, dbPass string) error {
	saltsBytes, err := m.fetchBytes(ctx, wpSaltURL)
	salts := strings.TrimRight(string(saltsBytes), "\n")
	if err != nil || !strings.Contains(salts, "AUTH_KEY") {
		return errors.New("Could not fetch WordPress salts from api.wordpress.org.")
	}
	cfg := fmt.Sprintf(`<?php
define('DB_NAME', '%s');
define('DB_USER', '%s');
define('DB_PASSWORD', '%s');
define('DB_HOST', 'localhost');
define('DB_CHARSET', 'utf8mb4');
define('DB_COLLATE', '');
define('DISALLOW_FILE_EDIT', true);
%s
$table_prefix = 'wp_';
define('WP_DEBUG', false);
if (!defined('ABSPATH')) { define('ABSPATH', __DIR__ . '/'); }
require_once ABSPATH . 'wp-settings.php';
`, dbName, dbUser, dbPass, salts)
	return sys.WriteFile(filepath.Join(docroot, "wp-config.php"), []byte(cfg), 0o640)
}

func (m *Manager) coreInstall(ctx context.Context, s site.Site) error {
	if m.SkipCoreInstall {
		return nil
	}
	domain, docroot := s.Domain, s.DocRoot
	var user, email, title, pass string
	var err error
	if m.Admin != nil {
		user = m.Admin.User
		if user == "" {
			user = "admin"
		}
		email = m.Admin.Email
		if email == "" {
			email = "admin@" + domain
		}
		title = m.Admin.Title
		if title == "" {
			title = domain
		}
		pass = m.Admin.Password
	} else {
		if m.getenv("MEOW_WP_ADMIN_USER") == "" {
			if m.Prompter == nil {
				return ui.ErrNoInput
			}
			ok, err := m.Prompter.AskYN("WP_CORE", "Create the WordPress admin account now?", false)
			if err != nil {
				return err
			}
			if !ok {
				return nil
			}
		}
		if m.Prompter == nil {
			return ui.ErrNoInput
		}
		user, err = m.Prompter.Ask("WP_ADMIN_USER", "Admin username", "admin")
		if err != nil {
			return err
		}
		email, err = m.Prompter.Ask("WP_ADMIN_EMAIL", "Admin email", "admin@"+domain)
		if err != nil {
			return err
		}
		title, err = m.Prompter.Ask("WP_TITLE", "Site title", domain)
		if err != nil {
			return err
		}
		pass = m.getenv("MEOW_WP_ADMIN_PASSWORD")
	}
	if pass == "" {
		pass, err = m.randPass(24)
		if err != nil {
			return err
		}
		if m.Store == nil {
			return errors.New("credentials store is not configured")
		}
		key := "wp_" + nonAlnumRe.ReplaceAllString(domain, "_") + "_admin_password"
		if err := m.Store.Set(key, pass); err != nil {
			return err
		}
	}
	args := []string{
		"--path=" + docroot,
		"core",
		"install",
		"--url=http://" + domain,
		"--title=" + title,
		"--admin_user=" + user,
		"--admin_password=" + pass,
		"--admin_email=" + email,
		"--skip-email",
	}
	install := sys.Cmd{
		Name: m.Distro.PHPCLI(s.PHP),
		Args: append([]string{m.wpCLIBin(), "--allow-root"}, args...),
	}
	if s.User != "" {
		paths, err := isolation.PathsFor(m.Sites.State.Root, domain)
		if err != nil {
			return err
		}
		// Other accounts can read a process's arguments.
		args[slices.Index(args, "--admin_password="+pass)] = "--prompt=admin_password"
		install.Args = append([]string{m.wpCLIBin()}, args...)
		install.Stdin = strings.NewReader(pass + "\n")
		// After a prompt wp-cli prints the whole command, password included,
		// and our log keeps what is printed. Errors go to stderr.
		install.Stdout = io.Discard
		install.Env = sys.UserEnv(s.User, paths.Tmp)
		install.Dir = docroot
		install.User = s.User
	}
	return m.run(ctx, "Running the WordPress installer", install)
}

func (m *Manager) randPass(n int) (string, error) {
	if m.Rand == nil {
		return secrets.RandPass(n)
	}
	out := make([]byte, 0, n)
	buf := make([]byte, 64)
	const limit = 256 - 256%len(passChars)
	for len(out) < n {
		k, err := m.Rand.Read(buf)
		if k > 0 {
			for _, b := range buf[:k] {
				if int(b) < limit && len(out) < n {
					out = append(out, passChars[int(b)%len(passChars)])
				}
			}
		}
		if err != nil {
			if len(out) == n {
				break
			}
			return "", err
		}
	}
	return string(out), nil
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

func (m *Manager) downloadAndHash(ctx context.Context, url, dest string, h hash.Hash) (string, error) {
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
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
