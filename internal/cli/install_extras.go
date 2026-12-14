package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
	"meow/internal/core/stack/site"
	"meow/internal/core/stack/wp"
	"meow/internal/core/state"
	"meow/internal/core/ui"
)

// installApp is what the installer knows about one optional app beyond what
// the stack knows (label, domain, installed check): how its choices are
// answered, which of them a resume record keeps, and how it is installed.
// Fresh installs, --extras-only, resume and review all read the app from
// installApps instead of switching on its name. An app without an entry has
// no choices of its own and installs through the stack's default.
type installApp struct {
	// answer fills the app's choices beyond its domain.
	answer func(a installAnswers, p *extraPrep, extra *preparedInstallExtra) error
	// record writes the choices that --resume needs back into app. A
	// WordPress admin password is never recorded.
	record func(extra preparedInstallExtra, app *state.PendingApp)
	// install sets the app up.
	install func(ctx context.Context, run *extraRun, extra preparedInstallExtra) error
}

var installApps = map[string]installApp{
	"pma": {install: func(ctx context.Context, run *extraRun, extra preparedInstallExtra) error {
		return run.stack().PMA().Install(ctx, extra.siteDomain)
	}},
	"composer": {install: func(ctx context.Context, run *extraRun, _ preparedInstallExtra) error {
		return run.stack().Composer().Install(ctx, run.phpVersion)
	}},
	"certbot": {install: func(ctx context.Context, run *extraRun, _ preparedInstallExtra) error {
		return run.stack().Distro.CertbotInstall(ctx)
	}},
	"wp": {
		answer: func(a installAnswers, _ *extraPrep, extra *preparedInstallExtra) error {
			var saved state.PendingWordPress
			if a.saved != nil && a.saved.WordPress != nil {
				saved = *a.saved.WordPress
			}
			// A recorded admin name would turn the account back on, so an
			// env that declines the account keeps none of its details.
			core := a.getenv("MEOW_WP_CORE")
			keep := core == "" || installExtraYes(core)
			recorded := func(value string) string {
				if keep {
					return value
				}
				return ""
			}
			user := a.env("MEOW_WP_ADMIN_USER", recorded(saved.AdminUser))
			if core == "" && a.saved != nil && a.saved.WordPress != nil {
				core = yesNo(saved.Core)
			}
			if user != "" || installExtraYes(core) {
				extra.wordPressAdmin = &wp.AdminOptions{
					User:     user,
					Email:    a.env("MEOW_WP_ADMIN_EMAIL", recorded(saved.AdminEmail)),
					Title:    a.env("MEOW_WP_TITLE", recorded(saved.Title)),
					Password: a.getenv("MEOW_WP_ADMIN_PASSWORD"),
				}
			}
			return nil
		},
		record: func(extra preparedInstallExtra, app *state.PendingApp) {
			app.WordPress = &state.PendingWordPress{}
			if admin := extra.wordPressAdmin; admin != nil {
				*app.WordPress = state.PendingWordPress{Core: true, AdminUser: admin.User, AdminEmail: admin.Email, Title: admin.Title}
			}
		},
		install: func(ctx context.Context, run *extraRun, extra preparedInstallExtra) error {
			m := run.stack().WP()
			m.Admin = extra.wordPressAdmin
			m.SkipCoreInstall = m.Admin == nil
			_, err := m.Install(ctx, site.AddOptions{Domain: extra.siteDomain, PHP: run.phpVersion})
			return err
		},
	},
	"laravel": {
		answer: func(a installAnswers, _ *extraPrep, extra *preparedInstallExtra) error {
			saved := ""
			if a.saved != nil && a.saved.LaravelScheduler != nil {
				saved = yesNo(*a.saved.LaravelScheduler)
			}
			extra.laravelScheduler = installExtraYes(a.env("MEOW_LARAVEL_CRON", saved))
			return nil
		},
		record: func(extra preparedInstallExtra, app *state.PendingApp) {
			scheduler := extra.laravelScheduler
			app.LaravelScheduler = &scheduler
		},
		install: func(ctx context.Context, run *extraRun, extra preparedInstallExtra) error {
			m := run.stack().Laravel()
			m.Schedule = &extra.laravelScheduler
			_, err := m.New(ctx, site.AddOptions{Domain: extra.siteDomain, PHP: run.phpVersion})
			return err
		},
	},
	"panel": {
		answer: func(a installAnswers, p *extraPrep, extra *preparedInstallExtra) error {
			if p.checkPanelDNS.lookup == nil {
				p.checkPanelDNS.lookup = p.e.stack.Certbot().CheckDNS
			}
			opts, err := p.e.preparePanelWithDomainCheck(p.e.prompter, panel.InstallOptions{Domain: extra.siteDomain}, p.advancedPanel, func(domain string) error {
				_, err := stack.ValidateExtraDomain("panel", domain, p.domains)
				return err
			}, p.checkPanelDNS)
			if err != nil {
				return err
			}
			for i := range p.domains {
				if p.domains[i].Name == "panel" {
					p.domains[i].Domain = opts.Domain
					break
				}
			}
			extra.panel = &opts
			return nil
		},
		install: func(ctx context.Context, run *extraRun, extra preparedInstallExtra) error {
			manager := run.stack().Panel()
			if run.deferHandoff {
				manager.DeferAdminHandoff = func(handoff func() error) {
					run.result.handoffs = append(run.result.handoffs, handoff)
				}
			}
			manager.InstallActivity = func(detail string) {
				run.report(stack.InstallProgress{ID: run.event.ID, Name: run.event.Name, Detail: detail, State: stack.InstallRunning})
			}
			access, err := extra.panel.install(ctx, manager, run.e.ui)
			run.result.panels = append(run.result.panels, access)
			if err == nil && access.RetryHTTPS() != "" {
				run.report(stack.InstallProgress{ID: "extra:panel:https", Name: "Panel HTTPS pending", State: stack.InstallAttention})
			}
			return err
		},
	},
}

