//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/panel.sh)

// Package panel manages the meow-panel web UI behind nginx basic auth and HTTPS
// (port of init/modules/panel.sh).
package panel

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"meow/internal/core/hostdb"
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
	"meow/internal/core/update"
	"meow/templates"
)

const (
	defaultBinPath = "/usr/local/bin/meow-panel"
	defaultDataDir = "/var/lib/meow-panel"
	defaultUnitDir = "/etc/systemd/system"
	panelSysUser   = "lemp"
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
	Domain        string
	Binary        string
	HTPasswd      *bool // nil = prompt (or default false when MEOW_YES=1)
	HTPasswdUser  string
	HTPasswdPass  string
	AdminUser     string
	AdminPass     string
	AdminPrepared bool   // blank prepared password requests generation
	HTTP          bool   // explicit public HTTP, with no certificate issuance
	ACMEmail      string // ACME contact collected before confirmation
	DeferHTTPS    bool   // install HTTPS-only access, then obtain a certificate separately
}

// Manager installs, removes, and rotates credentials for meow-panel.
type Manager struct {
	BinPath   string // default /usr/local/bin/meow-panel
	DataDir   string // default /var/lib/meow-panel
	UnitDir   string // default /etc/systemd/system
	PanelURL  string // default GitHub latest release download URL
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

	InstallActivity   func(string)
	DeferAdminHandoff func(func() error)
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

// Install installs the panel and reports the outcome on the configured UI.
func (m *Manager) Install(ctx context.Context, opts InstallOptions) error {
	_, err := m.InstallWithResult(ctx, opts)
	return err
}

// InstallWithResult installs the panel and returns the access outcome.
func (m *Manager) InstallWithResult(ctx context.Context, opts InstallOptions) (InstallResult, error) {
	return m.installWithAccess(ctx, opts, nil)
}

// InstallPrepared applies reviewed settings only if the access plan still
// matches the current vhost. A changed vhost can require new credentials or
// contact details, so the operator must review the new plan first.
func (m *Manager) InstallPrepared(ctx context.Context, opts InstallOptions, reviewed AccessPlan) (InstallResult, error) {
	return m.installWithAccess(ctx, opts, &reviewed)
}

func (m *Manager) installWithAccess(ctx context.Context, opts InstallOptions, reviewed *AccessPlan) (InstallResult, error) {
	var result InstallResult
	err := m.install(ctx, opts, reviewed, &result)
	return result, err
}

func (m *Manager) install(ctx context.Context, opts InstallOptions, reviewed *AccessPlan, result *InstallResult) error {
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
	accessPlan, err := m.PlanAccess(opts)
	if err != nil {
		return err
	}
	if reviewed != nil && *reviewed != accessPlan {
		return errors.New("panel access changed after review; review setup again")
	}
	conf := m.Layout.Vhost(domain)

	binPath := m.binPath()
	dataDir := m.dataDir()
	unitDir := m.unitDir()
	ht := m.Layout.Htpasswd("panel")

	if u.DrySkip(fmt.Sprintf("install the panel to %s, units meow-panel + meow-helper, vhost %s, htpasswd %s, access via %s", binPath, conf, ht, accessPlan.mode)) {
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
	if err := hostdb.ConfigurePanel(ctx, m.State.Root, unitDir, binPath, m.Runner); err != nil {
		return err
	}
	adminSetup, err := m.initializeAdmin(ctx, adminUser, adminPass)
	if err != nil {
		return err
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
	for _, unit := range []string{"meow-helper.service", "meow-panel.service"} {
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

	authBlock := ""
	if htEnabled && !accessPlan.RetainsHTTPS() {
		if st, err := os.Stat(ht); err == nil && st.Size() > 0 && opts.HTPasswdPass == "" && opts.HTPasswdUser == "" {
			u.OK("Keeping the existing %s", ht)
		} else {
			if m.Login == nil {
				return errors.New("login manager is not configured")
			}
			if _, err := m.Login.CreateWith("panel", htUser, htPass); err != nil {
				return err
			}
		}
		authBlock = fmt.Sprintf("    auth_basic \"meow-lemp panel\";\n    auth_basic_user_file %s;", ht)
	}

	if !accessPlan.RetainsHTTPS() {
		if err := m.writeInstallVhost(ctx, accessPlan, conf, authBlock); err != nil {
			return err
		}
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

	if m.InstallActivity != nil {
		m.InstallActivity("Starting panel services")
	}
	helperActive := m.Svc.Active(ctx, "meow-helper")
	panelActive := m.Svc.Active(ctx, "meow-panel")
	if err := m.Svc.Enable(ctx, "meow-helper"); err != nil {
		return err
	}
	if helperActive {
		if err := m.Svc.Restart(ctx, "meow-helper"); err != nil {
			return err
		}
	}
	if err := m.Svc.Enable(ctx, "meow-panel"); err != nil {
		return err
	}
	if panelActive {
		if _, err := m.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"try-restart", hostdb.DatabaseService}}); err != nil {
			return err
		}
		if err := m.Svc.Restart(ctx, "meow-panel"); err != nil {
			return err
		}
	}
	if m.InstallActivity != nil {
		switch {
		case accessPlan.NeedsCertificate() && opts.DeferHTTPS:
			m.InstallActivity("Keeping panel access pending HTTPS")
		case accessPlan.NeedsCertificate():
			m.InstallActivity("Requesting a Let's Encrypt certificate")
		case accessPlan.RetainsHTTPS():
			m.InstallActivity("Checking HTTPS and certificate renewal")
		default:
			m.InstallActivity("Finishing panel access")
		}
	}
	access, err := m.installAccess(ctx, accessPlan, opts.ACMEmail, opts.DeferHTTPS)
	if err != nil {
		return err
	}
	if htEnabled && !accessPlan.RetainsHTTPS() {
		access.BasicAuthCredentialsPath = m.credsPath()
	}
	*result = access
	if m.DeferAdminHandoff != nil {
		m.DeferAdminHandoff(func() error { return m.showAdminSetup(adminSetup) })
		return nil
	}
	u.Summary("Panel", "URL", access.URL(), "Retry HTTPS", access.RetryHTTPS(), "Status", access.Status(),
		"Automatic renewal", access.RenewalStatus(), "Basic-auth credentials", access.BasicAuthCredentialsPath)
	return m.showAdminSetup(adminSetup)
}

func (m *Manager) writeInstallVhost(ctx context.Context, p AccessPlan, conf, authBlock string) error {
	domain := p.domain
	hsts, gate := "", ""
	if p.NeedsCertificate() {
		hsts = `    add_header Strict-Transport-Security "max-age=31536000" always;`
		// Keep the app inaccessible on HTTP while Certbot configures HTTPS.
		// The nginx plugin can still serve its separate HTTP-01 location.
		gate = `        if ($scheme = http) { return 503; }`
	}
	body, err := render.FS(templates.FS, "panel/panel-vhost.conf", map[string]string{
		"DOMAIN": domain, "AUTH_BLOCK": authBlock, "HSTS_BLOCK": hsts, "HTTP_GATE": gate,
	})
	if err != nil {
		return err
	}
	if err := m.Txn.Begin(conf); err != nil {
		return err
	}
	if err := m.Vhosts.Write(domain, "panel", "", "", body); err != nil {
		_ = m.Txn.Rollback()
		return err
	}
	return m.Txn.Commit(ctx, false, "nginx")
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
	if adminUser == "" && !opts.AdminPrepared && m.Prompter != nil {
		adminUser, err = m.Prompter.Ask("PANEL_ADMIN_USER", "Panel admin username", "admin")
		if err != nil {
			return false, "", "", "", "", err
		}
	}
	if adminUser == "" {
		adminUser = "admin"
	}
	if adminPass == "" && !opts.AdminPrepared && m.Prompter != nil {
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
	asset, err := update.AssetName(update.EditionFull, m.Arch)
	if err != nil {
		return fmt.Errorf("Unsupported CPU: %s", m.Arch)
	}

	u := m.ui()
	u.Info("Downloading the panel")
	rel, err := update.FetchRelease(ctx, m.HTTP, update.ReleaseURL(m.PanelURL, ""), asset, []string{"meow-panel"}, func() {
		u.OK("Panel checksum verified")
	})
	if err != nil {
		var checksumErr *update.ReleaseChecksumError
		var missingErr *update.MissingReleaseBinaryError
		switch {
		case errors.As(err, &checksumErr):
			return errors.New("Panel checksum mismatch - not installing.")
		case errors.As(err, &missingErr):
			return errors.New("The tarball has no meow-panel binary.")
		default:
			return err
		}
	}
	defer rel.Cleanup()
	return copyFile(filepath.Join(rel.Dir, "meow-panel"), dst, 0o755)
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
		_, _ = m.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"disable", "--now", "meow-panel", "meow-helper", hostdb.DatabaseSocket, hostdb.DatabaseService}})
	}
	unitDir := m.unitDir()
	for _, p := range []string{
		filepath.Join(unitDir, "meow-panel.service"),
		filepath.Join(unitDir, "meow-helper.service"),
		filepath.Join(unitDir, hostdb.DatabaseService),
		filepath.Join(unitDir, hostdb.DatabaseSocket),
		filepath.Join(unitDir, hostdb.PanelDependency),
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
