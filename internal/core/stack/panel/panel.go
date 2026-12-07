//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/panel.sh)

// Package panel manages the lemp-panel web UI behind nginx basic auth and HTTPS
// (port of init/modules/panel.sh).
package panel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/render"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
	"meow/internal/core/ui"
	"meow/templates"
)

const (
	defaultBinPath  = "/usr/local/bin/lemp-panel"
	defaultDataDir  = "/var/lib/lemp-panel"
	defaultUnitDir  = "/etc/systemd/system"
	defaultPanelURL = "https://gitlab.com/meow-lemp/meow/-/releases/permalink/latest/downloads"
	panelSysUser    = "lemp"
)

// HTTPDoer performs HTTP requests (for example *http.Client).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Distro is what panel needs from the distro adapter.
type Distro interface {
	SELinuxProxy(ctx context.Context) error
}

// InstallOptions configures Manager.Install.
type InstallOptions struct {
	Domain       string
	Binary       string
	HTPasswd     *bool // nil = prompt (or default false when MEOW_YES=1)
	HTPasswdUser string
	HTPasswdPass string
	AdminUser    string
	AdminPass    string
}

// Manager installs, removes, and rotates credentials for lemp-panel.
type Manager struct {
	BinPath   string // default /usr/local/bin/lemp-panel
	DataDir   string // default /var/lib/lemp-panel
	UnitDir   string // default /etc/systemd/system
	PanelURL  string // default https://gitlab.com/meow-lemp/meow/-/releases/permalink/latest/downloads
	Arch      string // from osinfo.Info.Arch
	Runner    sys.Runner
	UI        *ui.UI
	Prompter  *ui.Prompter
	HTTP      HTTPDoer
	Distro    Distro
	Layout    nginx.Layout
	Vhosts    site.Vhosts
	Txn       *txn.Txn
	Svc       svc.Manager
	Login     *login.Manager
	Certbot   *certbot.Manager
	State     state.Store
	CredsPath string // for summary display
}

func (m *Manager) binPath() string {
	if m.BinPath != "" {
		return m.BinPath
	}
	return defaultBinPath
}

func (m *Manager) dataDir() string {
	if m.DataDir != "" {
		return m.DataDir
	}
	return defaultDataDir
}

func (m *Manager) unitDir() string {
	if m.UnitDir != "" {
		return m.UnitDir
	}
	return defaultUnitDir
}

func (m *Manager) panelURL() string {
	if m.PanelURL != "" {
		return strings.TrimRight(m.PanelURL, "/")
	}
	return defaultPanelURL
}

func (m *Manager) ui() *ui.UI {
	if m.UI != nil {
		return m.UI
	}
	return ui.New(ui.Options{Runner: m.Runner})
}

func (m *Manager) uiRunner(u *ui.UI, desc string) sys.Runner {
	return sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		return sys.Result{}, u.Run(ctx, desc, c)
	})
}

func (m *Manager) httpClient() HTTPDoer {
	if m.HTTP != nil {
		return m.HTTP
	}
	return &http.Client{Timeout: 60 * time.Second}
}

func (m *Manager) credsPath() string {
	if m.CredsPath != "" {
		return m.CredsPath
	}
	if m.Login != nil && m.Login.Store != nil && m.Login.Store.Path != "" {
		return m.Login.Store.Path
	}
	return "credentials"
}

// Domain returns the domain of the installed panel vhost (type=panel), or "".
func (m *Manager) Domain() (string, error) {
	domains, err := m.Vhosts.List()
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	for _, d := range domains {
		typ, err := m.Vhosts.Get(d, "type")
		if err == nil && typ == "panel" {
			return d, nil
		}
	}
	return "", nil
}

