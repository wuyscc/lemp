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

func (e *cliEnv) preparePanel(p *ui.Prompter, opts panel.InstallOptions) (preparedPanel, error) {
	p = sectionInstallPrompt(p, installSectionPanel)
	opts, access, err := e.preparePanelOptions(p, opts)
	if err != nil {
		return preparedPanel{}, err
	}
	return e.panelPreview(preparedPanel{
		InstallOptions: opts,
		access:         access,
		continueDNS:    e.getenv("MEOW_SSL_CONTINUE"),
	}), nil
}

func (e *cliEnv) preparePanelOptions(p *ui.Prompter, opts panel.InstallOptions) (panel.InstallOptions, panel.AccessPlan, error) {
	opts.Domain = strings.ToLower(strings.TrimSpace(opts.Domain))
	if !site.ValidDomain(opts.Domain) {
		return opts, panel.AccessPlan{}, errors.New("enter a valid domain for the panel")
	}
	interactive := e.isTTY() && e.getenv("MEOW_YES") != "1"
	switch e.getenv("MEOW_PANEL_HTTP") {
	case "1":
		opts.HTTP = true
	case "", "0":
	default:
		return opts, panel.AccessPlan{}, errors.New("MEOW_PANEL_HTTP must be 0 or 1")
	}
	if interactive && opts.RequestedAccess().UsesHTTPS() && e.getenv("MEOW_PANEL_HTTP") == "" {
		mode, err := p.Choose("PANEL_ACCESS", "How should the panel be reached?", "https", []ui.Option{
			{Value: "https", Label: "HTTPS with Let's Encrypt"},
			{Value: "http", Label: "Public HTTP (passwords and sessions travel unencrypted)"},
		})
		if err != nil {
			return opts, panel.AccessPlan{}, err
		}
		switch mode {
		case "http":
			opts.HTTP = true
		case "https":
		default:
			return opts, panel.AccessPlan{}, errors.New("choose HTTPS or public HTTP")
		}
	}
	access, err := e.stack.Panel().PlanAccess(opts)
	if err != nil {
		return opts, panel.AccessPlan{}, err
	}
	if access.NeedsCertificate() {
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
				return opts, panel.AccessPlan{}, err
			}
		}
		if interactive || opts.ACMEmail != "" {
			if err := validateEmail(opts.ACMEmail); err != nil {
				return opts, panel.AccessPlan{}, err
			}
		}
	}
	opts.AdminUser, opts.AdminPass = e.getenv("MEOW_PANEL_ADMIN_USER"), e.getenv("MEOW_PANEL_ADMIN_PASS")

	if interactive {
		var err error
		opts.AdminUser, err = p.AskValidated("PANEL_ADMIN_USER", "Panel admin username", "admin", paneladmin.ValidateUsername)
		if err != nil {
			return opts, panel.AccessPlan{}, err
		}
	}
	if opts.AdminUser == "" {
		opts.AdminUser = "admin"
	}
	if err := paneladmin.ValidateUsername(opts.AdminUser); err != nil {
		return opts, panel.AccessPlan{}, err
	}
	if opts.AdminPass == "" && interactive {
		mode, err := p.Choose("PANEL_PASSWORD_MODE", "Panel admin password", "generate", []ui.Option{
			{Value: "generate", Label: "Generate password"},
			{Value: "set", Label: "Set password"},
		})
		if err != nil {
			return opts, panel.AccessPlan{}, err
		}
		switch mode {
		case "generate":
		case "set":
			password, err := p.AskSecret("PANEL_ADMIN_PASS", "New panel admin password")
			if err != nil {
				return opts, panel.AccessPlan{}, err
			}
			repeated, err := p.AskSecret("PANEL_ADMIN_PASS_CONFIRM", "Confirm panel admin password")
			if err != nil {
				return opts, panel.AccessPlan{}, err
			}
			if password != repeated || password == "" {
				return opts, panel.AccessPlan{}, errors.New("panel admin passwords must match and cannot be empty")
			}
			opts.AdminPass = password
		default:
			return opts, panel.AccessPlan{}, errors.New("choose to generate or set the panel password")
		}
	}
	if opts.AdminPass != "" {
		if err := paneladmin.ValidatePassword(opts.AdminPass); err != nil {
			return opts, panel.AccessPlan{}, err
		}
	}
	opts.AdminPrepared = true
	if !access.RetainsHTTPS() {
		if err := e.preparePanelBasicAuth(p, &opts, interactive); err != nil {
			return opts, panel.AccessPlan{}, err
		}
	}
	return opts, access, nil
}

func (e *cliEnv) preparePanelBasicAuth(p *ui.Prompter, opts *panel.InstallOptions, interactive bool) error {
	enabled := opts.HTPasswd != nil && *opts.HTPasswd
	if opts.HTPasswd == nil && (interactive || e.getenv("MEOW_PANEL_HTPASSWD") != "") {
		var err error
		enabled, err = p.AskYN("PANEL_HTPASSWD", "Require nginx Basic Auth in addition to the panel login?", false)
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
	} else if opts.ACMEmail == "" {
		u.Info("Panel access: HTTPS pending an ACME contact email")
	} else {
		u.Info("Panel access: HTTPS (ACME contact %s)", opts.ACMEmail)
	}
	if dns := preview.dns; dns != nil {
		for _, problem := range dns.Problems {
			u.Warn("Panel DNS: %s", problem)
		}
		for _, detail := range dns.Unverified {
			u.Warn("Panel DNS: %s", detail)
		}
		if len(dns.Problems) > 0 {
			u.Info("Fix the DNS records before installing. Recheck from the wizard review or rerun panel setup.")
		} else if len(dns.Unverified) == 0 {
			u.Info("Panel DNS: records match the server's public addresses")
		}
		u.Info("Let's Encrypt also needs public port 80 for validation.")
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
