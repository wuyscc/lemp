package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/ui"
)

type installQuestionKey struct {
	name, scope string
	occurrence  int
}

const (
	installSectionPHP    = "php"
	installSectionPanel  = "panel"
	installSectionSystem = "system"
	installSectionExtras = "extras"
)

const installApprovalQuestion = "Apply this install plan?"

type installSections struct {
	php, system, extras, panel bool
	checkPanelDNS              panelDNSReview
}

type installAnswer struct {
	section string
	values  []string
}

// installReview gives the planner synchronous answers and retains the confirmed
// plan until the operator applies it or chooses a section to revisit. ask returns
// one validated terminal answer or an error.
type installReview struct {
	prepare func(func(ui.Question) ([]string, error), installSections) (preparedInstallPlan, error)
	ask     func(ui.Question) ([]string, error)
	show    func(preparedInstallPlan)
	dns     installPanelDNS
	dry     bool
}

func (r *installReview) run(ctx context.Context) (preparedInstallPlan, error) {
	var edits installSections
	answers := map[installQuestionKey]installAnswer{}
	drafts := map[installQuestionKey][]string{}
	for {
		if err := ctx.Err(); err != nil {
			return preparedInstallPlan{}, err
		}
		plan, confirmed, err := r.prepareWithAnswers(ctx, edits, answers, drafts)
		if err != nil {
			return preparedInstallPlan{}, err
		}
		answers = confirmed
		for {
			if err := ctx.Err(); err != nil {
				return preparedInstallPlan{}, err
			}
			r.show(plan)
			decision, err := r.ask(r.reviewQuestion(plan, answers))
			if err != nil {
				return preparedInstallPlan{}, err
			}
			if err := ctx.Err(); err != nil {
				return preparedInstallPlan{}, err
			}
			switch decision[0] {
			case "apply":
				return plan, nil
			case "cancel":
				return preparedInstallPlan{}, ui.ErrPromptCancelled
			case "dns":
				plan = r.dns.refreshReview(plan)
				continue
			case installSectionPHP:
				edits.php = true
			case installSectionSystem:
				edits.system = true
			case installSectionExtras:
				edits.extras = true
			case installSectionPanel:
				edits.panel = true
				r.dns.reset()
			}
			for key, answer := range answers {
				if answer.section == decision[0] {
					delete(answers, key)
				}
			}
			break
		}
	}
}

// Only answers that still fit the same question and scope are replayed.
// A section edit can still offer its previously confirmed non-secret answers as defaults.
func (r *installReview) prepareWithAnswers(ctx context.Context, edits installSections, previous map[installQuestionKey]installAnswer, drafts map[installQuestionKey][]string) (preparedInstallPlan, map[installQuestionKey]installAnswer, error) {
	confirmed := map[installQuestionKey]installAnswer{}
	occurrences := map[installQuestionKey]int{}
	if r.dns.lookup != nil {
		edits.checkPanelDNS = r.dns.lookupAttempt()
	}
	plan, err := r.prepare(func(q ui.Question) ([]string, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if q.Name == "" {
			return nil, fmt.Errorf("install question %q has no identity", q.Text)
		}
		key := installQuestionKey{name: q.Name, scope: q.Scope}
		occurrences[key]++
		key.occurrence = occurrences[key]
		answer := previous[key].values
		if validateInstallAnswer(q, answer) != nil {
			if draft := drafts[key]; !q.Secret && len(draft) > 0 {
				if q.Multiple {
					q.Selected = slices.DeleteFunc(slices.Clone(draft), func(value string) bool {
						return validateInstallAnswer(q, []string{value}) != nil
					})
				} else if validateInstallAnswer(q, draft) == nil {
					q.Default = draft[0]
				}
			}
			var err error
			answer, err = r.ask(q)
			if err != nil {
				return nil, err
			}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if q.OnSubmit != nil {
				q.OnSubmit(answer)
			}
			if !q.Secret {
				drafts[key] = slices.Clone(answer)
			}
		}
		confirmed[key] = installAnswer{section: q.Section, values: slices.Clone(answer)}
		return slices.Clone(answer), nil
	}, edits)
	if err == nil {
		r.dns.applyReview(&plan)
	}
	return plan, confirmed, err
}

func (r *installReview) reviewQuestion(plan preparedInstallPlan, answers map[installQuestionKey]installAnswer) ui.Question {
	action := "Install now"
	if r.dry {
		action = "Preview changes"
	}
	options := []ui.Option{{Value: "apply", Label: action}, {Value: "cancel", Label: "Cancel"}}
	for _, option := range []ui.Option{
		{Value: installSectionPHP, Label: "Edit PHP"},
		{Value: installSectionPanel, Label: "Edit panel settings"},
		{Value: installSectionSystem, Label: "Edit stack settings"},
		{Value: installSectionExtras, Label: "Edit optional apps"},
	} {
		available := plan.editable && (option.Value != installSectionPanel || plan.extras.hasPanel())
		for _, answer := range answers {
			if answer.section == option.Value {
				available = true
				break
			}
		}
		if available {
			options = append(options, option)
		}
	}
	if r.dns.canRefresh(plan) {
		options = append(options, ui.Option{Value: "dns", Label: "Recheck DNS"})
	}
	return ui.Question{Text: installApprovalQuestion, Default: "apply", Options: options}
}

