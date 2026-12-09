package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"meow/internal/core/paneladmin"
	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/login"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/site"
	"meow/internal/core/ui"
)

func (e *cliEnv) preparePanel(p *ui.Prompter, opts panel.InstallOptions, advanced bool) (preparedPanel, error) {
	return e.preparePanelWithDomainCheck(p, opts, advanced, nil, panelDNSReview{})
}

func (e *cliEnv) preparePanelWithDomainCheck(p *ui.Prompter, opts panel.InstallOptions, advanced bool, validateDomain func(string) error, dnsReview panelDNSReview) (preparedPanel, error) {
	p = sectionInstallPrompt(p, installSectionPanel)
	opts.Domain = strings.ToLower(strings.TrimSpace(opts.Domain))
	if !site.ValidDomain(opts.Domain) {
		return preparedPanel{}, errors.New("enter a valid domain for the panel")
	}
	interactive := e.isTTY() && e.getenv("MEOW_YES") != "1"
	switch e.getenv("MEOW_PANEL_HTTP") {
	case "1":
		opts.HTTP = true
	case "", "0":
	default:
		return preparedPanel{}, errors.New("MEOW_PANEL_HTTP must be 0 or 1")
	}
	if interactive && opts.RequestedAccess().UsesHTTPS() && e.getenv("MEOW_PANEL_HTTP") == "" {
		mode, err := scopedInstallPrompt(p, opts.Domain).Choose("PANEL_ACCESS", "How should the panel be reached?", "https", []ui.Option{
			{Value: "https", Label: "HTTPS with Let's Encrypt"},
			{Value: "http", Label: "Public HTTP (passwords and sessions travel unencrypted)"},
		})
		if err != nil {
			return preparedPanel{}, err
		}
		switch mode {
		case "http":
			opts.HTTP = true
		case "https":
		default:
			return preparedPanel{}, errors.New("choose HTTPS or public HTTP")
		}
	}
	planAccess := func(domain string) (panel.AccessPlan, error) {
		if validateDomain != nil {
			if err := validateDomain(domain); err != nil {
				return panel.AccessPlan{}, err
			}
		}
		requested := opts
		requested.Domain = domain
		return e.stack.Panel().PlanAccess(requested)
	}
	access, err := planAccess(opts.Domain)
	if err != nil {
		return preparedPanel{}, err
	}
	preview := preparedPanel{InstallOptions: opts, access: access, continueDNS: e.getenv("MEOW_SSL_CONTINUE")}
	if access.NeedsCertificate() && interactive && e.hasInstallTerminal() && dnsReview.lookup != nil && preview.continueDNS == "" {
		preview, err = reviewPanelDNS(e.ctx, p, preview, dnsReview, planAccess)
		if err != nil {
			return preparedPanel{}, err
		}
		opts, access = preview.InstallOptions, preview.access
	}
	p = scopedInstallPrompt(p, opts.Domain)
	if access.NeedsCertificate() && !opts.DeferHTTPS {
		opts.ACMEmail = e.getenv("MEOW_SSL_EMAIL")
		if opts.ACMEmail == "" {
			opts.ACMEmail = e.state.Get("acme_email")
		}
		validateEmail := func(email string) error {
			if !certbot.ValidEmail(email) {
				return errors.New("enter a valid ACME contact email")
			}
			return nil
		}
		if interactive {
			var err error
			opts.ACMEmail, err = p.AskValidated("SSL_EMAIL", "Let's Encrypt ACME contact email", opts.ACMEmail, validateEmail)
			if err != nil {
				return preparedPanel{}, err
			}
		}
		if interactive || opts.ACMEmail != "" {
			if err := validateEmail(opts.ACMEmail); err != nil {
				return preparedPanel{}, err
			}
		}
	}
	opts.AdminUser, opts.AdminPass = e.getenv("MEOW_PANEL_ADMIN_USER"), e.getenv("MEOW_PANEL_ADMIN_PASS")

	if interactive {
		var err error
		opts.AdminUser, err = p.AskValidated("PANEL_ADMIN_USER", "Panel admin username", "admin", paneladmin.ValidateUsername)
		if err != nil {
			return preparedPanel{}, err
		}
	}
	if opts.AdminUser == "" {
		opts.AdminUser = "admin"
	}
	if err := paneladmin.ValidateUsername(opts.AdminUser); err != nil {
		return preparedPanel{}, err
	}
	if opts.AdminPass == "" && interactive {
		mode, err := scopedInstallPrompt(p, opts.Domain).Choose("PANEL_PASSWORD_MODE", "Panel admin password", "generate", []ui.Option{
			{Value: "generate", Label: "Generate password and show it after setup"},
			{Value: "set", Label: "Set password"},
		})
		if err != nil {
			return preparedPanel{}, err
		}
		switch mode {
		case "generate":
		case "set":
			password, err := p.AskValidatedSecret("PANEL_ADMIN_PASS", "New panel admin password", paneladmin.ValidatePassword)
			if err != nil {
				return preparedPanel{}, err
			}
			_, err = p.AskValidatedSecret("PANEL_ADMIN_PASS_CONFIRM", "Confirm panel admin password", func(repeated string) error {
				if repeated != password {
					return errors.New("passwords do not match. Re-enter the confirmation or go back to change the new password")
				}
				return nil
			})
			if err != nil {
				return preparedPanel{}, err
			}
			opts.AdminPass = password
		default:
			return preparedPanel{}, errors.New("choose to generate or set the panel password")
		}
	}
	if opts.AdminPass != "" {
		if err := paneladmin.ValidatePassword(opts.AdminPass); err != nil {
			return preparedPanel{}, err
		}
	}
	opts.AdminPrepared = true
	if !access.RetainsHTTPS() {
		if !advanced && opts.HTPasswd == nil && e.getenv("MEOW_PANEL_HTPASSWD") == "" {
			disabled := false
			opts.HTPasswd = &disabled
		} else if err := e.preparePanelBasicAuth(p, &opts, interactive); err != nil {
			return preparedPanel{}, err
		}
	}
	preview.InstallOptions = opts
	if validateDomain == nil || preview.continueDNS != "" {
		preview = e.panelPreview(preview)
	}
	return preview, nil
}

