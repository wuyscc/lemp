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
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/isolation"
	"meow/internal/core/resolver"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/site"
	"meow/internal/core/state"
	"meow/internal/core/svc"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
	"meow/internal/core/wwwalias"
)

const defaultHookPath = "/etc/letsencrypt/renewal-hooks/deploy/meow-lemp-nginx.sh"

// LegacyReloadHook is the deploy hook meow installed before the hook took the
// configuration lock; installers replace it with ReloadHook.
const LegacyReloadHook = "#!/bin/sh\nsystemctl reload nginx\n"

// ReloadHook is the certbot deploy hook that reloads nginx after a renewal. It
// runs outside meow, so it takes the nginx/PHP configuration lock at lockPath
// with flock(1) to never load a change a meow process is still writing. A
// reload that fails under the lock fails the hook. Without flock or the lock
// directory, or when the lock stays busy for two minutes (flock exits 75), it
// reloads unlocked: a renewed certificate must not wait for the next reload.
func ReloadHook(lockPath string) []byte {
	return []byte(`#!/bin/sh
# Installed by meow: reload nginx under meow's nginx/PHP configuration lock.
lock=` + shellQuote(lockPath) + `
if command -v flock >/dev/null 2>&1 && [ -d "${lock%/*}" ]; then
	umask 077
	flock -E 75 -w 120 "$lock" systemctl reload nginx
	st=$?
	[ "$st" -ne 75 ] && exit "$st"
fi
exec systemctl reload nginx
`)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// configWait is how long `meow ssl` waits for the configuration lock.
var configWait = 2 * time.Minute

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
	WWW    *bool  // also cover www.<domain>; nil does when the vhost names it and it resolves
	Email  string // explicit contact, collected before installation
}

