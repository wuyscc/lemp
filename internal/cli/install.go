package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/php"
	"meow/internal/core/stack/site"
	"meow/internal/core/ui"
	"meow/internal/core/versions"
)

func newInstallCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "install",
		Short:   "install nginx, a database (MariaDB or MySQL) and PHP-FPM",
		GroupID: groupSetup,
		Args:    cobra.NoArgs,
	}
	cmd.RunE = cliRun(h, func(e *cliEnv, _ []string) error {
		resume, _ := cmd.Flags().GetBool("resume")
		extrasOnly, _ := cmd.Flags().GetBool("extras-only")
		switch {
		case resume:
			return e.resumeInstall()
		case extrasOnly:
			return e.installExtrasOnly()
		default:
			upgrade, _ := cmd.Flags().GetBool("upgrade-packages")
			return e.runInstallInteractive(upgrade)
		}
	})
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.Flags().Bool("resume", false, "finish an interrupted core install from its saved checkpoint")
	cmd.Flags().Bool("extras-only", false, "install selected extras on an existing stack")
	cmd.Flags().Bool("upgrade-packages", false, "upgrade installed OS packages before setting up the stack")
	cmd.MarkFlagsMutuallyExclusive("resume", "extras-only", "upgrade-packages")
	return cmd
}

func (e *cliEnv) runWelcome() error {
	e.ui.Title("meow " + Version + " is ready")
	if e.getenv("MEOW_YES") != "1" && !e.isTTY() && e.getenv("MEOW_START_INSTALL") == "" {
		e.ui.Info("Next: meow install     (all commands: meow help)")
		return nil
	}
	if e.getenv("MEOW_BOOTSTRAPPED") == "1" && e.isTTY() && e.getenv("MEOW_START_INSTALL") == "" {
		return e.runInstallInteractive(false)
	}
	e.prompter.Keyboard = e.isTTY()
	yes, err := e.prompter.Confirm("START_INSTALL", "Set up this server now?")
	if err != nil {
		return err
	}
	if yes {
		return e.runInstallInteractive(false)
	}
	e.ui.Info("Run 'meow install' when you are ready, or 'meow help' for all commands.")
	return nil
}

func (e *cliEnv) runInstallInteractive(upgrade bool) error {
	err := e.runInstall(upgrade)
	if errors.Is(err, ui.ErrPromptCancelled) {
		e.ui.Info("Installation cancelled.")
		return nil
	}
	return err
}

func (e *cliEnv) runInstall(upgrade bool) error {
	var interrupted *stack.InstallInterruptedError
	if err := e.stack.CheckInstallFresh(e.ctx); err != nil {
		if errors.As(err, &interrupted) {
			return fmt.Errorf("an interrupted install can continue with sudo meow install --resume: %w", err)
		}
		return err
	}
	start := time.Now()
	interactive := e.isTTY() && e.getenv("MEOW_YES") != "1"
	title := fmt.Sprintf("meow install on %s %s", e.stack.Info.ID, e.stack.Info.Version)
	var plan preparedInstallPlan
	var err error
	if interactive && e.canRunInstallWizard() && e.getenv("MEOW_INSTALL_CONFIRM") == "" {
		if e.dry {
			title += " (dry run)"
		}
		plan, err = e.installWizard(title, upgrade)
		if err != nil {
			return err
		}
	} else {
		e.ui.Title(title)
		if e.dry {
			e.ui.Info("Dry-run mode: no changes will be made to the system")
		}
		plan, err = e.prepareInstall(interactive, upgrade)
		if err != nil {
			return err
		}
		plan.review(e.ui)
		if interactive && !e.dry {
			proceed, err := e.prompter.Confirm("INSTALL_CONFIRM", "Apply this install plan?")
			if err != nil {
				return err
			}
			if !proceed {
				return ui.ErrPromptCancelled
			}
		}
	}

	e.ui.StepsTotal(7)
	res, err := e.stack.InstallFresh(e.ctx, plan.core)
	if err != nil {
		if errors.As(err, &interrupted) {
			e.ui.Info("Continue core setup with: sudo meow install --resume")
		}
		e.showInstallLog()
		return fmt.Errorf("stack setup stopped: %w", err)
	}

	e.ui.Step("Extras")
	if err := e.runInstallExtras(plan.extras, plan.core.PHPVersions[0]); err != nil {
		return err
	}

	if !e.dry {
		if active, _, err := e.stack.Distro.FirewallStatus(e.ctx); err == nil && !active {
			e.ui.Info("To enable the firewall later, run sudo meow security harden")
		}
	}
	title = "meow install finished"
	if e.dry {
		title = "Install preview complete"
	}
	next := "meow site add example.com"
	if res.DBEngine != "" {
		next += " --db"
	}
	var panelDomain string
	for _, extra := range plan.extras.choices.Choices() {
		if extra.Name == "panel" {
			panelDomain = extra.Domain
		}
	}
	e.ui.Summary(title,
		"nginx", res.NginxVersion,
		"Database", plan.databaseLabel(),
		"PHP", strings.Join(res.PHPVersions, ", "),
		"Duration", time.Since(start).Round(time.Second).String(),
		"Next", next,
		"Panel domain", panelDomain,
		"Status", "meow status",
		"Log", e.ui.LogPath(),
	)
	return nil
}