// Install installs lemp-panel, creates its system user and data dir, writes
// systemd units and nginx vhost, enables the services, and provisions HTTPS.
func (m *Manager) Install(ctx context.Context, opts InstallOptions) error {
	u := m.ui()
	domain := strings.ToLower(opts.Domain)
	if !site.ValidDomain(domain) {
		return errors.New("Usage: meow panel install --domain DOMAIN [--binary PATH]")
	}
	if _, err := os.Stat(m.State.EnvFile()); err != nil {
		return fmt.Errorf("%s is missing - run 'meow install' first.", m.State.EnvFile())
	}
	if opts.Binary != "" {
		st, err := os.Stat(opts.Binary)
		if err != nil || st.IsDir() {
			return fmt.Errorf("No such file: %s", opts.Binary)
		}
	}
	conf := m.Layout.Vhost(domain)
	if _, err := os.Stat(conf); err == nil {
		typ, err := m.Vhosts.Get(domain, "type")
		if err != nil || typ != "panel" {
			return fmt.Errorf("%s exists and is not a panel vhost.", conf)
		}
	}

	binPath := m.binPath()
	dataDir := m.dataDir()
	unitDir := m.unitDir()
	ht := m.Layout.Htpasswd("panel")

	if u.DrySkip(fmt.Sprintf("install the panel to %s, units lemp-panel + lemp-panel-helper, vhost %s, htpasswd %s, then HTTPS", binPath, conf, ht)) {
		return nil
	}

	u.Title("Panel")

	if err := sys.EnsureSystemUser(ctx, m.Runner, panelSysUser, dataDir); err != nil {
		return err
	}

	if err := m.ensureBinary(ctx, opts.Binary, binPath); err != nil {
		return err
	}

	htEnabled, htUser, htPass, adminUser, adminPass, err := m.resolveAuthOpts(opts)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return err
	}
	if adminUser != "admin" || adminPass != "" {
		if err := u.Run(ctx, "Configuring panel admin account", sys.Cmd{
			Name: binPath,
			Args: []string{"init-admin", "-data", dataDir, "-user", adminUser, "-pass", adminPass},
		}); err != nil {
			return err
		}
	}
	if err := sys.ChownR(ctx, m.uiRunner(u, "Setting ownership on "+dataDir), dataDir, panelSysUser, panelSysUser); err != nil {
		return err
	}
	if err := os.Chmod(dataDir, 0o750); err != nil {
		return err
	}

	if err := os.MkdirAll(unitDir, 0o755); err != nil {
		return err
	}
	vars := map[string]string{"BIN": binPath}
	for _, unit := range []string{"lemp-panel-helper.service", "lemp-panel.service"} {
		body, err := render.FS(templates.FS, "panel/"+unit, vars)
		if err != nil {
			return err
		}
		if err := sys.WriteFile(filepath.Join(unitDir, unit), []byte(body), 0o644); err != nil {
			return err
		}
	}

	if err := u.Run(ctx, "Reloading systemd", sys.Cmd{Name: "systemctl", Args: []string{"daemon-reload"}}); err != nil {
		return err
	}
	if m.Distro != nil {
		if err := m.Distro.SELinuxProxy(ctx); err != nil {
			return err
		}
	}

	var pass string
	authBlock := ""
	if htEnabled {
		if st, err := os.Stat(ht); err == nil && st.Size() > 0 && opts.HTPasswdPass == "" && opts.HTPasswdUser == "" {
			u.OK("Keeping the existing %s", ht)
		} else {
			if m.Login == nil {
				return errors.New("login manager is not configured")
			}
			pass, err = m.Login.CreateWith("panel", htUser, htPass)
			if err != nil {
				return err
			}
		}
		authBlock = fmt.Sprintf("    auth_basic \"meow-lemp panel\";\n    auth_basic_user_file %s;", ht)
	}

	vhostBody, err := render.FS(templates.FS, "panel/panel-vhost.conf", map[string]string{
		"DOMAIN":     domain,
		"AUTH_BLOCK": authBlock,
	})
	if err != nil {
		return err
	}
	if err := m.Txn.Begin(conf); err != nil {
		return err
	}
	if err := m.Vhosts.Write(domain, "panel", "", "", vhostBody); err != nil {
		_ = m.Txn.Rollback()
		return err
	}
	if err := m.Txn.Commit(ctx, false, "nginx"); err != nil {
		return err
	}

	if !u.DryRun() {
		for _, dir := range []struct {
			path string
			perm os.FileMode
		}{
			{"/var/lib/lemp", 0o755},
			{"/var/backups/lemp", 0o700},
			{"/root/.meow-lemp", 0o700},
		} {
			if err := os.MkdirAll(filepath.Join(m.State.Root, dir.path), dir.perm); err != nil {
				return err
			}
		}
	}

	helperActive := m.Svc.Active(ctx, "lemp-panel-helper")
	panelActive := m.Svc.Active(ctx, "lemp-panel")
	if err := m.Svc.Enable(ctx, "lemp-panel-helper"); err != nil {
		return err
	}
	if helperActive {
		if err := m.Svc.Restart(ctx, "lemp-panel-helper"); err != nil {
			return err
		}
	}
	if err := m.Svc.Enable(ctx, "lemp-panel"); err != nil {
		return err
	}
	if panelActive {
		if err := m.Svc.Restart(ctx, "lemp-panel"); err != nil {
			return err
		}
	}
	scheme := "https"
	if m.Certbot != nil {
		if err := m.Certbot.SSL(ctx, certbot.Options{Domain: domain}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			scheme = "http"
			u.Warn("HTTPS certificate could not be issued (%v); panel is available over HTTP. Run 'meow ssl %s' once DNS and port 80 point to this server.", err, domain)
		}
	}

	credsPath := m.credsPath()
	summaryKV := []string{"URL", fmt.Sprintf("%s://%s/", scheme, domain)}
	if htEnabled {
		passDisplay := pass
		if passDisplay == "" {
			passDisplay = fmt.Sprintf("(existing, see %s)", credsPath)
		}
		summaryKV = append(summaryKV,
			"Basic-auth user", htUser,
			"Basic-auth password", passDisplay,
			"Credentials", credsPath,
		)
	}
	adminPassDisplay := "journalctl -u lemp-panel --no-pager | head -n 30"
	if adminPass != "" {
		adminPassDisplay = "(as configured)"
	}
	summaryKV = append(summaryKV,
		"Panel admin user", adminUser,
		"Panel admin password", adminPassDisplay,
	)
	u.Summary("Panel", summaryKV...)
	return nil
}

