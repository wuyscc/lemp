package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/hostsecurity"
	"meow/internal/core/stack"
	"meow/internal/core/stack/php"
	"meow/internal/core/state"
	"meow/internal/core/ui"
	"meow/internal/core/versions"
)

const installVersionLookupTimeout = 45 * time.Second

func newInstallCmd(h Host) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "set up nginx, a database, PHP and optional apps",
		Long: `Install nginx, MariaDB or MySQL, PHP-FPM and any optional apps you pick,
then size them for this server. Run it with sudo on a fresh server; it asks a
few questions and shows the plan before it changes anything.

For an unattended install, pass these flags or set the matching variables.
A flag that is set wins over its variable.
  --yes           MEOW_YES=1             accept the default answer to every question
  --profile       MEOW_INSTALL_PROFILE   web, panel or custom
  --db            MEOW_DB_ENGINE         mariadb, mysql or none
  --php           MEOW_PHP_VERSION       PHP version to install, such as 8.3
                  MEOW_EXTRAS            comma-separated apps: pma, composer, wp, laravel, certbot, panel
  --panel-domain  MEOW_PANEL_DOMAIN      domain for the control panel
--profile, --db and --php apply only to a fresh install, not to --resume or
--extras-only.`,
		Example: `  meow install
  meow install --dry-run
  meow install --yes --profile web --php 8.3
  meow install --yes --profile panel --db mariadb --panel-domain panel.example.com
  meow install --resume`,
		GroupID: groupSetup,
		Args:    cobra.NoArgs,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		// Reject bad choices before the environment opens or anything runs.
		presets, err := installFlagPresets(cmd)
		if err != nil {
			return err
		}
		return cliRun(h, func(e *cliEnv, _ []string) error {
			defer e.withPresets(presets)()
			resume, _ := cmd.Flags().GetBool("resume")
			extrasOnly, _ := cmd.Flags().GetBool("extras-only")
			switch {
			case resume:
				return e.resumeInstall()
			case extrasOnly:
				return e.installExtrasOnly(nil)
			default:
				upgrade, _ := cmd.Flags().GetBool("upgrade-packages")
				return e.runInstallInteractive(upgrade)
			}
		})(cmd, args)
	}
	cmd.Flags().Bool("dry-run", false, "preview changes without modifying the system")
	cmd.Flags().Bool("yes", false, "accept the default answer to every question (same as MEOW_YES=1)")
	cmd.Flags().String("profile", "", "what to set up: web, panel or custom (same as MEOW_INSTALL_PROFILE)")
	cmd.Flags().String("db", "", "database engine: mariadb, mysql or none (same as MEOW_DB_ENGINE)")
	cmd.Flags().String("php", "", "PHP version to install, such as 8.3 (same as MEOW_PHP_VERSION)")
	cmd.Flags().String("panel-domain", "", "domain for the control panel (same as MEOW_PANEL_DOMAIN)")
	cmd.Flags().Bool("resume", false, "finish an interrupted core install from its saved checkpoint")
	cmd.Flags().Bool("extras-only", false, "install selected extras on an existing stack")
	cmd.Flags().Bool("upgrade-packages", false, "upgrade installed OS packages before setting up the stack")
	cmd.MarkFlagsMutuallyExclusive("resume", "extras-only", "upgrade-packages")
	return cmd
}