// Manager issues Let's Encrypt certificates and configures automatic renewal.
type Manager struct {
	Runner     sys.Runner
	UI         *ui.UI
	Prompter   *ui.Prompter
	HTTP       HTTPDoer
	LookupHost func(ctx context.Context, host string) ([]string, error) // nil -> the system resolver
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

func (m *Manager) resolver() resolver.Resolver {
	return resolver.Resolver{LookupHost: m.LookupHost}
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

// ValidEmail reports whether email is a bare ACME contact address.
func ValidEmail(email string) bool {
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Name == "" && addr.Address == email
}

// RenewalActive reports whether the configured Certbot timer is running.
func (m *Manager) RenewalActive(ctx context.Context) bool {
	if m.Distro == nil || m.Svc.Runner == nil {
		return false
	}
	timer := m.Distro.CertbotTimer()
	return timer != "" && m.Svc.Active(ctx, timer)
}

// PostIssuanceError reports a local renewal setup failure after Certbot
// successfully installed the certificate and configured nginx.
type PostIssuanceError struct {
	Err error
}

func (e *PostIssuanceError) Error() string {
	return "HTTPS configured; renewal setup incomplete: " + e.Err.Error()
}
func (e *PostIssuanceError) Unwrap() error { return e.Err }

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

	email := opts.Email
	if email == "" {
		email = m.Email
	}
	if email == "" {
		email = m.State.Get("acme_email")
	}
	if !u.DryRun() {
		if opts.Email == "" && m.Prompter != nil {
			ans, err := m.Prompter.Ask("SSL_EMAIL", "ACME contact email for Let's Encrypt", email)
			if err != nil {
				return err
			}
			email = ans
		}
		if !ValidEmail(email) {
			return errors.New("A valid email is required (set MEOW_SSL_EMAIL).")
		}
	}

	emailArg := email
	if emailArg == "" {
		emailArg = "you@example.com"
	}
	www := m.includeWWW(ctx, u, conf, domain, opts.WWW)
	args := []string{"--nginx", "-d", domain}
	if www {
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
		if www {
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

	if err := m.requestCertificate(ctx, u, domain, args); err != nil {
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

	if _, err := m.State.SetIfUnset("acme_email", email); err != nil {
		return &PostIssuanceError{Err: fmt.Errorf("saving ACME contact: %w", err)}
	}
	if err := os.MkdirAll(filepath.Dir(hook), 0o755); err != nil {
		return &PostIssuanceError{Err: fmt.Errorf("creating renewal hook directory: %w", err)}
	}
	if err := InstallReloadHook(filepath.Dir(hook), filepath.Base(hook), hostlock.Path(m.Root, "config"), RewriteHook); err != nil {
		return &PostIssuanceError{Err: fmt.Errorf("writing renewal hook: %w", err)}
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

// includeWWW decides whether the certificate covers www.<domain> as the www
// alias rule says, given the vhost at conf. The nginx plugin edits the vhost
// itself, so a name with no DNS record is left out of the request only, with
// a warning; the vhost keeps it.
func (m *Manager) includeWWW(ctx context.Context, u *ui.UI, conf, domain string, www *bool) bool {
	alias := wwwalias.Name(domain)
	req := wwwalias.Request{Phase: wwwalias.Certificate, Explicit: www}
	if www == nil {
		b, err := os.ReadFile(conf)
		req.VhostServes = err == nil && site.Parse(string(b)).HasName(alias)
	}
	if req.NeedsDNS() {
		req.DNS = m.resolver().Lookup(ctx, alias).Status
	}
	d := wwwalias.Decide(req)
	if d.Notice == wwwalias.LeftOut {
		u.Warn("%s does not resolve, so the certificate covers %s only. Pass --www to include it anyway.", alias, domain)
	}
	return d.Serve
}

// requestCertificate runs certbot's nginx plugin, which edits and reloads the
// site's vhost, under the site lock and then the configuration lock. It is
// the one ACME run allowed under the configuration lock (ADR 0001, rule B), so
// installing certbot must happen before it.
func (m *Manager) requestCertificate(ctx context.Context, u *ui.UI, domain string, args []string) error {
	if !u.DryRun() {
		siteCtx, unlockSite, err := isolation.LockLifecycle(ctx, m.Root, domain)
		if err != nil {
			return err
		}
		defer unlockSite()
		spec := hostlock.Config(m.Root)
		lockCtx, unlock, err := hostlock.Acquire(siteCtx, spec, hostlock.Options{
			Wait: configWait,
			OnWait: func(h hostlock.Holder, _ time.Duration) {
				u.Info("%s", hostlock.WaitingMessage(spec.Label, h))
			},
		})
		if err != nil {
			return err
		}
		defer unlock()
		ctx = lockCtx
	}
	return u.Run(ctx, "Requesting the certificate", sys.Cmd{Name: "certbot", Args: args})
}

// DNSPreflight reports DNS mismatches separately from checks that could not
// be verified. It is read-only and can run before the panel vhost exists.
type DNSPreflight struct {
	Problems   []string
	Unverified []string
}

func (m *Manager) CheckDNS(ctx context.Context, host string) DNSPreflight {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	answer := m.resolver().Lookup(ctx, host)
	var result DNSPreflight
	switch answer.Status {
	case resolver.NotFound:
		result.Problems = append(result.Problems, host+" does not resolve yet")
		return result
	case resolver.Unknown:
		result.Unverified = append(result.Unverified, "DNS lookup failed for "+host)
		return result
	}
	addrs := answer.Addrs

	type recordFamily struct {
		name, endpoint string
		addresses      []net.IP
	}
	v4 := recordFamily{name: "A", endpoint: "https://api.ipify.org"}
	v6 := recordFamily{name: "AAAA", endpoint: "https://api6.ipify.org"}
	for _, address := range addrs {
		if ip := net.ParseIP(address); ip != nil {
			if ip.To4() != nil {
				v4.addresses = append(v4.addresses, ip)
			} else {
				v6.addresses = append(v6.addresses, ip)
			}
		}
	}
	if len(v4.addresses)+len(v6.addresses) == 0 {
		result.Unverified = append(result.Unverified, "DNS returned no usable addresses for "+host)
		return result
	}
	for _, family := range []recordFamily{v4, v6} {
		if len(family.addresses) == 0 {
			continue
		}
		mine := net.ParseIP(m.fetchIP(ctx, family.endpoint))
		if mine == nil {
			result.Unverified = append(result.Unverified, "could not verify the server's public address for "+family.name+" records")
			continue
		}
		for _, ip := range family.addresses {
			if !mine.Equal(ip) {
				result.Problems = append(result.Problems, fmt.Sprintf("%s record is %s but this server is %s", family.name, ip, mine))
			}
		}
	}
	return result
}

func (m *Manager) dnsCheck(ctx context.Context, host string) error {
	result := m.CheckDNS(ctx, host)
	if err := ctx.Err(); err != nil {
		return err
	}
	u := m.ui()
	for _, detail := range result.Unverified {
		u.Warn("%s", detail)
	}
	bad := result.Problems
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