func (e *cliEnv) prepareInstall(interactive, upgrade bool) (preparedInstallPlan, error) {
	var err error
	profile := "custom"
	e.prompter.Keyboard = interactive
	if interactive || e.getenv("MEOW_INSTALL_PROFILE") != "" {
		preferred := "web"
		if e.getenv("MEOW_EDITION") == "full" {
			preferred = "panel"
		}
		profile, err = e.prompter.Choose("INSTALL_PROFILE", "What would you like to set up?", preferred, []ui.Option{
			{Value: "web", Label: "Web stack (recommended defaults)"},
			{Value: "panel", Label: "Web stack + control panel"},
			{Value: "custom", Label: "Custom (versions and tuning)"},
		})
		if err != nil {
			return preparedInstallPlan{}, err
		}
	}
	choices := e.prompter
	switch profile {
	case "web", "panel":
		choices = &ui.Prompter{UI: e.prompter.UI, Getenv: e.getenv, MenuDefaults: true}
	case "custom":
	default:
		return preparedInstallPlan{}, fmt.Errorf("invalid install profile %q (choose web, panel or custom)", profile)
	}

	nginxTrack, err := choices.Choose("NGINX_TRACK", "Nginx release track", "stable", []ui.Option{
		{Value: "stable", Label: "Stable (recommended)"},
		{Value: "mainline", Label: "Mainline (latest features)"},
	})
	if err != nil {
		return preparedInstallPlan{}, err
	}
	if nginxTrack != "stable" && nginxTrack != "mainline" {
		return preparedInstallPlan{}, fmt.Errorf("invalid nginx track %q (choose stable or mainline)", nginxTrack)
	}

	dbEngine, err := choices.Choose("DB_ENGINE", "Database engine", "mariadb", []ui.Option{
		{Value: "mariadb", Label: "MariaDB"},
		{Value: "mysql", Label: "MySQL"},
		{Value: "none", Label: "None"},
	})
	if err != nil {
		return preparedInstallPlan{}, err
	}

	finder := e.stack.VersionsFinder(false)
	var dbVer string
	if dbEngine != "none" {
		dbVer, err = finder.Pick(e.ctx, scopedInstallPrompt(choices, dbEngine), "DB_VERSION", dbEngine, dbEngine+" version", false)
		if err != nil {
			return preparedInstallPlan{}, err
		}
	}
	if err := e.stack.PreflightDB(e.ctx, dbEngine); err != nil {
		return preparedInstallPlan{}, err
	}

	phpVers, err := e.selectInstallPHP(finder, choices, interactive && profile == "custom")
	if err != nil {
		return preparedInstallPlan{}, err
	}

	tuneRole := "web"
	if dbEngine != "none" {
		tuneRole, err = chooseTuneRole(choices)
		if err != nil {
			return preparedInstallPlan{}, err
		}
	}

	selected, err := e.selectInstallExtras(profile)
	if err != nil {
		return preparedInstallPlan{}, err
	}
	extras, err := e.prepareInstallExtras(selected, dbEngine)
	if err != nil {
		return preparedInstallPlan{}, err
	}
	if !upgrade && interactive && e.hasInstallTerminal() {
		choice, err := e.prompter.Choose("UPGRADE_PACKAGES", "Upgrade installed OS packages first? Services may restart and a reboot may be needed.", "skip", []ui.Option{
			{Value: "skip", Label: "Skip"},
			{Value: "upgrade", Label: "Upgrade packages"},
		})
		if err != nil {
			return preparedInstallPlan{}, err
		}
		if choice != "skip" && choice != "upgrade" {
			return preparedInstallPlan{}, fmt.Errorf("invalid package upgrade choice %q", choice)
		}
		upgrade = choice == "upgrade"
	}
	plan := preparedInstallPlan{
		core: stack.InstallPlan{
			UpgradePackages: upgrade, NginxTrack: nginxTrack, DBEngine: dbEngine, DBVersion: dbVer,
			PHPVersions: phpVers, TuneRole: tuneRole,
		},
		extras: extras,
	}
	return plan, nil
}