func (e *cliEnv) runWelcome() error {
	// install.sh has just announced the install, so go straight to the setup.
	if e.getenv("MEOW_BOOTSTRAPPED") == "1" && e.isTTY() && e.getenv("MEOW_START_INSTALL") == "" {
		return e.runInstallInteractive(false)
	}
	e.ui.Title("meow " + buildinfo.Version + " is ready")
	if e.getenv("MEOW_YES") != "1" && !e.isTTY() && e.getenv("MEOW_START_INSTALL") == "" {
		e.ui.Info("Next: meow install     (all commands: meow help)")
		return nil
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
	if !e.dry {
		unlock, err := e.holdInstallLock(e.state.LockInstall)
		if err != nil {
			return err
		}
		defer unlock()
	}
	if e.isTTY() && e.getenv("MEOW_YES") != "1" {
		e.ui.Info("Checking whether this server is ready for setup")
	}
	if err := e.stack.CheckInstallFresh(e.ctx); err != nil {
		if errors.As(err, &interrupted) {
			return fmt.Errorf("an interrupted install can continue with sudo meow install --resume: %w", err)
		}
		return err
	}
	plan, err := e.reviewInstallPlan(upgrade)
	if err != nil {
		return err
	}

	if !e.dry {
		e.savePendingApps(e.ctx, plan.extras)
	}
	start := time.Now()
	finished := e.runInstallExecution("Setting up this server", len(stack.InstallPhases)+extrasMilestones(plan.extras, e.dry), func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
		var run installProgressResult
		run.result, run.err = e.stack.InstallFreshWithProgress(ctx, plan.core, func(event stack.InstallProgress) {
			if event.ID == stack.InstallFinalizePhase && event.State == stack.InstallRunning && len(plan.extras) > 0 {
				event.Next = "Install " + stack.ExtraLabel(plan.extras[0].name)
			}
			report(event)
		})
		if run.err != nil {
			return run
		}
		run.coreComplete = true
		run.extras, run.err = e.runInstallExtras(ctx, plan.extras, plan.core.PHPVersions[0], report, true, true)
		return run
	})
	showPanelNextSteps(e.ui, finished.extras.panels)
	var handoffErr error
	for _, handoff := range finished.extras.handoffs {
		handoffErr = errors.Join(handoffErr, handoff())
	}
	if finished.err != nil {
		if finished.coreComplete {
			return fmt.Errorf("core stack installed; optional setup stopped: %w", errors.Join(finished.err, handoffErr))
		}
		return fmt.Errorf("stack setup stopped: %w", finished.err)
	}
	res := finished.result

	title := "Server ready"
	if e.dry {
		title = "Install preview complete"
	}
	next := "meow site add example.com"
	if res.DBEngine != "" {
		next += " --db"
	}
	e.ui.Summary(title, installCompletion(res, plan, finished.extras.panels, time.Since(start), next, e.ui.LogPath(), e.dry)...)
	if !e.dry {
		managed, _ := (hostsecurity.Manager{Root: e.root, Runner: e.runner}).ManagesNFT()
		if !managed {
			if active, _, err := e.stack.Distro.FirewallStatus(e.ctx); err == nil && !active {
				e.ui.Info("The firewall is off. Turn it on with: sudo meow security harden")
			}
		}
	}
	if handoffErr != nil {
		return fmt.Errorf("setup finished; panel credential handoff needs attention: %w", handoffErr)
	}
	return nil
}

