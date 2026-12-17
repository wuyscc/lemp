package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"meow/internal/core/stack"
	"meow/internal/core/ui"
)

const (
	installSectionPHP    = "php"
	installSectionPanel  = "panel"
	installSectionSystem = "system"
	installSectionExtras = "extras"
)

const installApprovalQuestion = "Apply this install plan?"

type installSystemDraft struct {
	nginxTrack      string
	dbEngine        string
	dbVersion       string
	tuneRole        string
	upgradePackages bool
}

type installDraft struct {
	editable bool
	profile  string
	edition  string
	mode     string
	system   installSystemDraft
	php      installPHPSelection
	extras   preparedInstallExtras
}

func (d installDraft) selectedExtras() []string {
	selected := make([]string, 0, len(d.extras))
	for _, extra := range d.extras {
		selected = append(selected, extra.name)
	}
	return selected
}

func (d installDraft) panelExtra() *preparedPanel {
	for _, extra := range d.extras {
		if extra.panel != nil {
			return extra.panel
		}
	}
	return nil
}

// buildInstallPlan constructs a preparedInstallPlan purely from draft without I/O.
func buildInstallPlan(draft installDraft) preparedInstallPlan {
	return preparedInstallPlan{
		editable:  draft.editable,
		mode:      draft.mode,
		phpNotice: draft.php.notice,
		core: stack.InstallPlan{
			UpgradePackages:     draft.system.upgradePackages,
			NginxTrack:          draft.system.nginxTrack,
			DBEngine:            draft.system.dbEngine,
			DBVersion:           draft.system.dbVersion,
			PHPVersions:         slices.Clone(draft.php.versions),
			AllowEOLPHPVersions: slices.Clone(draft.php.allowEOL),
			TuneRole:            draft.system.tuneRole,
		},
		extras: slices.Clone(draft.extras),
	}
}

type installSectionEditors struct {
	system func(context.Context, *installDraft) error
	php    func(context.Context, *installDraft) error
	extras func(context.Context, *installDraft) error
	panel  func(context.Context, *installDraft) error
}

// installReview retains the draft state until the operator applies the plan or
// chooses a section to edit.
type installReview struct {
	draft   installDraft
	editors installSectionEditors
	ask     func(ui.Question) (string, error)
	show    func(preparedInstallPlan)
	dns     installPanelDNS
	dry     bool
}

func (r *installReview) run(ctx context.Context) (preparedInstallPlan, error) {
	plan := r.dns.applyReview(buildInstallPlan(r.draft))
	for {
		if err := ctx.Err(); err != nil {
			return preparedInstallPlan{}, err
		}
		r.show(plan)
		decision, err := r.ask(r.reviewQuestion(plan))
		if err != nil {
			return preparedInstallPlan{}, err
		}
		if err := ctx.Err(); err != nil {
			return preparedInstallPlan{}, err
		}
		switch decision {
		case "apply":
			return plan, nil
		case "cancel":
			return preparedInstallPlan{}, ui.ErrPromptCancelled
		case "dns":
			plan = r.dns.refreshReview(ctx, plan)
			continue
		case installSectionPHP:
			if r.editors.php == nil {
				continue
			}
			if err := r.editors.php(ctx, &r.draft); err != nil {
				return preparedInstallPlan{}, err
			}
		case installSectionSystem:
			if r.editors.system == nil {
				continue
			}
			if err := r.editors.system(ctx, &r.draft); err != nil {
				return preparedInstallPlan{}, err
			}
		case installSectionExtras:
			if r.editors.extras == nil {
				continue
			}
			if err := r.editors.extras(ctx, &r.draft); err != nil {
				return preparedInstallPlan{}, err
			}
		case installSectionPanel:
			if r.editors.panel == nil {
				continue
			}
			if err := r.editors.panel(ctx, &r.draft); err != nil {
				return preparedInstallPlan{}, err
			}
			r.dns.reset()
		default:
			return preparedInstallPlan{}, fmt.Errorf("invalid review choice %q", decision)
		}
		plan = r.dns.applyReview(buildInstallPlan(r.draft))
	}
}