func (e *cliEnv) selectInstallExtras(profile string) ([]string, error) {
	if raw := e.getenv("MEOW_EXTRAS"); raw != "" {
		return stack.ParseExtras(raw)
	}
	var selected []string
	for _, name := range stack.AllExtras {
		key := "EXTRA_" + strings.ToUpper(name)
		enabled := name == "panel" && profile == "panel"
		if e.getenv("MEOW_"+key) != "" {
			var err error
			enabled, err = e.prompter.AskYN(key, "Install "+name+"?", enabled)
			if err != nil {
				return nil, err
			}
		}
		if enabled {
			selected = append(selected, name)
		}
	}
	return selected, nil
}

type preparedInstallPlan struct {
	core   stack.InstallPlan
	extras preparedInstallExtras
}

func (p preparedInstallPlan) databaseLabel() string {
	if p.core.DBEngine == "none" {
		return ""
	}
	return p.core.DBEngine + " " + p.core.DBVersion
}

func (p preparedInstallPlan) review(u *ui.UI) {
	nginxLabel := "nginx"
	if p.core.NginxTrack == "mainline" {
		nginxLabel = "nginx (mainline)"
	}
	parts := []string{nginxLabel}
	if db := p.databaseLabel(); db != "" {
		parts = append(parts, db)
	}
	parts = append(parts, "PHP "+strings.Join(p.core.PHPVersions, ", "))
	u.Info("Plan: %s", strings.Join(parts, " + "))
	if len(p.core.PHPVersions) > 1 {
		u.Info("Default PHP for new sites: %s", p.core.PHPVersions[0])
	}
	u.Info("Tuning: %s", p.core.TuneRole)
	if p.core.UpgradePackages {
		u.Info("OS package upgrades: run before stack installation")
	} else {
		u.Info("OS package upgrades: skip")
	}
	p.extras.review(u)
}

type preparedInstallExtras struct {
	choices stack.PreparedExtras
	presets map[string]string
}

func (e *cliEnv) prepareInstallExtras(selected []string, dbEngine string) (preparedInstallExtras, error) {
	if slices.Contains(selected, "wp") && (dbEngine == "" || dbEngine == "none") {
		return preparedInstallExtras{}, errors.New("WordPress requires a MariaDB or MySQL database")
	}
	choices, err := stack.PrepareExtras(selected, e.prompter)
	if err != nil {
		return preparedInstallExtras{}, err
	}
	// App managers use defaults and generated credentials for absent presets.
	// Capture explicit settings before review, including those for nested HTTPS setup.
	presets := map[string]string{"MEOW_YES": "1"}
	for _, name := range selected {
		var keys []string
		switch name {
		case "panel":
			keys = []string{"MEOW_PANEL_HTPASSWD", "MEOW_PANEL_HTPASSWD_USER", "MEOW_PANEL_HTPASSWD_PASS",
				"MEOW_PANEL_ADMIN_USER", "MEOW_PANEL_ADMIN_PASS", "MEOW_SSL_EMAIL", "MEOW_SSL_CONTINUE"}
		case "wp":
			keys = []string{"MEOW_WP_CORE", "MEOW_WP_ADMIN_USER", "MEOW_WP_ADMIN_EMAIL", "MEOW_WP_TITLE", "MEOW_WP_ADMIN_PASSWORD"}
		case "laravel":
			keys = []string{"MEOW_LARAVEL_CRON"}
		}
		for _, key := range keys {
			presets[key] = e.getenv(key)
		}
	}
	return preparedInstallExtras{choices: choices, presets: presets}, nil
}

