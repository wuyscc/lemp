package cli

import (
	"context"
	"errors"
	"strings"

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
	if dnsReview.lookup == nil {
		dnsReview.lookup = e.stack.Certbot().CheckDNS
	}
	preview := preparedPanel{InstallOptions: opts, access: access, continueDNS: e.getenv("MEOW_SSL_CONTINUE")}
	if interactive && e.hasInstallTerminal() && validateDomain != nil {
		preview, err = dnsReview.review(e.ctx, p, preview, planAccess)
		if err != nil {
			return preparedPanel{}, err
		}
		opts, access = preview.InstallOptions, preview.access
	}
	p = scopedInstallPrompt(p, opts.Domain)
	if access.NeedsCertificate() && !opts.DeferHTTPS {
		opts.ACMEmail = e.getenv("MEOW_SSL_EMAIL")
		if opts.ACMEmail == "" && (interactive || e.getenv("MEOW_YES") == "1") {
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
		for {
			password, err := p.AskValidatedSecret("PANEL_ADMIN_PASS", "Panel admin password (press Enter to generate and show it after setup)", func(value string) error {
				if value == "" {
					return nil
				}
				return paneladmin.ValidatePassword(value)
			})
			if err != nil {
				return preparedPanel{}, err
			}
			if password == "" {
				opts.AdminPass = ""
				break
			}
			var (
				asked    bool
				repeated string
			)
			if p.Present != nil {
				ans, err := p.Present(ui.Question{
					Name:   "PANEL_ADMIN_PASS_CONFIRM",
					Text:   "Confirm panel admin password",
					Secret: true,
					OnSubmit: func([]string) {
						asked = true
					},
				})
				if err != nil {
					return preparedPanel{}, err
				}
				repeated = ans[0]
			} else {
				asked = true
				repeated, err = p.AskSecret("PANEL_ADMIN_PASS_CONFIRM", "Confirm panel admin password")
				if err != nil {
					return preparedPanel{}, err
				}
			}
			if repeated == password {
				opts.AdminPass = password
				break
			}
			if p.Getenv("MEOW_PANEL_ADMIN_PASS_CONFIRM") != "" || p.Getenv("MEOW_YES") == "1" {
				return preparedPanel{}, errors.New("passwords do not match")
			}
			if asked {
				e.ui.Warn("passwords do not match; please enter the password again")
			}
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
	if e.hasInstallTerminal() && e.getenv("MEOW_YES") != "1" {
		preview = dnsReview.observe(e.ctx, preview, validateDomain == nil)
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
	password := "generate and show after setup"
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
