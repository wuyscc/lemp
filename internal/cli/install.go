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

	res, err := e.installCore(plan.core, interactive)
	if err != nil {
		if errors.As(err, &interrupted) {
			e.ui.Info("Continue core setup with: sudo meow install --resume")
		}
		e.showInstallLog()
		return fmt.Errorf("stack setup stopped: %w", err)
	}

	e.ui.Step("Extras")
	panelAccess, err := e.runInstallExtras(plan.extras, plan.core.PHPVersions[0])
	if err != nil {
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
	e.ui.Summary(title, installCompletion(res, plan, panelAccess, time.Since(start), next, e.ui.LogPath(), e.dry)...)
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

	systemChoices := sectionInstallPrompt(choices, installSectionSystem)
	nginxTrack, err := systemChoices.Choose("NGINX_TRACK", "Nginx release track", "stable", []ui.Option{
		{Value: "stable", Label: "Stable (recommended)"},
		{Value: "mainline", Label: "Mainline (latest features)"},
	})
	if err != nil {
		return preparedInstallPlan{}, err
	}
	if nginxTrack != "stable" && nginxTrack != "mainline" {
		return preparedInstallPlan{}, fmt.Errorf("invalid nginx track %q (choose stable or mainline)", nginxTrack)
	}

	dbEngine, err := systemChoices.Choose("DB_ENGINE", "Database engine", "mariadb", []ui.Option{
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
		dbVer, err = finder.Pick(e.ctx, scopedInstallPrompt(systemChoices, dbEngine), "DB_VERSION", dbEngine, dbEngine+" version", false)
		if err != nil {
			return preparedInstallPlan{}, err
		}
	}
	if err := e.stack.PreflightDB(e.ctx, dbEngine); err != nil {
		return preparedInstallPlan{}, err
	}

	phpPrompter := choices
	if interactive {
		phpPrompter = e.prompter
	}
	phpSelection, err := e.selectInstallPHP(finder, sectionInstallPrompt(phpPrompter, installSectionPHP), interactive)
	if err != nil {
		return preparedInstallPlan{}, err
	}

	tuneRole := "web"
	if dbEngine != "none" {
		tuneRole, err = chooseTuneRole(systemChoices)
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
		choice, err := sectionInstallPrompt(e.prompter, installSectionSystem).Choose("UPGRADE_PACKAGES", "Upgrade installed OS packages first? Services may restart and a reboot may be needed.", "skip", []ui.Option{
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
			PHPVersions: phpSelection.versions, AllowEOLPHPVersions: phpSelection.allowEOL, TuneRole: tuneRole,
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
	u.Title("PHP")
	u.Info("Versions: %s", strings.Join(p.core.PHPVersions, ", "))
	if len(p.core.PHPVersions) > 1 {
		u.Info("Default PHP for new sites: %s", p.core.PHPVersions[0])
	}
	u.Title("System changes")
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
	panels  map[string]preparedPanel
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
	panels := make(map[string]preparedPanel)
	for _, choice := range choices.Choices() {
		if choice.Name != "panel" {
			continue
		}
		opts, err := e.preparePanel(scopedInstallPrompt(e.prompter, choice.Domain), panel.InstallOptions{Domain: choice.Domain})
		if err != nil {
			return preparedInstallExtras{}, err
		}
		panels[choice.Domain] = opts
	}
	for _, name := range selected {
		var keys []string
		switch name {
		case "wp":
			keys = []string{"MEOW_WP_CORE", "MEOW_WP_ADMIN_USER", "MEOW_WP_ADMIN_EMAIL", "MEOW_WP_TITLE", "MEOW_WP_ADMIN_PASSWORD"}
		case "laravel":
			keys = []string{"MEOW_LARAVEL_CRON"}
		}
		for _, key := range keys {
			presets[key] = e.getenv(key)
		}
	}
	return preparedInstallExtras{choices: choices, presets: presets, panels: panels}, nil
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
			if opts, ok := p.panels[extra.Domain]; ok {
				u.Title("Panel access")
				reviewPanel(u, opts)
			}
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
	if e.isTTY() && !e.dry && e.getenv("MEOW_YES") != "1" && len(plan.panels) != 0 {
		ok, err := e.prompter.Confirm("INSTALL_CONFIRM", "Apply this optional setup?")
		if err != nil || !ok {
			return err
		}
	}
	_, err = e.runInstallExtras(plan, phpVersion)
	return err
}

func (e *cliEnv) runInstallExtras(plan preparedInstallExtras, phpVersion string) ([]panel.InstallResult, error) {
	choices := plan.choices.Choices()
	if len(choices) == 0 {
		e.ui.Info("No extras selected")
		return nil, nil
	}
	if e.dry {
		for _, extra := range choices {
			if extra.Domain == "" {
				e.ui.Info("Would install %s", extra.Name)
			} else {
				e.ui.Info("Would install %s on %s", extra.Name, extra.Domain)
			}
		}
		return nil, nil
	}
	target := &installExtrasTarget{Stack: e.stack, panels: plan.panels, prompter: &ui.Prompter{UI: e.ui, Getenv: func(name string) string {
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
		return target.panelAccess, fmt.Errorf("core stack installed; optional setup stopped: %w", err)
	}
	return target.panelAccess, nil
}

// Prepared optional installs use generated credentials and application defaults
// unless the operator supplied an explicit environment override.
type installExtrasTarget struct {
	*stack.Stack
	prompter    *ui.Prompter
	panels      map[string]preparedPanel
	panelAccess []panel.InstallResult
}

func (t *installExtrasTarget) InstallPanel(ctx context.Context, domain string) error {
	m := t.Panel()
	result, err := t.panels[domain].install(ctx, m, t.prompter.UI)
	t.panelAccess = append(t.panelAccess, result)
	return err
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

type installPHPSelection struct {
	versions []string
	allowEOL []string
}

func (e *cliEnv) selectInstallPHP(finder *versions.Finder, choices *ui.Prompter, multiple bool) (installPHPSelection, error) {
	allowEOL := e.getenv("MEOW_ALLOW_EOL") == "1"
	if multiple && e.getenv("MEOW_PHP_VERSION") == "" && e.getenv("MEOW_PHP_EXTRA") == "" &&
		e.getenv("MEOW_PHP_ADD_MORE") == "" && e.getenv("MEOW_PHP_EXTRA_VERSION") == "" {
		mode, err := choices.Choose("PHP_CATALOG", "Which PHP versions should be shown?", "supported", []ui.Option{
			{Value: "supported", Label: "Supported PHP versions"},
			{Value: "advanced", Label: "Advanced: show legacy PHP versions too"},
		})
		if err != nil {
			return installPHPSelection{}, err
		}
		catalogMode := versions.PHPSupported
		switch mode {
		case "supported":
		case "advanced":
			catalogMode = versions.PHPAdvanced
		default:
			return installPHPSelection{}, fmt.Errorf("invalid PHP catalog %q", mode)
		}
		catalog, err := finder.PHPCatalog(e.ctx, catalogMode)
		if err != nil {
			return installPHPSelection{}, err
		}
		options, recommended := catalog.Options(), catalog.Recommended
		if len(options) == 0 {
			return installPHPSelection{}, errors.New("no PHP versions available for this host")
		}
		labels := make(map[string]string, len(options))
		for i := range options {
			if options[i].Value == recommended {
				options[i].Label += " (recommended)"
			}
			labels[options[i].Value] = options[i].Label
		}
		selected, err := scopedInstallPrompt(choices, mode).MultiChooseNamed("PHP_VERSIONS", "PHP versions", recommended, options)
		if err != nil {
			return installPHPSelection{}, err
		}
		var selectedLegacy []string
		for _, entry := range catalog.Entries {
			if entry.IsLegacy() && slices.Contains(selected, entry.Version) {
				selectedLegacy = append(selectedLegacy, entry.Version)
			}
		}
		if len(selectedLegacy) != 0 {
			ack, err := scopedInstallPrompt(choices, strings.Join(selected, ",")).Choose("PHP_EOL_CONFIRM",
				"Selected legacy PHP has reached end of upstream support. Install it anyway?", "cancel",
				[]ui.Option{{Value: "cancel", Label: "Cancel"}, {Value: "install", Label: "Install legacy PHP"}})
			if err != nil {
				return installPHPSelection{}, err
			}
			if ack != "install" {
				return installPHPSelection{}, ui.ErrPromptCancelled
			}
		}
		if len(selected) < 2 {
			return installPHPSelection{versions: selected, allowEOL: selectedLegacy}, nil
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
			return installPHPSelection{}, err
		}
		selected = slices.DeleteFunc(selected, func(version string) bool { return version == primary })
		return installPHPSelection{versions: append([]string{primary}, selected...), allowEOL: selectedLegacy}, nil
	}
	primary, err := finder.Pick(e.ctx, choices, "PHP_VERSION", "php", "PHP version", allowEOL)
	if err != nil {
		return installPHPSelection{}, err
	}
	selected := []string{primary}
	if e.getenv("MEOW_PHP_EXTRA") != "" || e.getenv("MEOW_PHP_ADD_MORE") != "" || e.getenv("MEOW_PHP_EXTRA_VERSION") != "" {
		selected, err = e.pickExtraPHPVersions(finder, primary, allowEOL)
		if err != nil {
			return installPHPSelection{}, err
		}
	}
	selection := installPHPSelection{versions: selected}
	if allowEOL {
		selection.allowEOL = slices.Clone(selected)
	}
	return selection, nil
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
			if err := finder.ValidatePHPInstall(e.ctx, v, allowEOL); err != nil {
				return nil, fmt.Errorf("MEOW_PHP_EXTRA: %w", err)
			}
			phpVers = append(phpVers, v)
		}
		return phpVers, nil
	}
	if e.getenv("MEOW_YES") == "1" || (!e.isTTY() && e.prompter.In == nil) {
		return phpVers, nil
	}
	for {
		choices := scopedInstallPrompt(sectionInstallPrompt(e.prompter, installSectionPHP), strings.Join(phpVers, ","))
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