func (p preparedInstallExtras) review(u *ui.UI) {
	choices := p.choices.Choices()
	if len(choices) == 0 {
		u.Info("Optional setup: none")
	}
	for _, extra := range choices {
		if extra.Domain == "" {
			u.Info("Optional setup: %s", extra.Name)
		} else {
			u.Info("Optional setup: %s on %s", extra.Name, extra.Domain)
		}
	}
}

func (e *cliEnv) showInstallLog() {
	if path := e.ui.LogPath(); path != "" {
		e.ui.Info("Install log: %s", path)
	}
}

func (e *cliEnv) installExtrasOnly() error {
	env, err := e.loadInstalled()
	if err != nil {
		return err
	}
	selected, err := stack.SelectExtras(e.prompter, e.getenv)
	if err != nil {
		return err
	}
	plan, err := e.prepareInstallExtras(selected, env.DB.Engine)
	if err != nil {
		return err
	}
	phpVersion := e.stack.DefaultPHP()
	plan.review(e.ui)
	return e.runInstallExtras(plan, phpVersion)
}

func (e *cliEnv) runInstallExtras(plan preparedInstallExtras, phpVersion string) error {
	choices := plan.choices.Choices()
	if len(choices) == 0 {
		e.ui.Info("No extras selected")
		return nil
	}
	if e.dry {
		for _, extra := range choices {
			if extra.Domain == "" {
				e.ui.Info("Would install %s", extra.Name)
			} else {
				e.ui.Info("Would install %s on %s", extra.Name, extra.Domain)
			}
		}
		return nil
	}
	target := installExtrasTarget{Stack: e.stack, prompter: &ui.Prompter{UI: e.ui, Getenv: func(name string) string {
		return plan.presets[name]
	}}}
	if err := plan.choices.Run(e.ctx, phpVersion, e.ui, target); err != nil {
		e.showInstallLog()
		var failed *stack.ExtraFailure
		if errors.As(err, &failed) {
			assignments := "MEOW_EXTRAS=" + failed.Extra
			if failed.Domain != "" {
				assignments += " MEOW_" + strings.ToUpper(failed.Extra) + "_DOMAIN=" + failed.Domain
			}
			e.ui.Info("After resolving the error, retry this extra with: sudo env %s meow install --extras-only", assignments)
		}
		return fmt.Errorf("core stack installed; optional setup stopped: %w", err)
	}
	return nil
}

// Prepared optional installs use generated credentials and application defaults
// unless the operator supplied an explicit environment override.
type installExtrasTarget struct {
	*stack.Stack
	prompter *ui.Prompter
}

func (t installExtrasTarget) InstallPanel(ctx context.Context, domain string) error {
	m := t.Panel()
	m.Prompter = t.prompter
	if m.Certbot != nil {
		m.Certbot.Prompter = t.prompter
	}
	return m.Install(ctx, panel.InstallOptions{Domain: domain})
}

func (t installExtrasTarget) InstallWP(ctx context.Context, domain, phpVersion string) error {
	m := t.WP()
	m.Prompter = t.prompter
	m.Getenv = t.prompter.Getenv
	_, err := m.Install(ctx, site.AddOptions{Domain: domain, PHP: phpVersion})
	return err
}

func (t installExtrasTarget) InstallLaravel(ctx context.Context, domain, phpVersion string) error {
	m := t.Laravel()
	m.Prompter = t.prompter
	_, err := m.New(ctx, site.AddOptions{Domain: domain, PHP: phpVersion})
	return err
}