func (m *Manager) resolveAuthOpts(opts InstallOptions) (htEnabled bool, htUser, htPass, adminUser, adminPass string, err error) {
	if opts.HTPasswd != nil {
		htEnabled = *opts.HTPasswd
	} else if m.Prompter != nil {
		htEnabled, err = m.Prompter.AskYN("PANEL_HTPASSWD", "Protect panel with HTTP basic auth (htpasswd)?", false)
		if err != nil {
			return false, "", "", "", "", err
		}
	}
	htUser = opts.HTPasswdUser
	htPass = opts.HTPasswdPass
	if htEnabled {
		if htUser == "" && m.Prompter != nil {
			htUser, err = m.Prompter.Ask("PANEL_HTPASSWD_USER", "Basic-auth username", "panel")
			if err != nil {
				return false, "", "", "", "", err
			}
		}
		if htUser == "" {
			htUser = "panel"
		}
		if htPass == "" && m.Prompter != nil {
			htPass, err = m.Prompter.AskSecret("PANEL_HTPASSWD_PASS", "Basic-auth password (empty to generate)")
			if err != nil {
				return false, "", "", "", "", err
			}
		}
	}
	adminUser = opts.AdminUser
	adminPass = opts.AdminPass
	if adminUser == "" && m.Prompter != nil {
		adminUser, err = m.Prompter.Ask("PANEL_ADMIN_USER", "Panel admin username", "admin")
		if err != nil {
			return false, "", "", "", "", err
		}
	}
	if adminUser == "" {
		adminUser = "admin"
	}
	if adminPass == "" && m.Prompter != nil {
		adminPass, err = m.Prompter.AskSecret("PANEL_ADMIN_PASS", "Panel admin password (empty to generate)")
		if err != nil {
			return false, "", "", "", "", err
		}
	}
	return htEnabled, htUser, htPass, adminUser, adminPass, nil
}