func (e *cliEnv) prepareInstall(interactive, upgrade bool, edits installSections) (preparedInstallPlan, error) {
	var err error
	profile := "custom"
	var edition, mode string
	if preset := e.getenv("MEOW_INSTALL_PROFILE"); preset != "" {
		profile = preset
	} else if interactive {
		edition = e.getenv("MEOW_EDITION")
		if edition == "" {
			edition, err = e.prompter.Choose("INSTALL_EDITION", "Which edition would you like to install?", "full", []ui.Option{
				{Value: "full", Label: "CLI + web panel"},
				{Value: "cli", Label: "CLI only"},
			})
			if err != nil {
				return preparedInstallPlan{}, err
			}
		}
		if edition != "cli" && edition != "full" {
			return preparedInstallPlan{}, fmt.Errorf("invalid install edition %q (choose cli or full)", edition)
		}
		mode, err = e.prompter.Choose("INSTALL_MODE", "How would you like to set up this server?", "simple", []ui.Option{
			{Value: "simple", Label: "Simple (recommended stack)"},
			{Value: "advanced", Label: "Advanced (choose stack and apps)"},
		})
		if err != nil {
			return preparedInstallPlan{}, err
		}
		switch mode {
		case "simple":
			profile = "web"
		case "advanced":
		default:
			return preparedInstallPlan{}, fmt.Errorf("invalid install mode %q (choose simple or advanced)", mode)
		}
	}
	choices := e.prompter
	switch profile {
	case "web", "panel":
		if !edits.system {
			choices = &ui.Prompter{UI: e.prompter.UI, Getenv: e.getenv, MenuDefaults: true}
		}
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
	finder.LookupTimeout = installVersionLookupTimeout
	var dbVer string
	if dbEngine != "none" {
		if interactive {
			engine := "MariaDB"
			if dbEngine == "mysql" {
				engine = "MySQL"
			}
			e.ui.Info("Checking %s versions and package availability", engine)
		}
		dbVer, err = finder.Pick(e.ctx, scopedInstallPrompt(systemChoices, dbEngine), "DB_VERSION", dbEngine, dbEngine+" version", false)
		if err != nil {
			return preparedInstallPlan{}, err
		}
		if interactive {
			e.ui.Info("Checking for existing database services")
		}
	}
	if err := e.stack.PreflightDB(e.ctx, dbEngine); err != nil {
		return preparedInstallPlan{}, err
	}

	tuneRole := "web"
	if dbEngine != "none" {
		tuneRole, err = chooseTuneRole(systemChoices)
		if err != nil {
			return preparedInstallPlan{}, err
		}
	}

	if !upgrade && interactive && (profile == "custom" || edits.system) {
		choice, err := systemChoices.Choose("UPGRADE_PACKAGES", "Upgrade installed OS packages first? Services may restart and a reboot may be needed.", "skip", []ui.Option{
			{Value: "skip", Label: "Skip OS upgrades"}, {Value: "upgrade", Label: "Upgrade packages"},
		})
		if err != nil {
			return preparedInstallPlan{}, err
		}
		if choice != "skip" && choice != "upgrade" {
			return preparedInstallPlan{}, fmt.Errorf("invalid package upgrade choice %q", choice)
		}
		upgrade = choice == "upgrade"
	}

	choosePHP := interactive && (profile == "custom" || edits.php)
	phpPrompter := choices
	if choosePHP {
		phpPrompter = e.prompter
	} else if interactive && !choices.MenuDefaults {
		phpPrompter = &ui.Prompter{UI: e.prompter.UI, Getenv: e.getenv, MenuDefaults: true}
	}
	if interactive {
		e.ui.Info("Checking PHP versions and package availability")
	}
	var phpSelection installPHPSelection
	if interactive && !choosePHP && !e.hasInstallPHPPresets() {
		catalog, err := finder.PHPCatalog(e.ctx, versions.PHPSupported)
		if err != nil {
			return preparedInstallPlan{}, err
		}
		phpSelection.versions = []string{catalog.Recommended}
		for _, entry := range catalog.Entries {
			if entry.Version == catalog.Recommended && entry.Evidence != versions.PHPRepositoryProbe && entry.Evidence != versions.PHPVerifiedRecipe {
				phpSelection.notice = "PHP recommendation uses cached or fallback information. The installer will check package availability during setup."
			}
		}
	} else {
		phpSelection, err = e.selectInstallPHP(finder, sectionInstallPrompt(phpPrompter, installSectionPHP), choosePHP)
		if err != nil {
			return preparedInstallPlan{}, err
		}
	}

	selected, err := e.selectInstallExtras(installExtrasSelection{
		profile: profile,
		edition: edition,
		choose:  interactive && (profile == "custom" || edits.extras),
		hasDB:   dbEngine != "none",
	})
	if err != nil {
		return preparedInstallPlan{}, err
	}
	extras, err := e.prepareInstallExtras(selected, nil, dbEngine, profile == "custom" || edits.panel, edits.checkPanelDNS)
	if err != nil {
		return preparedInstallPlan{}, err
	}
	plan := preparedInstallPlan{
		core: stack.InstallPlan{
			UpgradePackages: upgrade, NginxTrack: nginxTrack, DBEngine: dbEngine, DBVersion: dbVer,
			PHPVersions: phpSelection.versions, AllowEOLPHPVersions: phpSelection.allowEOL, TuneRole: tuneRole,
		},
		extras:   extras,
		editable: interactive, mode: mode, phpNotice: phpSelection.notice,
	}
	return plan, nil
}

type installExtrasSelection struct {
	profile    string
	edition    string
	choose     bool
	hasDB      bool
	extrasOnly bool
}

func (e *cliEnv) selectInstallExtras(opts installExtrasSelection) ([]string, error) {
	if raw := e.getenv("MEOW_EXTRAS"); raw != "" {
		return stack.ParseExtras(raw)
	}
	if opts.extrasOnly && e.getenv("MEOW_YES") == "1" {
		return nil, nil
	}
	var selected []string
	chosenApps := false
	if !opts.extrasOnly && opts.choose {
		prompt := sectionInstallPrompt(e.prompter, installSectionExtras)
		question := "Install optional apps now?"
		if !opts.hasDB {
			question += " WordPress needs MariaDB or MySQL."
		}
		add, err := prompt.Choose("INSTALL_OPTIONAL_APPS", question, "skip", []ui.Option{
			{Value: "skip", Label: "Skip optional apps"}, {Value: "choose", Label: "Choose optional apps"},
		})
		if err != nil {
			return nil, err
		}
		if add == "choose" {
			var options []ui.Option
			for _, name := range stack.AllExtras {
				if (name == "panel" && opts.edition != "") || e.getenv("MEOW_EXTRA_"+strings.ToUpper(name)) != "" || !opts.hasDB && name == "wp" {
					continue
				}
				options = append(options, ui.Option{Value: name, Label: stack.ExtraLabel(name)})
			}
			if len(options) > 0 {
				defaultChoice := ""
				if opts.profile == "panel" && e.getenv("MEOW_EXTRA_PANEL") == "" {
					defaultChoice = "panel"
				}
				chosenApps = true
				selected, err = scopedInstallPrompt(prompt, dbEngineScope(opts.hasDB)).MultiChooseNamed("INSTALL_APPS", "Optional apps to install", defaultChoice, options)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	fullPanel := opts.extrasOnly && e.getenv("MEOW_EDITION") == "full"
	var extras []string
	for _, name := range stack.AllExtras {
		key := "EXTRA_" + strings.ToUpper(name)
		envSet := e.getenv("MEOW_"+key) != ""
		enabled := slices.Contains(selected, name) || !chosenApps && name == "panel" && (opts.profile == "panel" || fullPanel)
		if name == "panel" && opts.edition != "" {
			enabled = opts.edition == "full"
		}
		if opts.extrasOnly {
			if !opts.hasDB && name == "wp" && !envSet {
				continue
			}
			if !(fullPanel && name == "panel" && !envSet) {
				var err error
				enabled, err = e.prompter.AskYN(key, "Install "+stack.ExtraLabel(name)+"?", enabled)
				if err != nil {
					return nil, err
				}
			}
		} else if envSet {
			var err error
			enabled, err = e.prompter.AskYN(key, "Install "+stack.ExtraLabel(name)+"?", enabled)
			if err != nil {
				return nil, err
			}
		}
		if enabled {
			extras = append(extras, name)
		}
	}
	return extras, nil
}

func dbEngineScope(hasDB bool) string {
	if hasDB {
		return "with-db"
	}
	return "without-db"
}

type preparedInstallPlan struct {
	editable  bool
	mode      string
	phpNotice string
	core      stack.InstallPlan
	extras    preparedInstallExtras
}

func (p preparedInstallPlan) databaseLabel() string {
	if p.core.DBEngine == "none" {
		return ""
	}
	return p.core.DBEngine + " " + p.core.DBVersion
}

func (p preparedInstallPlan) review(u *ui.UI) {
	u.Title("Review installation")
	edition := "CLI only"
	if p.extras.hasPanel() {
		edition = "CLI + web panel"
	}
	u.Info("Edition: %s", edition)
	switch p.mode {
	case "simple":
		u.Info("Setup mode: Simple")
	case "advanced":
		u.Info("Setup mode: Advanced")
	}

	u.Title("Stack and system changes")
	u.Info("nginx: %s track", p.core.NginxTrack)
	database := p.databaseLabel()
	if database == "" {
		database = "None"
	}
	u.Info("Database: %s", database)
	u.Info("PHP versions: %s", strings.Join(p.core.PHPVersions, ", "))
	if len(p.core.PHPVersions) > 0 {
		u.Info("Default PHP for new sites: %s", p.core.PHPVersions[0])
	}
	if p.phpNotice != "" {
		u.Info("%s", p.phpNotice)
	}
	u.Info("Base packages: install required dependencies")
	u.Info("Security: configure site isolation, nftables firewall, and Fail2ban")
	role := map[string]string{"web": "Mostly websites", "shared": "Websites and database together", "db": "Database-heavy"}[p.core.TuneRole]
	if role == "" {
		role = p.core.TuneRole
	}
	u.Info("Tuning: %s", role)
	if p.core.UpgradePackages {
		u.Info("OS package upgrades: run before stack installation")
	} else {
		u.Info("OS package upgrades: skip")
	}
	p.extras.review(u)
}

// installExtrasOnly installs the selected optional apps on an existing stack.
// A resume passes the recorded apps: they choose the apps, answer what the
// operator's variables do not, and keep the resume record up to date. A plain
// --extras-only run passes nil and leaves an existing record alone.
func (e *cliEnv) installExtrasOnly(resume []state.PendingApp) error {
	recordPending := resume != nil
	env, err := e.loadInstalled()
	if err != nil {
		return err
	}
	if !e.dry {
		unlock, err := e.holdInstallLock(e.state.LockInstall)
		if err != nil {
			return err
		}
		defer unlock()
	}
	hasDB := env.DB.Engine != "" && env.DB.Engine != "none"
	var selected []string
	if recordPending {
		for _, app := range resume {
			selected = append(selected, app.Name)
		}
	} else if selected, err = e.selectInstallExtras(installExtrasSelection{
		hasDB:      hasDB,
		extrasOnly: true,
	}); err != nil {
		return err
	}
	plan, err := e.prepareInstallExtras(selected, resume, env.DB.Engine, true, panelDNSReview{})
	if err != nil {
		return err
	}
	if len(plan) == 0 {
		e.ui.Info("No optional apps selected")
		return nil
	}
	phpVersion := e.stack.DefaultPHP()
	plan.review(e.ui)
	if e.isTTY() && !e.dry && e.getenv("MEOW_YES") != "1" {
		ok, err := e.prompter.Confirm("INSTALL_CONFIRM", "Apply this optional setup?")
		if err != nil {
			return err
		}
		if !ok {
			e.ui.Info("Optional setup cancelled.")
			return nil
		}
	}
	finished := e.runInstallExecution("Setting up optional apps", extrasMilestones(plan, e.dry), func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
		extras, err := e.runInstallExtras(ctx, plan, phpVersion, report, false, recordPending)
		return installProgressResult{coreComplete: true, extras: extras, err: err}
	})
	if finished.err != nil {
		return fmt.Errorf("core stack installed; optional setup stopped: %w", finished.err)
	}
	showPanelNextSteps(e.ui, finished.extras.panels)
	title, installed := "Optional apps installed", strings.Join(finished.extras.completed, ", ")
	if e.dry {
		title, installed = "Optional apps preview complete", ""
	}
	e.ui.Summary(title, "Installed", installed, "Status", "meow status", "Log", e.ui.LogPath())
	return nil
}

const nothingToResume = "Nothing to resume: this server is set up. Add optional apps with sudo meow install --extras-only"

// resumeInstall finishes an interrupted core install from its checkpoint and
// then any optional apps that setup recorded as still pending. The install
// lock covers both; with no installation state there is nothing to lock.
func (e *cliEnv) resumeInstall() error {
	if !e.dry {
		unlock, err := e.holdInstallLock(e.state.LockInstallResume)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			defer unlock()
		}
	}
	if _, err := os.Lstat(e.state.File()); err == nil {
		apps, err := e.state.LoadPendingApps()
		if err != nil {
			return err
		}
		if len(apps) == 0 {
			e.ui.Info("%s", nothingToResume)
			return nil
		}
		return e.resumePendingApps(apps)
	}
	finished := e.runInstallExecution("Resuming server setup", len(stack.ResumeInstallPhases), func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
		res, err := e.stack.ResumeInstallWithProgress(ctx, report)
		return installProgressResult{result: res, err: err}
	})
	res, err := finished.result, finished.err
	if err != nil {
		return err
	}
	apps, appsErr := e.state.LoadPendingApps()
	if appsErr != nil {
		e.ui.Warn("%v", appsErr)
	}
	if e.dry {
		e.ui.Info("Resume preview complete")
		if len(apps) > 0 {
			e.ui.Info("Then continue with optional apps: %s", pendingAppLabels(apps))
		}
		return nil
	}
	if len(apps) > 0 {
		e.ui.OK("Core install complete (PHP %s)", strings.Join(res.PHPVersions, ", "))
		return e.resumePendingApps(apps)
	}
	e.ui.Summary("Core install complete", "PHP", strings.Join(res.PHPVersions, ", "),
		"Add optional apps", "sudo meow install --extras-only", "Status", "meow status", "Log", e.ui.LogPath())
	return nil
}

// holdInstallLock takes the install lock with lock and makes e.ctx carry it,
// so the stack install and the optional apps below re-enter it. unlock
// restores e.ctx and releases the lock.
func (e *cliEnv) holdInstallLock(lock func(context.Context) (context.Context, func(), error)) (unlock func(), err error) {
	ctx, release, err := lock(e.ctx)
	if err != nil {
		return nil, err
	}
	prev := e.ctx
	e.ctx = ctx
	return func() {
		e.ctx = prev
		release()
	}, nil
}

func pendingAppLabels(apps []state.PendingApp) string {
	labels := make([]string, 0, len(apps))
	for _, app := range apps {
		labels = append(labels, stack.ExtraLabel(app.Name))
	}
	return strings.Join(labels, ", ")
}

// withPresets answers the given MEOW_* variables from presets, ahead of the
// real environment, until restore is called. MEOW_YES also reaches the stack,
// which reads it once when the environment opens.
func (e *cliEnv) withPresets(presets map[string]string) (restore func()) {
	getenv, promptEnv := e.getenv, e.prompter.Getenv
	overlay := func(key string) string {
		if value, ok := presets[key]; ok {
			return value
		}
		return getenv(key)
	}
	e.getenv, e.prompter.Getenv = overlay, overlay
	_, setsYes := presets["MEOW_YES"]
	if setsYes && e.stack != nil {
		e.stack.SetYes(overlay("MEOW_YES") == "1")
	}
	return func() {
		e.getenv, e.prompter.Getenv = getenv, promptEnv
		if setsYes && e.stack != nil {
			e.stack.SetYes(getenv("MEOW_YES") == "1")
		}
	}
}

// installFlagPresets turns the install flags that were set into the MEOW_*
// presets they stand for, rejecting values the installer would not accept.
func installFlagPresets(cmd *cobra.Command) (map[string]string, error) {
	presets := map[string]string{}
	flags := cmd.Flags()
	// The core stack choices mean nothing once the stack exists.
	for _, mode := range []string{"resume", "extras-only"} {
		if !flags.Changed(mode) {
			continue
		}
		for _, choice := range []string{"profile", "db", "php"} {
			if flags.Changed(choice) {
				return nil, fmt.Errorf("--%s cannot be used with --%s: it only applies to a fresh install", choice, mode)
			}
		}
	}
	if flags.Changed("yes") {
		presets["MEOW_YES"] = "0"
		if yes, _ := flags.GetBool("yes"); yes {
			presets["MEOW_YES"] = "1"
		}
	}
	for _, f := range []struct {
		flag, env string
		allowed   []string
	}{
		{"profile", "MEOW_INSTALL_PROFILE", []string{"web", "panel", "custom"}},
		{"db", "MEOW_DB_ENGINE", []string{"mariadb", "mysql", "none"}},
		{"php", "MEOW_PHP_VERSION", nil},
		{"panel-domain", "MEOW_PANEL_DOMAIN", nil},
	} {
		if !flags.Changed(f.flag) {
			continue
		}
		value, _ := flags.GetString(f.flag)
		if f.allowed != nil && !slices.Contains(f.allowed, value) {
			last := len(f.allowed) - 1
			return nil, fmt.Errorf("invalid --%s %q (choose %s or %s)", f.flag, value, strings.Join(f.allowed[:last], ", "), f.allowed[last])
		}
		presets[f.env] = value
	}
	return presets, nil
}

// resumePendingApps installs the recorded apps, answering their domain and
// WordPress and Laravel choices from the record unless a flag or variable
// already answers them. Apps that are already installed are skipped
// and dropped from the record. Other answers, such as passwords, are asked
// again.
func (e *cliEnv) resumePendingApps(apps []state.PendingApp) error {
	for _, app := range apps {
		if !slices.Contains(stack.AllExtras, app.Name) {
			return fmt.Errorf("the pending optional apps record %s names an unknown app %q; remove it to start fresh", e.state.PendingAppsFile(), app.Name)
		}
	}
	remaining := make([]state.PendingApp, 0, len(apps))
	for _, app := range apps {
		installed, err := e.stack.ExtraInstalled(app.Name, app.Domain)
		if err != nil {
			return fmt.Errorf("checking whether %s is installed: %w", stack.ExtraLabel(app.Name), err)
		}
		if installed {
			e.ui.Info("Already installed: %s; skipping", stack.ExtraLabel(app.Name))
			continue
		}
		remaining = append(remaining, app)
	}
	if len(remaining) < len(apps) && !e.dry {
		// e.ctx holds the install lock that resumeInstall took.
		e.savePendingRecords(e.ctx, remaining)
	}
	if len(remaining) == 0 {
		e.ui.Info("%s", nothingToResume)
		return nil
	}
	e.ui.Info("Continuing with optional apps: %s", pendingAppLabels(remaining))
	return e.installExtrasOnly(remaining)
}

type installPHPSelection struct {
	versions []string
	allowEOL []string
	notice   string
}

func (e *cliEnv) hasInstallPHPPresets() bool {
	for _, key := range []string{"MEOW_PHP_VERSION", "MEOW_PHP_EXTRA", "MEOW_PHP_ADD_MORE", "MEOW_PHP_EXTRA_VERSION"} {
		if e.getenv(key) != "" {
			return true
		}
	}
	return false
}

func (e *cliEnv) selectInstallPHP(finder *versions.Finder, choices *ui.Prompter, multiple bool) (installPHPSelection, error) {
	allowEOL := e.getenv("MEOW_ALLOW_EOL") == "1"
	if multiple && !e.hasInstallPHPPresets() {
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
		selected, err := scopedInstallPrompt(choices, mode).AskMultiple(ui.Question{
			Name: "PHP_VERSIONS", Text: "PHP versions to install", Default: recommended,
			Options: options, Checkboxes: true,
		})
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
			ack, err := scopedInstallPrompt(choices, strings.Join(selected, ",")).AskQuestion(ui.Question{
				Name: "PHP_EOL_CONFIRM", Text: "Selected legacy PHP has reached end of upstream support. Install it anyway? (y/n)",
				Default: "n", Validate: func(value string) error {
					switch strings.ToLower(value) {
					case "y", "n", "yes", "no", "install", "cancel":
						return nil
					default:
						return errors.New("enter y or n")
					}
				},
			})
			if err != nil {
				return installPHPSelection{}, err
			}
			if ack != "install" && !strings.EqualFold(ack, "y") && !strings.EqualFold(ack, "yes") {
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