func yesNo(yes bool) string {
	if yes {
		return "y"
	}
	return "n"
}

func installExtraYes(value string) bool {
	return strings.HasPrefix(value, "y") || strings.HasPrefix(value, "Y")
}

// installAnswers is where an app's choices come from: the operator's own
// MEOW_* variables first, then what an earlier run recorded for the app.
type installAnswers struct {
	getenv func(string) string
	saved  *state.PendingApp
}

// env returns the variable key, or recorded when it is unset.
func (a installAnswers) env(key, recorded string) string {
	if v := a.getenv(key); v != "" {
		return v
	}
	return recorded
}

// extraPrep carries what preparing the plan shares between apps.
type extraPrep struct {
	e             *cliEnv
	domains       []stack.ExtraDomain
	advancedPanel bool
	checkPanelDNS panelDNSReview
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

func prepareExtraDomains(selected []string, saved map[string]string, p *ui.Prompter) ([]stack.ExtraDomain, error) {
	choices := make([]stack.ExtraDomain, 0, len(selected))
	for _, name := range selected {
		if !slices.Contains(stack.AllExtras, name) {
			return nil, stack.UnknownExtraError(name)
		}
		choice := stack.ExtraDomain{Name: name}
		if stack.ExtraHasDomain(name) {
			if p == nil {
				return nil, ui.ErrNoInput
			}
			upper := strings.ToUpper(name)
			validate := func(raw string) error {
				_, err := stack.ValidateExtraDomain(name, raw, choices)
				return err
			}
			raw, err := p.AskQuestion(ui.Question{
				Name:     upper + "_DOMAIN",
				Text:     stack.ExtraLabel(name) + " domain",
				Section:  name,
				Saved:    saved[name],
				Validate: validate,
			})
			if err != nil {
				return nil, err
			}
			if strings.TrimSpace(raw) == "" {
				return nil, fmt.Errorf("a domain is required for %s (set MEOW_%s_DOMAIN)", name, upper)
			}
			domain, err := stack.ValidateExtraDomain(name, raw, choices)
			if err != nil {
				return nil, fmt.Errorf("invalid %s domain: %w", name, err)
			}
			choice.Domain = domain
		}
		choices = append(choices, choice)
	}
	return choices, nil
}

// prepareInstallExtras gathers every selected app's choices. saved holds the
// records of an earlier run, which answer what the operator's variables do
// not.
func (e *cliEnv) prepareInstallExtras(selected []string, saved []state.PendingApp, dbEngine string, advancedPanel bool, checkPanelDNS panelDNSReview) (preparedInstallExtras, error) {
	if slices.Contains(selected, "wp") && (dbEngine == "" || dbEngine == "none") {
		return nil, errors.New("WordPress requires a MariaDB or MySQL database")
	}
	records := make(map[string]*state.PendingApp, len(saved))
	domains := make(map[string]string, len(saved))
	for i := range saved {
		records[saved[i].Name] = &saved[i]
		if saved[i].Domain != "" {
			domains[saved[i].Name] = saved[i].Domain
		}
	}
	choices, err := prepareExtraDomains(selected, domains, sectionInstallPrompt(e.prompter, installSectionExtras))
	if err != nil {
		return nil, err
	}

	prep := &extraPrep{e: e, domains: choices, advancedPanel: advancedPanel, checkPanelDNS: checkPanelDNS}
	var plan preparedInstallExtras
	for _, choice := range choices {
		extra := preparedInstallExtra{name: choice.Name, siteDomain: choice.Domain}
		if app := installApps[choice.Name]; app.answer != nil {
			if err := app.answer(installAnswers{getenv: e.getenv, saved: records[choice.Name]}, prep, &extra); err != nil {
				return nil, err
			}
		}
		if extra.panel != nil {
			extra.siteDomain = ""
		}
		plan = append(plan, extra)
	}
	return plan, nil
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
		if record := installApps[extra.name].record; record != nil {
			record(extra, &app)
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

// extraRun is what an app's install may use while the plan runs.
type extraRun struct {
	e            *cliEnv
	phpVersion   string
	report       func(stack.InstallProgress)
	event        stack.InstallProgress
	deferHandoff bool
	result       *installExtrasResult
}

func (r *extraRun) stack() *stack.Stack { return r.e.stack }

// install sets the app up through its installApps entry.
func (extra preparedInstallExtra) install(ctx context.Context, run *extraRun) error {
	app, ok := installApps[extra.name]
	if !ok || app.install == nil {
		return fmt.Errorf("unknown optional app %q", extra.name)
	}
	return app.install(ctx, run, extra)
}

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

		run := &extraRun{e: e, phpVersion: phpVersion, report: report, event: event, deferHandoff: deferHandoff, result: &result}
		err := extra.install(ctx, run)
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
