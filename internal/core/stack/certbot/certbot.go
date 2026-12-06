//lint:file-ignore ST1005 error texts match the bash oracle (init/modules/certbot.sh)

// Package certbot issues and renews Let's Encrypt certificates via certbot's
// nginx plugin (port of init/modules/certbot.sh).
package certbot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/fsx"
	"meow/internal/core/prompt"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

const defaultHookPath = "/etc/letsencrypt/renewal-hooks/deploy/meow-lemp-nginx.sh"

// HTTPDoer performs HTTP requests (for example *http.Client).
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Distro is what certbot needs from the distro adapter.
type Distro interface {
	CertbotInstall(ctx context.Context) error
	CertbotTimer() string
}

// Options configures a certificate request.
type Options struct {
	Domain string
	WWW    bool
}

// Manager issues Let's Encrypt certificates and configures automatic renewal.
type Manager struct {
	Runner     sys.Runner
	UI         *ui.UI
	Prompter   *prompt.Prompter
	HTTP       HTTPDoer
	LookupHost func(ctx context.Context, host string) ([]string, error) // nil -> net.DefaultResolver.LookupHost
	LookPath   func(file string) (string, error)                        // nil -> exec.LookPath
	Distro     Distro
	Layout     nginx.Layout
	State      state.Store
	Svc        svc.Manager
	HookPath   string // default /etc/letsencrypt/renewal-hooks/deploy/meow-lemp-nginx.sh
	Staging    bool
	Email      string // injected MEOW_SSL_EMAIL
	Yes        bool   // injected MEOW_YES
	Root       string
}

func (m *Manager) ui() *ui.UI {
	if m.UI != nil {
		return m.UI
	}
	return ui.New(ui.Options{Runner: m.Runner})
}

func (m *Manager) hookPath() string {
	if m.HookPath != "" {
		return m.HookPath
	}
	if m.Root == "" {
		return defaultHookPath
	}
	return filepath.Join(m.Root, defaultHookPath)
}

func (m *Manager) lookupHost(ctx context.Context, host string) ([]string, error) {
	if m.LookupHost != nil {
		return m.LookupHost(ctx, host)
	}
	return net.DefaultResolver.LookupHost(ctx, host)
}

func (m *Manager) lookPath(file string) (string, error) {
	if m.LookPath != nil {
		return m.LookPath(file)
	}
	return exec.LookPath(file)
}

func (m *Manager) httpClient() HTTPDoer {
	if m.HTTP != nil {
		return m.HTTP
	}
	return &http.Client{Timeout: 5 * time.Second}
}

func validEmail(email string) bool {
	at := strings.IndexByte(email, '@')
	return at > 0 && at < len(email)-1
}