func (e *cliEnv) resumeInstall() error {
	res, err := e.stack.ResumeInstall(e.ctx)
	if err != nil {
		e.showInstallLog()
		return err
	}
	if e.dry {
		e.ui.Info("Resume preview complete")
		return nil
	}
	e.ui.Summary("Core install complete", "PHP", strings.Join(res.PHPVersions, ", "),
		"Optional setup", "sudo meow install --extras-only", "Status", "meow status", "Log", e.ui.LogPath())
	return nil
}

func (e *cliEnv) selectInstallPHP(finder *versions.Finder, choices *ui.Prompter, multiple bool) ([]string, error) {
	allowEOL := e.getenv("MEOW_ALLOW_EOL") == "1"
	if multiple && e.getenv("MEOW_PHP_VERSION") == "" && e.getenv("MEOW_PHP_EXTRA") == "" &&
		e.getenv("MEOW_PHP_ADD_MORE") == "" && e.getenv("MEOW_PHP_EXTRA_VERSION") == "" {
		options, recommended, err := finder.PHPOptions(e.ctx)
		if err != nil {
			return nil, err
		}
		labels := make(map[string]string, len(options))
		for i := range options {
			if options[i].Value == recommended {
				options[i].Label += " (recommended)"
			}
			labels[options[i].Value] = options[i].Label
		}
		selected, err := choices.MultiChooseNamed("PHP_VERSIONS", "PHP versions", recommended, options)
		if err != nil || len(selected) < 2 {
			return selected, err
		}
		var selectedOptions []ui.Option
		for _, version := range selected {
			selectedOptions = append(selectedOptions, ui.Option{Value: version, Label: labels[version]})
		}
		primary := recommended
		if !slices.Contains(selected, primary) {
			primary = selected[0]
		}
		primary, err = scopedInstallPrompt(choices, strings.Join(selected, ",")).Choose("PHP_VERSION", "Default PHP for new sites", primary, selectedOptions)
		if err != nil {
			return nil, err
		}
		selected = slices.DeleteFunc(selected, func(version string) bool { return version == primary })
		return append([]string{primary}, selected...), nil
	}
	primary, err := finder.Pick(e.ctx, choices, "PHP_VERSION", "php", "PHP version", allowEOL)
	if err != nil {
		return nil, err
	}
	if e.getenv("MEOW_PHP_EXTRA") != "" || e.getenv("MEOW_PHP_ADD_MORE") != "" || e.getenv("MEOW_PHP_EXTRA_VERSION") != "" {
		return e.pickExtraPHPVersions(finder, primary, allowEOL)
	}
	return []string{primary}, nil
}

func (e *cliEnv) pickExtraPHPVersions(finder *versions.Finder, primary string, allowEOL bool) ([]string, error) {
	phpVers := []string{primary}
	if extra := strings.TrimSpace(e.getenv("MEOW_PHP_EXTRA")); extra != "" {
		for _, part := range strings.Split(extra, ",") {
			v := strings.TrimSpace(part)
			if v == "" || slices.Contains(phpVers, v) {
				continue
			}
			if !php.ValidVersion(v) {
				return nil, fmt.Errorf("invalid PHP version %q in MEOW_PHP_EXTRA (expected like 8.3)", v)
			}
			phpVers = append(phpVers, v)
		}
		return phpVers, nil
	}
	if e.getenv("MEOW_YES") == "1" || (!e.isTTY() && e.prompter.In == nil) {
		return phpVers, nil
	}
	for {
		choices := scopedInstallPrompt(e.prompter, strings.Join(phpVers, ","))
		more, err := choices.AskYN("PHP_ADD_MORE", "Install an additional PHP version?", false)
		if err != nil {
			if errors.Is(err, ui.ErrNoInput) {
				break
			}
			return nil, err
		}
		if !more {
			break
		}
		extraVer, err := finder.PickExcluding(e.ctx, choices, "PHP_EXTRA_VERSION", "php", "Additional PHP version", allowEOL, phpVers)
		if err != nil {
			if errors.Is(err, ui.ErrNoInput) || errors.Is(err, versions.ErrNoChoices) {
				break
			}
			return nil, err
		}
		if !slices.Contains(phpVers, extraVer) {
			phpVers = append(phpVers, extraVer)
		}
	}
	return phpVers, nil
}