func (m *Manager) ensureBinary(ctx context.Context, src, dst string) error {
	if src == "" {
		if _, err := os.Stat(dst); err == nil && !isLegacyPanelBinary(dst) {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp := dst + ".new"
	defer os.Remove(tmp)

	if src != "" {
		if err := copyFile(src, tmp, 0o755); err != nil {
			return err
		}
	} else {
		if err := m.fetchBinary(ctx, tmp); err != nil {
			return err
		}
	}

	if err := sys.Chown(ctx, m.uiRunner(m.ui(), "Setting ownership on "+dst), tmp, "root", "root"); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func isLegacyPanelBinary(p string) bool {
	data, err := os.ReadFile(p)
	if err != nil {
		return false
	}
	return bytes.Contains(data, []byte("-meow-bin"))
}

func (m *Manager) fetchBinary(ctx context.Context, dst string) error {
	u := m.ui()
	arch, err := mapArch(m.Arch)
	if err != nil {
		return err
	}
	tgzURL := fmt.Sprintf("%s/meowlemp-linux-%s.tar.gz", m.panelURL(), arch)

	tmpDir, err := os.MkdirTemp("", "meow-panel-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	tgzPath := filepath.Join(tmpDir, "panel.tar.gz")
	u.Info("Downloading the panel")
	gotSum, err := m.downloadAndHash(ctx, tgzURL, tgzPath)
	if err != nil {
		return err
	}

	sumBytes, err := m.fetchBytes(ctx, tgzURL+".sha256")
	want := ""
	if err == nil {
		if fields := strings.Fields(string(sumBytes)); len(fields) > 0 {
			want = fields[0]
		}
	}
	if want == "" || want != gotSum {
		return errors.New("Panel checksum mismatch - not installing.")
	}
	u.OK("Panel checksum verified")

	return extractPanelBinary(tgzPath, dst)
}

func mapArch(arch string) (string, error) {
	switch arch {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	default:
		return "", fmt.Errorf("Unsupported CPU: %s", arch)
	}
}

func (m *Manager) downloadAndHash(ctx context.Context, url, dst string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	f, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, h), resp.Body)
	closeErr := f.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (m *Manager) fetchBytes(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 4096))
}

func extractPanelBinary(tgzPath, dst string) error {
	f, err := os.Open(tgzPath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if path.Base(hdr.Name) == "lemp-panel" {
			out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, tr)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			return closeErr
		}
	}
	return errors.New("The tarball has no lemp-panel binary.")
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// Remove uninstalls the panel vhost, htpasswd, systemd units, and binary,
// keeping DataDir intact.
func (m *Manager) Remove(ctx context.Context) error {
	u := m.ui()
	domain, err := m.Domain()
	if err != nil {
		return err
	}
	if m.Prompter != nil {
		ok, err := m.Prompter.AskYN("REMOVE", fmt.Sprintf("Remove the panel (its data in %s is kept)?", m.dataDir()), false)
		if err != nil {
			return err
		}
		if !ok {
			u.Info("Cancelled.")
			return nil
		}
	}
	if u.DrySkip("remove the panel") {
		return nil
	}

	ht := m.Layout.Htpasswd("panel")
	files := []string{ht}
	if domain != "" {
		files = append(files, m.Layout.Vhost(domain))
	}
	if err := m.Txn.Begin(files...); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			_ = m.Txn.Rollback()
			return err
		}
	}
	if err := m.Txn.Commit(ctx, false, "nginx"); err != nil {
		return err
	}

	if m.Runner != nil {
		_, _ = m.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"disable", "--now", "lemp-panel", "lemp-panel-helper"}})
	}
	unitDir := m.unitDir()
	for _, p := range []string{
		filepath.Join(unitDir, "lemp-panel.service"),
		filepath.Join(unitDir, "lemp-panel-helper.service"),
		m.binPath(),
	} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if m.Runner != nil {
		_, _ = m.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"daemon-reload"}})
	}
	u.OK("Panel removed.")
	return nil
}

// Passwd rotates the panel basic-auth password and returns the new password.
func (m *Manager) Passwd(ctx context.Context) (string, error) {
	u := m.ui()
	ht := m.Layout.Htpasswd("panel")
	st, err := os.Stat(ht)
	if err != nil || st.Size() == 0 {
		return "", errors.New("The panel is not installed.")
	}
	if u.DrySkip("rotate the panel basic-auth password") {
		return "", nil
	}
	if m.Login == nil {
		return "", errors.New("login manager is not configured")
	}
	pass, err := m.Login.Create("panel")
	if err != nil {
		return "", err
	}
	u.Summary("Panel login",
		"Basic-auth user", "panel",
		"Basic-auth password", pass,
		"Credentials", m.credsPath(),
	)
	return pass, nil
}