// SSL issues a Let's Encrypt certificate for opts.Domain (and optionally www.<domain>)
// using certbot's nginx plugin, installs a reload deploy hook, and enables the
// renewal timer.
func (m *Manager) SSL(ctx context.Context, opts Options) error {
	u := m.ui()
	domain := strings.ToLower(opts.Domain)
	if !site.ValidDomain(domain) {
		return errors.New("Usage: meow ssl DOMAIN [--www]")
	}
	conf := m.Layout.Vhost(domain)
	if _, err := os.Stat(conf); err != nil {
		return fmt.Errorf("No site %s. Create it first: meow site add %s", domain, domain)
	}

	email := m.Email
	if email == "" {
		email = m.State.Get("acme_email")
	}
	if !u.DryRun() {
		if m.Prompter != nil {
			ans, err := m.Prompter.Ask("SSL_EMAIL", "Email for Let's Encrypt expiry notices", email)
			if err != nil {
				return err
			}
			email = ans
		}
		if !validEmail(email) {
			return errors.New("A valid email is required (set MEOW_SSL_EMAIL).")
		}
	}

	emailArg := email
	if emailArg == "" {
		emailArg = "you@example.com"
	}
	args := []string{"--nginx", "-d", domain}
	if opts.WWW {
		args = append(args, "-d", "www."+domain)
	}
	args = append(args, "--redirect", "--non-interactive", "--agree-tos", "-m", emailArg)
	if m.Staging {
		args = append(args, "--staging")
	}

	u.Title("HTTPS for " + domain)

	if !u.DryRun() {
		if err := m.dnsCheck(ctx, domain); err != nil {
			return err
		}
		if opts.WWW {
			if err := m.dnsCheck(ctx, "www."+domain); err != nil {
				return err
			}
		}
	}

	if !u.DrySkip("install certbot") {
		if _, err := m.lookPath("certbot"); err != nil {
			if m.Distro == nil {
				return errors.New("certbot is not installed and no distro adapter is configured")
			}
			if err := m.Distro.CertbotInstall(ctx); err != nil {
				return err
			}
		}
	}

	if err := u.Run(ctx, "Requesting the certificate", sys.Cmd{Name: "certbot", Args: args}); err != nil {
		return err
	}

	hook := m.hookPath()
	timer := ""
	if m.Distro != nil {
		timer = m.Distro.CertbotTimer()
	}
	if u.DrySkip(fmt.Sprintf("reload hook %s; enable %s", hook, timer)) {
		return nil
	}

	if m.State.Get("acme_email") == "" {
		if err := m.State.Set("acme_email", email); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		return err
	}
	if err := fsx.WriteFile(hook, []byte("#!/bin/sh\nsystemctl reload nginx\n"), 0o755); err != nil {
		return err
	}

	if timer != "" {
		if m.Runner != nil {
			_, _ = m.Runner.Run(ctx, sys.Cmd{Name: "systemctl", Args: []string{"enable", "--now", timer}})
		}
		if m.Svc.Runner != nil && m.Svc.Enabled(ctx, timer) {
			u.OK("Automatic renewal is on (%s)", timer)
		} else {
			u.Warn("Could not enable %s - renew manually with: certbot renew", timer)
		}
	}
	u.OK("HTTPS is live: https://%s/", domain)
	return nil
}

func (m *Manager) dnsCheck(ctx context.Context, host string) error {
	u := m.ui()
	addrs, _ := m.lookupHost(ctx, host)
	var ip4, ip6 string
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil {
			continue
		}
		if ip.To4() != nil {
			if ip4 == "" {
				ip4 = ip.String()
			}
		} else if ip6 == "" {
			ip6 = ip.String()
		}
	}

	mine4 := m.fetchIP(ctx, "https://api.ipify.org")
	mine6 := m.fetchIP(ctx, "https://api6.ipify.org")

	var bad []string
	if ip4 == "" && ip6 == "" {
		bad = append(bad, fmt.Sprintf("%s does not resolve yet", host))
	}
	if ip4 != "" && mine4 != "" && ip4 != mine4 {
		bad = append(bad, fmt.Sprintf("A record is %s but this server is %s", ip4, mine4))
	}
	if ip6 != "" && ip6 != mine6 {
		have6 := mine6
		if have6 == "" {
			have6 = "none"
		}
		bad = append(bad, fmt.Sprintf("AAAA record is %s but this server's IPv6 is %s", ip6, have6))
	}
	if len(bad) == 0 {
		return nil
	}

	u.Warn("%s - the certificate request will fail until DNS points here.", strings.Join(bad, " "))
	if m.Yes {
		return nil
	}
	if m.Prompter == nil {
		return fmt.Errorf("Cancelled. Fix DNS for %s first.", host)
	}
	ok, err := m.Prompter.AskYN("SSL_CONTINUE", "Continue anyway?", false)
	if err != nil || !ok {
		return fmt.Errorf("Cancelled. Fix DNS for %s first.", host)
	}
	return nil
}

func (m *Manager) fetchIP(ctx context.Context, url string) string {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return ""
	}
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 128))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
