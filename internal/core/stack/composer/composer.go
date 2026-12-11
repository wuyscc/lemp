//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/composer.sh)

// Package composer installs and runs Composer.
package composer

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const (
	defaultBin   = "/usr/local/bin/composer"
	sigURL       = "https://composer.github.io/installer.sig"
	installerURL = "https://getcomposer.org/installer"
)

// HTTPDoer performs HTTP requests (for example *http.Client).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Distro is what composer needs from the distro adapter.
type Distro interface {
	PHPCLI(ver string) string
	PkgInstall(ctx context.Context, desc string, pkgs ...string) error
}

// Manager installs and invokes Composer.
type Manager struct {
	Bin        string // default /usr/local/bin/composer
	Root       string
	HTTP       HTTPDoer
	Runner     sys.Runner
	UI         *ui.UI
	Distro     Distro
	DefaultPHP string
	LookPath   func(string) (string, error) // nil -> exec.LookPath
}

func (m *Manager) bin() string {
	b := m.Bin
	if b == "" {
		b = defaultBin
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
		return m.UI.RunWithDiagnostics(ctx, desc, c)
	}
	_, err := m.Runner.Run(ctx, c)
	return err
}

func (m *Manager) lookPath(file string) (string, error) {
	if m.LookPath != nil {
		return m.LookPath(file)
	}
	return exec.LookPath(file)
}

// Installed reports whether an executable Composer is at m.Bin.
func (m *Manager) Installed() bool {
	st, err := os.Stat(m.bin())
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// Install ensures Composer is installed at m.Bin, downloading and verifying
// its installer SHA-384 signature when missing.
func (m *Manager) Install(ctx context.Context, phpVer string) error {
	if phpVer == "" {
		phpVer = m.DefaultPHP
	}
	if phpVer == "" {
		return errors.New("No PHP installed.")
	}
	u := m.ui()
	bin := m.bin()
	if m.Installed() {
		u.OK("Composer already installed - keeping it")
		return nil
	}
	if u.DrySkip("install Composer to " + bin) {
		return nil
	}

	if _, err := m.lookPath("unzip"); err != nil && m.Distro != nil {
		if err := m.Distro.PkgInstall(ctx, "Installing unzip (Composer needs it)", "unzip"); err != nil {
			return err
		}
	}

	sigBytes, err := m.fetchBytes(ctx, sigURL)
	if err != nil {
		return errors.New("Could not fetch the Composer installer signature.")
	}
	wantSig := strings.TrimSpace(string(sigBytes))

	tmp, err := os.MkdirTemp("", "meow-composer-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	setupPath := filepath.Join(tmp, "setup.php")
	u.Info("Downloading the Composer installer")
	gotSig, err := m.downloadAndHash384(ctx, installerURL, setupPath)
	if err != nil {
		return err
	}
	if wantSig == "" || wantSig != gotSig {
		return fmt.Errorf("composer installer checksum mismatch: got %s, want %s", gotSig, wantSig)
	}
	u.OK("Composer installer signature verified")

	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return err
	}
	phpCLI := m.Distro.PHPCLI(phpVer)
	if err := m.run(ctx, "Installing Composer", sys.Cmd{
		Name: phpCLI,
		Args: []string{
			setupPath,
			"--install-dir=" + filepath.Dir(bin),
			"--filename=" + filepath.Base(bin),
		},
		Env: append(os.Environ(), "COMPOSER_ALLOW_SUPERUSER=1", "COMPOSER_HOME="+tmp),
	}); err != nil {
		return err
	}
	u.OK("Composer installed: %s", bin)
	return nil
}

// Run executes Composer with phpVer and args under COMPOSER_ALLOW_SUPERUSER=1.
func (m *Manager) Run(ctx context.Context, phpVer string, args ...string) error {
	return m.exec(ctx, phpVer, sys.Cmd{Env: []string{"COMPOSER_ALLOW_SUPERUSER=1"}}, args)
}

// RunAs is Run as the account user, which keeps what Composer writes outside
// the project under dir. Packages can run any code, so it is never root.
func (m *Manager) RunAs(ctx context.Context, phpVer, user, dir string, args ...string) error {
	return m.exec(ctx, phpVer, sys.Cmd{
		Env:  append(sys.UserEnv(user, dir), "COMPOSER_HOME="+filepath.Join(dir, "composer")),
		Dir:  dir,
		User: user,
	}, args)
}

func (m *Manager) exec(ctx context.Context, phpVer string, c sys.Cmd, args []string) error {
	if phpVer == "" {
		phpVer = m.DefaultPHP
	}
	if phpVer == "" {
		return errors.New("No PHP installed.")
	}
	c.Name = m.Distro.PHPCLI(phpVer)
	c.Args = append([]string{m.bin()}, args...)
	_, err := m.Runner.Run(ctx, c)
	return err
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

func (m *Manager) downloadAndHash384(ctx context.Context, url, dest string) (string, error) {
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
	h := sha512.New384()
	if _, err := io.Copy(io.MultiWriter(f, h), resp.Body); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