func (r *installReview) reviewQuestion(plan preparedInstallPlan) ui.Question {
	action, choice := "Install now", "cancel"
	if r.dry {
		action, choice = "Preview changes", "apply"
	}
	options := []ui.Option{{Value: "apply", Label: action}, {Value: "cancel", Label: "Cancel"}}
	for _, option := range []ui.Option{
		{Value: installSectionPHP, Label: "Edit PHP"},
		{Value: installSectionPanel, Label: "Edit panel settings"},
		{Value: installSectionSystem, Label: "Edit stack settings"},
		{Value: installSectionExtras, Label: "Edit optional apps"},
	} {
		if plan.mode == "simple" && option.Value != installSectionPanel {
			continue
		}
		if plan.editable && (option.Value != installSectionPanel || plan.extras.hasPanel()) {
			options = append(options, option)
		}
	}
	if r.dns.canRefresh(plan) {
		options = append(options, ui.Option{Value: "dns", Label: "Recheck DNS"})
	}
	return ui.Question{Text: installApprovalQuestion, Default: choice, Options: options}
}

func (e *cliEnv) reviewInstallPlan(upgrade bool) (preparedInstallPlan, error) {
	interactive := e.isTTY() && e.getenv("MEOW_YES") != "1"
	title := fmt.Sprintf("Set up this server on %s %s", e.stack.Info.ID, e.stack.Info.Version)
	keyboard := e.prompter.Keyboard
	e.prompter.Keyboard = false
	defer func() { e.prompter.Keyboard = keyboard }()
	if interactive && e.getenv("MEOW_INSTALL_CONFIRM") == "" {
		if e.dry {
			title += " (dry run)"
		}
		return e.installPlain(title, upgrade)
	}

	e.ui.Title(title)
	if e.dry {
		e.ui.Info("Dry-run mode: no changes will be made to the system")
	}
	plan, err := e.prepareInstall(interactive, upgrade)
	if err != nil {
		return preparedInstallPlan{}, err
	}
	plan.review(e.ui)
	if interactive && !e.dry {
		proceed, err := e.prompter.Confirm("INSTALL_CONFIRM", installApprovalQuestion)
		if err != nil {
			return preparedInstallPlan{}, err
		}
		if !proceed {
			return preparedInstallPlan{}, ui.ErrPromptCancelled
		}
	}
	return plan, nil
}

func (e *cliEnv) installPlain(title string, upgrade bool) (preparedInstallPlan, error) {
	ctx, stop := signal.NotifyContext(e.ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	env := *e
	env.ctx = ctx
	e.ui.Title(title)
	interruptible := e.prompter.Interruptible
	defer func() { e.prompter.Interruptible = interruptible }()
	e.prompter.Interruptible = true

	dns := installPanelDNS{lookup: env.stack.Certbot().CheckDNS}
	draft, err := env.prepareInstallDraft(ctx, true, upgrade, dns.review())
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
			return preparedInstallPlan{}, ui.ErrPromptCancelled
		}
		return preparedInstallPlan{}, err
	}

	review := installReview{
		draft:   draft,
		editors: env.installSectionEditors(upgrade, &dns),
		dry:     e.dry,
		dns:     dns,
		ask: func(q ui.Question) (string, error) {
			return e.prompter.Choose("", q.Text, q.Default, q.Options)
		},
		show: func(plan preparedInstallPlan) {
			var transcript bytes.Buffer
			plan.review(ui.New(ui.Options{Out: &transcript, Err: &transcript}))
			fmt.Fprintln(e.ui.Stdout(), strings.TrimRight(transcript.String(), "\n"))
			if !e.dry {
				fmt.Fprintln(e.ui.Stdout(), "\nServer setup starts after you choose Install now.")
			}
		},
	}
	plan, err := review.run(ctx)
	if errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
		return preparedInstallPlan{}, ui.ErrPromptCancelled
	}
	return plan, err
}

func (e *cliEnv) installSectionEditors(upgrade bool, dns *installPanelDNS) installSectionEditors {
	return installSectionEditors{
		system: func(ctx context.Context, draft *installDraft) error {
			return e.editSystemSection(ctx, draft, upgrade)
		},
		php: func(ctx context.Context, draft *installDraft) error {
			return e.editPHPSection(ctx, draft)
		},
		extras: func(ctx context.Context, draft *installDraft) error {
			return e.editExtrasSection(ctx, draft, dns.review())
		},
		panel: func(ctx context.Context, draft *installDraft) error {
			return e.editPanelSection(ctx, draft, dns.review())
		},
	}
}