func (e *cliEnv) preparePanelBasicAuth(p *ui.Prompter, opts *panel.InstallOptions, interactive bool) error {
	enabled := opts.HTPasswd != nil && *opts.HTPasswd
	if opts.HTPasswd == nil && (interactive || e.getenv("MEOW_PANEL_HTPASSWD") != "") {
		var err error
		enabled, err = p.AskYN("PANEL_HTPASSWD", "Advanced panel settings: require an extra Basic Auth login?", false)
		if err != nil {
			return err
		}
	}
	opts.HTPasswd = &enabled
	if !enabled {
		return nil
	}
	if opts.HTPasswdUser == "" {
		opts.HTPasswdUser = e.getenv("MEOW_PANEL_HTPASSWD_USER")
		if opts.HTPasswdUser == "" && interactive {
			var err error
			opts.HTPasswdUser, err = p.AskValidated("PANEL_HTPASSWD_USER", "Basic Auth username (blank to keep existing or use panel)", "", validateOptionalBasicAuthUser)
			if err != nil {
				return err
			}
		}
	}
	if err := validateOptionalBasicAuthUser(opts.HTPasswdUser); err != nil {
		return err
	}
	if opts.HTPasswdPass == "" {
		opts.HTPasswdPass = e.getenv("MEOW_PANEL_HTPASSWD_PASS")
		if opts.HTPasswdPass == "" && interactive {
			var err error
			opts.HTPasswdPass, err = p.AskSecret("PANEL_HTPASSWD_PASS", "Basic Auth password (blank to keep existing or generate)")
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func validateOptionalBasicAuthUser(username string) error {
	if username == "" {
		return nil
	}
	return login.ValidateUsername(username)
}

type preparedPanel struct {
	panel.InstallOptions
	access      panel.AccessPlan
	dns         *certbot.DNSPreflight
	continueDNS string
}

type panelDNSLookup func(context.Context, string) certbot.DNSPreflight

type panelDNSReview struct {
	lookup  panelDNSLookup
	recheck func(context.Context, string)
}

// installPanelDNS holds read-only observations for one installer session, so
// replaying the planner cannot skip answers when DNS changes halfway through.
// A deliberate review refresh supplies the display observation separately.
type installPanelDNS struct {
	mu       sync.Mutex
	observed map[string][]certbot.DNSPreflight
	reviewed map[string]certbot.DNSPreflight
	refresh  func(preparedPanel) preparedPanel
}

func (d *installPanelDNS) lookupAttempt(live panelDNSLookup) panelDNSReview {
	visits := map[string]int{}
	lookup := func(ctx context.Context, domain string) certbot.DNSPreflight {
		i := visits[domain]
		visits[domain]++
		d.mu.Lock()
		if i < len(d.observed[domain]) {
			result := d.observed[domain][i]
			d.mu.Unlock()
			return result
		}
		d.mu.Unlock()
		result := live(ctx, domain)
		d.mu.Lock()
		defer d.mu.Unlock()
		if ctx.Err() == nil && i == len(d.observed[domain]) {
			if d.observed == nil {
				d.observed = make(map[string][]certbot.DNSPreflight)
			}
			d.observed[domain] = append(d.observed[domain], result)
		}
		return result
	}
	return panelDNSReview{
		lookup: lookup,
		recheck: func(ctx context.Context, domain string) {
			d.mu.Lock()
			defer d.mu.Unlock()
			if ctx.Err() != nil {
				return
			}
			if observations := d.observed[domain]; visits[domain] < len(observations) {
				d.observed[domain] = observations[:visits[domain]]
			}
			delete(d.reviewed, domain)
		},
	}
}

func (d *installPanelDNS) recordReview(p preparedPanel) {
	if p.dns == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reviewed == nil {
		d.reviewed = make(map[string]certbot.DNSPreflight)
	}
	d.reviewed[p.Domain] = *p.dns
}

func (d *installPanelDNS) applyReview(plan *preparedInstallPlan) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i, extra := range plan.extras {
		if dns, ok := d.reviewed[extra.domain()]; ok && extra.panel != nil && extra.panel.access.NeedsCertificate() {
			preview := *extra.panel
			preview.dns = &dns
			plan.extras[i].panel = &preview
		}
	}
}

func (d *installPanelDNS) canRefresh(plan preparedInstallPlan) bool {
	return d.refresh != nil && slices.ContainsFunc(plan.extras, func(extra preparedInstallExtra) bool {
		return extra.panel != nil && extra.panel.access.NeedsCertificate()
	})
}

func (d *installPanelDNS) refreshReview(plan preparedInstallPlan) preparedInstallPlan {
	plan.extras = slices.Clone(plan.extras)
	for i, extra := range plan.extras {
		if extra.panel != nil && extra.panel.access.NeedsCertificate() {
			preview := d.refresh(*extra.panel)
			d.recordReview(preview)
			plan.extras[i].panel = &preview
		}
	}
	return plan
}

func (d *installPanelDNS) reset() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.observed, d.reviewed = nil, nil
}

// reviewPanelDNS keeps address checks ahead of ACME and credential questions.
// The access plan is rebuilt on a domain edit, including any existing TLS.
func reviewPanelDNS(ctx context.Context, p *ui.Prompter, preview preparedPanel, review panelDNSReview, planAccess func(string) (panel.AccessPlan, error)) (preparedPanel, error) {
	for preview.access.NeedsCertificate() {
		dns := review.lookup(ctx, preview.Domain)
		if err := ctx.Err(); err != nil {
			return preparedPanel{}, err
		}
		preview.dns = &dns
		status, details := panelDNSStatus(dns)
		if len(details) == 0 {
			return preview, nil
		}
		domain := preview.Domain
		domainPrompt := scopedInstallPrompt(p, domain)
		if review.recheck != nil && domainPrompt.Present != nil {
			present := domainPrompt.Present
			domainPrompt.Present = func(q ui.Question) ([]string, error) {
				q.OnSubmit = func(answer []string) {
					if slices.Equal(answer, []string{"recheck"}) {
						review.recheck(ctx, domain)
					}
				}
				return present(q)
			}
		}
		question := strings.Join(append([]string{status + " for " + preview.Domain}, details...), "\n")
		action, err := domainPrompt.Choose("PANEL_DNS_ACTION", question, "recheck", []ui.Option{
			{Value: "edit", Label: "Edit domain"},
			{Value: "recheck", Label: "Recheck DNS"},
			{Value: "defer", Label: "Continue with HTTPS pending"},
		})
		if err != nil {
			return preparedPanel{}, err
		}
		switch action {
		case "recheck":
			continue
		case "edit":
			domain, access, err := editPanelDNSDomain(scopedInstallPrompt(p, domain), domain, planAccess)
			if err != nil {
				return preparedPanel{}, err
			}
			preview.Domain, preview.access, preview.dns = domain, access, nil
		case "defer":
			preview.DeferHTTPS = true
			return preview, nil
		default:
			return preparedPanel{}, fmt.Errorf("invalid panel DNS action %q", action)
		}
	}
	return preview, nil
}

func editPanelDNSDomain(p *ui.Prompter, current string, planAccess func(string) (panel.AccessPlan, error)) (string, panel.AccessPlan, error) {
	normalize := func(raw string) string { return strings.ToLower(strings.TrimSpace(raw)) }
	validate := func(raw string) error {
		_, err := planAccess(normalize(raw))
		return err
	}
	for {
		raw, err := p.AskValidated("PANEL_DNS_DOMAIN", "Control panel domain", current, validate)
		if err != nil {
			return "", panel.AccessPlan{}, err
		}
		domain := normalize(raw)
		access, err := planAccess(domain)
		if err == nil || p.Present != nil || p.Getenv("MEOW_PANEL_DNS_DOMAIN") != "" {
			return domain, access, err
		}
		p.UI.Warn("%v", err)
	}
}

func panelDNSStatus(dns certbot.DNSPreflight) (string, []string) {
	if len(dns.Problems) > 0 {
		details := append([]string{}, dns.Problems...)
		return "Panel DNS needs changes", append(details, dns.Unverified...)
	}
	if len(dns.Unverified) > 0 {
		return "Could not verify panel DNS", dns.Unverified
	}
	return "Panel DNS matches the server's public addresses", nil
}

func (e *cliEnv) panelPreview(preview preparedPanel) preparedPanel {
	if preview.access.NeedsCertificate() && e.hasInstallTerminal() && e.getenv("MEOW_YES") != "1" {
		report := e.stack.Certbot().CheckDNS(e.ctx, preview.Domain)
		preview.dns = &report
	}
	return preview
}

// install applies only the settings reviewed by the operator. Certbot may
// still validate DNS against the live host, using the captured override.
func (p preparedPanel) install(ctx context.Context, manager *panel.Manager, u *ui.UI) (panel.InstallResult, error) {
	manager.Prompter = nil
	if manager.Certbot != nil {
		manager.Certbot.Prompter = &ui.Prompter{UI: u, Getenv: func(key string) string {
			switch key {
			case "MEOW_YES":
				return "1"
			case "MEOW_SSL_CONTINUE":
				return p.continueDNS
			default:
				return ""
			}
		}}
	}
	return manager.InstallPrepared(ctx, p.InstallOptions, p.access)
}

func reviewPanel(u *ui.UI, preview preparedPanel) {
	opts := preview.InstallOptions
	if !opts.RequestedAccess().UsesHTTPS() {
		u.Warn("Panel access: public HTTP. Passwords and session cookies travel unencrypted.")
	} else if preview.access.RetainsHTTPS() {
		u.Info("Panel access: retain existing HTTPS")
	} else if opts.DeferHTTPS {
		u.Info("Panel access: HTTPS pending. After DNS is ready, run sudo meow ssl %s", opts.Domain)
	} else if opts.ACMEmail == "" {
		u.Info("Panel access: HTTPS pending an ACME contact email")
	} else {
		u.Info("Panel access: HTTPS (ACME contact %s)", opts.ACMEmail)
	}
	if dns := preview.dns; dns != nil {
		status, details := panelDNSStatus(*dns)
		if len(details) == 0 {
			u.Info("%s", status)
		} else {
			u.Warn("%s", status)
			for _, detail := range details {
				u.Warn("%s", detail)
			}
		}
		u.Info("Let's Encrypt needs public port 80. If issuance fails, panel setup can finish with HTTPS pending.")
	}
	password := "generate on first setup"
	if opts.AdminPass != "" {
		password = "use supplied password"
	}
	u.Info("Panel admin: %s (%s)", opts.AdminUser, password)
	switch {
	case preview.access.RetainsHTTPS():
		u.Info("Panel Basic Auth: retain existing configuration")
	case opts.HTPasswd == nil || !*opts.HTPasswd:
		u.Info("Panel Basic Auth: disabled")
	case opts.HTPasswdUser == "" && opts.HTPasswdPass == "":
		u.Info("Panel Basic Auth: retain existing credentials or generate for panel")
	default:
		user := opts.HTPasswdUser
		if user == "" {
			user = "panel"
		}
		change := "generate password"
		if opts.HTPasswdPass != "" {
			change = "use supplied password"
		}
		u.Info("Panel Basic Auth: %s (%s)", user, change)
	}
}