// installPanelDNS holds read-only observations for one installer session, so
// replaying the planner cannot skip answers when DNS changes halfway through.
// A deliberate review refresh supplies the display observation separately.
type installPanelDNS struct {
	lookup   panelDNSLookup
	observed map[string][]certbot.DNSPreflight
	reviewed map[string]certbot.DNSPreflight
	refresh  func(preparedPanel) preparedPanel
}

func (d *installPanelDNS) lookupAttempt() panelDNSReview {
	visits := map[string]int{}
	lookup := func(ctx context.Context, domain string) certbot.DNSPreflight {
		i := visits[domain]
		visits[domain]++
		if i < len(d.observed[domain]) {
			result := d.observed[domain][i]
			return result
		}
		result := d.lookup(ctx, domain)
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
	if d.reviewed == nil {
		d.reviewed = make(map[string]certbot.DNSPreflight)
	}
	d.reviewed[p.Domain] = *p.dns
}

func (d *installPanelDNS) applyReview(plan *preparedInstallPlan) {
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
	d.observed, d.reviewed = nil, nil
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
	plan, err := e.prepareInstall(interactive, upgrade, installSections{})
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
	review := installReview{
		dry: e.dry,
		dns: installPanelDNS{lookup: env.stack.Certbot().CheckDNS, refresh: env.panelPreview},
		ask: func(q ui.Question) ([]string, error) {
			return askInstallQuestion(e.prompter, q)
		},
		show: func(plan preparedInstallPlan) {
			var transcript bytes.Buffer
			plan.review(ui.New(ui.Options{Out: &transcript, Err: &transcript}))
			fmt.Fprintln(e.ui.Stdout(), strings.TrimRight(transcript.String(), "\n"))
			if !e.dry {
				fmt.Fprintln(e.ui.Stdout(), "\nNothing on this server has changed yet.")
			}
		},
		prepare: func(present func(ui.Question) ([]string, error), edits installSections) (preparedInstallPlan, error) {
			prompter := *e.prompter
			prompter.UI = ui.New(ui.Options{Out: io.Discard, Err: io.Discard})
			prompter.Present = present
			env.prompter = &prompter
			return env.prepareInstall(true, upgrade, edits)
		},
	}
	plan, err := review.run(ctx)
	if errors.Is(ctx.Err(), context.Canceled) && errors.Is(err, context.Canceled) {
		return preparedInstallPlan{}, ui.ErrPromptCancelled
	}
	return plan, err
}

func askInstallQuestion(p *ui.Prompter, q ui.Question) ([]string, error) {
	for {
		var (
			values []string
			value  string
			err    error
		)
		switch {
		case q.Secret:
			value, err = p.AskValidatedSecret(q.Name, q.Text, q.Validate)
		case q.Multiple:
			values, err = p.AskMultiple(q)
		case len(q.Options) != 0:
			value, err = p.Choose(q.Name, q.Text, q.Default, q.Options)
		default:
			value, err = p.AskQuestion(q)
		}
		if err != nil {
			return nil, err
		}
		if !q.Multiple {
			values = []string{value}
		}
		if err := validateInstallAnswer(q, values); err != nil {
			p.UI.Warn("%v", err)
			continue
		}
		return values, nil
	}
}

func validateInstallAnswer(q ui.Question, values []string) error {
	if len(values) == 0 || (!q.Multiple && len(values) != 1) {
		return errors.New("select at least one option")
	}
	for _, value := range values {
		if len(q.Options) > 0 && !slices.ContainsFunc(q.Options, func(o ui.Option) bool { return o.Value == value }) {
			return fmt.Errorf("%q is no longer available", value)
		}
		if q.Validate != nil {
			if err := q.Validate(value); err != nil {
				return err
			}
		}
	}
	return nil
}

// scopedInstallPrompt associates a dependent answer with the upstream choice
// that determines its meaning. Plain prompts keep their original input buffer.
func scopedInstallPrompt(p *ui.Prompter, scope string) *ui.Prompter {
	if p.Present == nil {
		return p
	}
	scoped := *p
	scoped.Present = func(q ui.Question) ([]string, error) {
		q.Scope = scope
		return p.Present(q)
	}
	return &scoped
}

func sectionInstallPrompt(p *ui.Prompter, section string) *ui.Prompter {
	if p.Present == nil {
		return p
	}
	scoped := *p
	scoped.Present = func(q ui.Question) ([]string, error) {
		if section != installSectionExtras || q.Section != installSectionPanel {
			q.Section = section
		}
		return p.Present(q)
	}
	return &scoped
}
