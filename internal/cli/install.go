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
	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/php"
	"meow/internal/core/stack/site"
	"meow/internal/core/stack/wp"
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
				return e.installExtrasOnly(false)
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
		if active, _, err := e.stack.Distro.FirewallStatus(e.ctx); err == nil && !active {
			e.ui.Info("The firewall is off. Turn it on with: sudo meow security harden")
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
	if interactive || e.getenv("MEOW_INSTALL_PROFILE") != "" {
		preferred := "web"
		if e.getenv("MEOW_EDITION") == "full" {
			preferred = "panel"
		}
		profile, err = e.prompter.Choose("INSTALL_PROFILE", "What would you like to set up?", preferred, []ui.Option{
			{Value: "web", Label: "Web server (recommended settings)"},
			{Value: "panel", Label: "Web server + control panel"},
			{Value: "custom", Label: "Custom setup (versions, tuning, and apps)"},
		})
		if err != nil {
			return preparedInstallPlan{}, err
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

	selected, err := e.selectInstallExtras(profile, interactive && (profile == "custom" || edits.extras), dbEngine != "none")
	if err != nil {
		return preparedInstallPlan{}, err
	}
	extras, err := e.prepareInstallExtras(selected, dbEngine, profile == "custom" || edits.panel, edits.checkPanelDNS)
	if err != nil {
		return preparedInstallPlan{}, err
	}
	plan := preparedInstallPlan{
		core: stack.InstallPlan{
			UpgradePackages: upgrade, NginxTrack: nginxTrack, DBEngine: dbEngine, DBVersion: dbVer,
			PHPVersions: phpSelection.versions, AllowEOLPHPVersions: phpSelection.allowEOL, TuneRole: tuneRole,
		},
		extras:   extras,
		editable: interactive, phpNotice: phpSelection.notice,
	}
	return plan, nil
}

func (e *cliEnv) selectInstallExtras(profile string, choose, hasDB bool) ([]string, error) {
	if raw := e.getenv("MEOW_EXTRAS"); raw != "" {
		return stack.ParseExtras(raw)
	}
	var selected []string
	chosenApps := false
	if choose {
		prompt := sectionInstallPrompt(e.prompter, installSectionExtras)
		question := "Install optional apps now?"
		if !hasDB {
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
				if e.getenv("MEOW_EXTRA_"+strings.ToUpper(name)) != "" || !hasDB && name == "wp" {
					continue
				}
				options = append(options, ui.Option{Value: name, Label: stack.ExtraLabel(name)})
			}
			if len(options) > 0 {
				defaultChoice := ""
				if profile == "panel" && e.getenv("MEOW_EXTRA_PANEL") == "" {
					defaultChoice = "panel"
				}
				chosenApps = true
				selected, err = scopedInstallPrompt(prompt, dbEngineScope(hasDB)).MultiChooseNamed("INSTALL_APPS", "Optional apps to install", defaultChoice, options)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	var extras []string
	for _, name := range stack.AllExtras {
		key := "EXTRA_" + strings.ToUpper(name)
		enabled := slices.Contains(selected, name) || !chosenApps && name == "panel" && profile == "panel"
		if e.getenv("MEOW_"+key) != "" {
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
	p.extras.review(u)
	u.Title("Stack and system changes")
	u.Info("nginx: %s", p.core.NginxTrack)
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
}

type preparedInstallExtra struct {
	name, siteDomain string
	wordPressAdmin   *wp.AdminOptions
	laravelScheduler bool
	panel            *preparedPanel
}

func (extra preparedInstallExtra) domain() string {
	if extra.panel != nil {
		return extra.panel.Domain
	}
	return extra.siteDomain
}

type preparedInstallExtras []preparedInstallExtra

func (p preparedInstallExtras) hasPanel() bool {
	return slices.ContainsFunc(p, func(extra preparedInstallExtra) bool { return extra.panel != nil })
}

func (e *cliEnv) prepareInstallExtras(selected []string, dbEngine string, advancedPanel bool, checkPanelDNS panelDNSReview) (preparedInstallExtras, error) {
	if slices.Contains(selected, "wp") && (dbEngine == "" || dbEngine == "none") {
		return nil, errors.New("WordPress requires a MariaDB or MySQL database")
	}
	choices, err := stack.PrepareExtras(selected, sectionInstallPrompt(e.prompter, installSectionExtras))
	if err != nil {
		return nil, err
	}

	var plan preparedInstallExtras
	for _, choice := range choices.Choices() {
		extra := preparedInstallExtra{name: choice.Name}
		switch choice.Name {
		case "panel":
			if checkPanelDNS.lookup == nil {
				checkPanelDNS.lookup = e.stack.Certbot().CheckDNS
			}
			validated := choices
			opts, err := e.preparePanelWithDomainCheck(e.prompter, panel.InstallOptions{Domain: choice.Domain}, advancedPanel, func(domain string) error {
				var err error
				validated, err = choices.WithPanelDomain(choice.Domain, domain)
				return err
			}, checkPanelDNS)
			if err != nil {
				return nil, err
			}
			choices, extra.panel = validated, &opts
		case "wp":
			user := e.getenv("MEOW_WP_ADMIN_USER")
			if user != "" || installExtraYes(e.getenv("MEOW_WP_CORE")) {
				extra.wordPressAdmin = &wp.AdminOptions{
					User: user, Email: e.getenv("MEOW_WP_ADMIN_EMAIL"),
					Title: e.getenv("MEOW_WP_TITLE"), Password: e.getenv("MEOW_WP_ADMIN_PASSWORD"),
				}
			}
		case "laravel":
			extra.laravelScheduler = installExtraYes(e.getenv("MEOW_LARAVEL_CRON"))
		}
		if extra.panel == nil {
			extra.siteDomain = choice.Domain
		}
		plan = append(plan, extra)
	}
	return plan, nil
}

func installExtraYes(value string) bool {
	return strings.HasPrefix(value, "y") || strings.HasPrefix(value, "Y")
}

func (p preparedInstallExtras) review(u *ui.UI) {
	u.Title("Optional apps")
	if len(p) == 0 {
		u.Info("None")
	}
	for _, extra := range p {
		if domain := extra.domain(); domain == "" {
			u.Info("%s", stack.ExtraLabel(extra.name))
		} else {
			u.Info("%s on %s", stack.ExtraLabel(extra.name), domain)
			if extra.panel != nil {
				reviewPanel(u, *extra.panel)
			}
		}
	}
}

// installExtrasOnly installs the selected optional apps on an existing stack.
// recordPending keeps the resume record up to date; only a resume does that,
// so a plain --extras-only run leaves an existing record alone.
func (e *cliEnv) installExtrasOnly(recordPending bool) error {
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
	selected, err := stack.SelectExtras(e.prompter, e.getenv)
	if err != nil {
		return err
	}
	plan, err := e.prepareInstallExtras(selected, env.DB.Engine, true, panelDNSReview{})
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

// extrasMilestones counts the optional apps that report progress; previews
// only list them.
func extrasMilestones(plan preparedInstallExtras, dry bool) int {
	if dry {
		return 0
	}
	return len(plan)
}

type installExtrasResult struct {
	completed []string
	pending   []string
	panels    []panel.InstallResult
	handoffs  []func() error
	// resumable reports that the unfinished apps are recorded for --resume.
	resumable bool
}

// pendingAppRecords turns the plan into resume records, keeping the
// WordPress and Laravel choices but never the WordPress admin password.
func pendingAppRecords(plan preparedInstallExtras) []state.PendingApp {
	apps := make([]state.PendingApp, 0, len(plan))
	for _, extra := range plan {
		app := state.PendingApp{Name: extra.name, Domain: extra.domain()}
		switch extra.name {
		case "wp":
			app.WordPress = &state.PendingWordPress{}
			if admin := extra.wordPressAdmin; admin != nil {
				*app.WordPress = state.PendingWordPress{Core: true, AdminUser: admin.User, AdminEmail: admin.Email, Title: admin.Title}
			}
		case "laravel":
			scheduler := extra.laravelScheduler
			app.LaravelScheduler = &scheduler
		}
		apps = append(apps, app)
	}
	return apps
}

// savePendingApps records the optional apps still to install so that
// `meow install --resume` can continue them. ctx must hold the install lock.
// A failed write only costs the shorter recovery command, so it is reported
// and the install goes on.
func (e *cliEnv) savePendingApps(ctx context.Context, plan preparedInstallExtras) bool {
	return e.savePendingRecords(ctx, pendingAppRecords(plan))
}

// savePendingRecords writes the resume record like savePendingApps.
func (e *cliEnv) savePendingRecords(ctx context.Context, apps []state.PendingApp) bool {
	if err := e.state.WritePendingApps(ctx, apps); err != nil {
		e.ui.Warn("%v", err)
		return false
	}
	return true
}

type installExtraFailure struct {
	name, domain string
	cause        error
}

func (f *installExtraFailure) Error() string {
	if f.domain != "" {
		return fmt.Sprintf("installing %s for %s: %v", stack.ExtraLabel(f.name), f.domain, f.cause)
	}
	return fmt.Sprintf("installing %s: %v", stack.ExtraLabel(f.name), f.cause)
}

func (f *installExtraFailure) Unwrap() error { return f.cause }

// runInstallExtras installs the plan in order. With recordPending it keeps the
// resume record to the apps still to install, so a failure can be resumed.
func (e *cliEnv) runInstallExtras(ctx context.Context, plan preparedInstallExtras, phpVersion string, report func(stack.InstallProgress), deferHandoff, recordPending bool) (installExtrasResult, error) {
	var result installExtrasResult
	if len(plan) == 0 {
		e.ui.Info("No optional apps selected")
		return result, nil
	}
	if e.dry {
		for _, extra := range plan {
			if domain := extra.domain(); domain != "" {
				e.ui.Info("Would install %s on %s", stack.ExtraLabel(extra.name), domain)
			} else {
				e.ui.Info("Would install %s", stack.ExtraLabel(extra.name))
			}
		}
		return result, nil
	}
	for _, extra := range plan {
		result.pending = append(result.pending, stack.ExtraLabel(extra.name))
	}
	result.resumable = recordPending && e.savePendingApps(ctx, plan)
	for i, extra := range plan {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		label := result.pending[0]
		result.pending = result.pending[1:]
		domain := extra.domain()
		if domain != "" {
			label += " for " + domain
		}
		event := stack.InstallProgress{ID: "extra:" + extra.name, Name: "Installing " + label, State: stack.InstallRunning}
		if len(result.pending) > 0 {
			event.Next = "Install " + result.pending[0]
		}
		report(event)

		var err error
		if extra.panel != nil {
			manager := e.stack.Panel()
			if deferHandoff {
				manager.DeferAdminHandoff = func(handoff func() error) {
					result.handoffs = append(result.handoffs, handoff)
				}
			}
			manager.InstallActivity = func(detail string) {
				report(stack.InstallProgress{ID: event.ID, Name: event.Name, Detail: detail, State: stack.InstallRunning})
			}
			var access panel.InstallResult
			access, err = extra.panel.install(ctx, manager, e.ui)
			result.panels = append(result.panels, access)
			if err == nil && access.RetryHTTPS() != "" {
				report(stack.InstallProgress{ID: "extra:panel:https", Name: "Panel HTTPS pending", State: stack.InstallAttention})
			}
		} else {
			err = extra.install(ctx, e.stack, phpVersion)
		}
		event.Next = ""
		if err != nil {
			event.State = stack.InstallFailed
			if errors.Is(err, context.Canceled) {
				event.State = stack.InstallStopped
			}
			report(event)
			return result, &installExtraFailure{name: extra.name, domain: domain, cause: err}
		}
		result.completed = append(result.completed, label)
		event.State = stack.InstallDone
		report(event)
		if recordPending {
			result.resumable = e.savePendingApps(ctx, plan[i+1:]) && result.resumable
		}
	}
	return result, nil
}

func (extra preparedInstallExtra) install(ctx context.Context, s *stack.Stack, phpVersion string) error {
	switch extra.name {
	case "pma":
		return s.PMA().Install(ctx, extra.siteDomain)
	case "composer":
		return s.Composer().Install(ctx, phpVersion)
	case "certbot":
		return s.Distro.CertbotInstall(ctx)
	case "wp":
		m := s.WP()
		m.Admin = extra.wordPressAdmin
		m.SkipCoreInstall = m.Admin == nil
		_, err := m.Install(ctx, site.AddOptions{Domain: extra.siteDomain, PHP: phpVersion})
		return err
	case "laravel":
		m := s.Laravel()
		m.Schedule = &extra.laravelScheduler
		_, err := m.New(ctx, site.AddOptions{Domain: extra.siteDomain, PHP: phpVersion})
		return err
	default:
		return fmt.Errorf("unknown optional app %q", extra.name)
	}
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

// resumePendingApps installs the recorded apps by answering the app, domain,
// and WordPress and Laravel questions from the record, unless a flag or
// variable already answers them. Apps that are already installed are skipped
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
	defer e.withPresets(e.resumePresets(remaining))()
	e.ui.Info("Continuing with optional apps: %s", pendingAppLabels(remaining))
	return e.installExtrasOnly(true)
}

// resumePresets answers the installer questions from the recorded apps. A
// value that a flag or variable already sets wins over the recorded one.
func (e *cliEnv) resumePresets(apps []state.PendingApp) map[string]string {
	presets := map[string]string{}
	set := func(key, value string) {
		if value != "" && e.getenv(key) == "" {
			presets[key] = value
		}
	}
	yesNo := func(yes bool) string {
		if yes {
			return "y"
		}
		return "n"
	}
	names := make([]string, 0, len(apps))
	for _, app := range apps {
		names = append(names, app.Name)
		set("MEOW_"+strings.ToUpper(app.Name)+"_DOMAIN", app.Domain)
		if wp := app.WordPress; app.Name == "wp" && wp != nil {
			// A recorded admin name would turn the account back on, so an
			// env that declines the account keeps none of its details.
			if core := e.getenv("MEOW_WP_CORE"); core == "" || installExtraYes(core) {
				set("MEOW_WP_ADMIN_USER", wp.AdminUser)
				set("MEOW_WP_ADMIN_EMAIL", wp.AdminEmail)
				set("MEOW_WP_TITLE", wp.Title)
			}
			set("MEOW_WP_CORE", yesNo(wp.Core))
		}
		if app.Name == "laravel" && app.LaravelScheduler != nil {
			set("MEOW_LARAVEL_CRON", yesNo(*app.LaravelScheduler))
		}
	}
	presets["MEOW_EXTRAS"] = strings.Join(names, ",")
	return presets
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
