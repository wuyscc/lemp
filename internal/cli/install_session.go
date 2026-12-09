package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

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

type installSections struct {
	php, system, extras, panel bool
	checkPanelDNS              panelDNSReview
}

type installAnswer struct {
	key     installQuestionKey
	section string
	values  []string
}

type installPage struct {
	question ui.Question
	key      installQuestionKey
	path     []installAnswer
	plan     *preparedInstallPlan
	review   string
	err      error
}

type installAttempt struct {
	ctx     context.Context
	cancel  context.CancelFunc
	pages   chan installPage
	replies chan []string
}

type installSession struct {
	ctx     context.Context
	prepare func(context.Context, func(ui.Question) ([]string, error), installSections) (preparedInstallPlan, error)
	dry     bool
	dns     *installPanelDNS
	attempt installAttempt
	page    installPage
	saved   map[installQuestionKey][]string
	applied bool
	edits   installSections
}

func (e *cliEnv) newInstallSession(upgrade bool) *installSession {
	dns := &installPanelDNS{refresh: e.panelPreview}
	return &installSession{
		ctx: e.ctx, dry: e.dry,
		dns: dns,
		prepare: func(ctx context.Context, present func(ui.Question) ([]string, error), edits installSections) (preparedInstallPlan, error) {
			env := *e
			env.ctx = ctx
			prompter := *e.prompter
			prompter.UI = ui.New(ui.Options{Out: io.Discard, Err: io.Discard})
			prompter.Present = present
			env.prompter = &prompter
			edits.checkPanelDNS = dns.lookupAttempt(env.stack.Certbot().CheckDNS)
			plan, err := env.prepareInstall(true, upgrade, edits)
			dns.applyReview(&plan)
			return plan, err
		},
	}
}

// restart re-runs the shared planner from the answers confirmed before the
// Back destination. Saved answers after that point are only offered as drafts.
func (s *installSession) restart(path []installAnswer) func() installPage {
	return s.replay(path, false)
}

func (s *installSession) replay(path []installAnswer, editing bool) func() installPage {
	s.stop()
	ctx, cancel := context.WithCancel(s.ctx)
	a := installAttempt{ctx: ctx, cancel: cancel, pages: make(chan installPage), replies: make(chan []string)}
	s.attempt = a
	replay := make(map[installQuestionKey][]string, len(path))
	for _, answer := range path {
		replay[answer.key] = answer.values
	}
	prepare, dry, edits := s.prepare, s.dry, s.edits
	return func() installPage {
		go a.run(prepare, replay, dry, editing, edits)
		return a.next()
	}
}

func (a installAttempt) run(prepare func(context.Context, func(ui.Question) ([]string, error), installSections) (preparedInstallPlan, error), replay map[installQuestionKey][]string, dry, editing bool, edits installSections) {
	var path []installAnswer
	occurrences := make(map[installQuestionKey]int)
	publish := func(page installPage) bool {
		page.path = slices.Clone(path)
		select {
		case a.pages <- page:
			return true
		case <-a.ctx.Done():
			return false
		}
	}
	plan, err := prepare(a.ctx, func(q ui.Question) ([]string, error) {
		if err := a.ctx.Err(); err != nil {
			return nil, err
		}
		key := installQuestionKey{name: q.Name, scope: q.Scope}
		occurrences[key]++
		key.occurrence = occurrences[key]
		if key.name == "" {
			return nil, fmt.Errorf("install question %q has no identity", q.Text)
		}
		answer := replay[key]
		if answer == nil || validateInstallAnswer(q, answer) != nil {
			if !editing {
				replay = nil
			}
			if !publish(installPage{question: q, key: key}) {
				return nil, a.ctx.Err()
			}
			select {
			case answer = <-a.replies:
				if q.OnSubmit != nil && a.ctx.Err() == nil {
					q.OnSubmit(answer)
				}
			case <-a.ctx.Done():
				return nil, a.ctx.Err()
			}
		}
		delete(replay, key)
		path = append(path, installAnswer{key: key, section: q.Section, values: answer})
		return slices.Clone(answer), nil
	}, edits)
	if err != nil {
		publish(installPage{err: err})
		return
	}
	action := "Install"
	if dry {
		action = "Preview changes"
	}
	publish(installPage{plan: &plan, review: renderInstallReview(plan), question: ui.Question{
		Text: "Apply this install plan?", Default: "cancel", Options: []ui.Option{
			{Value: "apply", Label: action}, {Value: "cancel", Label: "Cancel"},
		},
	}})
}

func (a installAttempt) next() installPage {
	select {
	case page := <-a.pages:
		return page
	case <-a.ctx.Done():
		return installPage{err: a.ctx.Err()}
	}
}

func (s *installSession) back() func() installPage {
	if len(s.page.path) == 1 && s.page.path[0].key.name == "INSTALL_PROFILE" {
		s.edits = installSections{}
	}
	return s.restart(s.page.path[:len(s.page.path)-1])
}

func renderInstallReview(plan preparedInstallPlan) string {
	var review bytes.Buffer
	plan.review(ui.New(ui.Options{Out: &review, Err: &review}))
	return strings.TrimSpace(review.String())
}

type installReviewAction struct {
	key, label string
	run        func() func() installPage
}

func (s *installSession) reviewActions() []installReviewAction {
	if s.page.plan == nil {
		return nil
	}
	var actions []installReviewAction
	for _, section := range []struct{ name, key, label string }{
		{installSectionPHP, "p", "Edit PHP"},
		{installSectionPanel, "a", "Edit panel settings"},
		{installSectionSystem, "s", "Edit stack settings"},
		{installSectionExtras, "o", "Edit optional apps"},
	} {
		available := slices.ContainsFunc(s.page.path, func(answer installAnswer) bool { return answer.section == section.name })
		if available || s.page.plan.editable && (section.name != installSectionPanel || s.page.plan.extras.hasPanel()) {
			actions = append(actions, installReviewAction{key: section.key, label: section.label, run: func() func() installPage {
				return s.edit(section.name)
			}})
		}
	}
	if s.dns != nil && s.dns.canRefresh(*s.page.plan) {
		actions = append(actions, installReviewAction{key: "r", label: "Recheck DNS", run: s.recheckDNS})
	}
	return actions
}

func (s *installSession) runReviewAction(key string) func() installPage {
	for _, action := range s.reviewActions() {
		if action.key == key {
			return action.run()
		}
	}
	return nil
}

func (s *installSession) edit(section string) func() installPage {
	switch section {
	case installSectionPHP:
		s.edits.php = true
	case installSectionSystem:
		s.edits.system = true
	case installSectionExtras:
		s.edits.extras = true
	case installSectionPanel:
		s.edits.panel = true
		if s.dns != nil {
			s.dns.reset()
		}
	}
	path := slices.Clone(s.page.path)
	path = slices.DeleteFunc(path, func(answer installAnswer) bool {
		return answer.section == section
	})
	return s.replay(path, true)
}

func (s *installSession) recheckDNS() func() installPage {
	page := s.page
	return func() installPage {
		plan := s.dns.refreshReview(*page.plan)
		page.plan, page.review = &plan, renderInstallReview(plan)
		return page
	}
}

func (s *installSession) showPage(page installPage) {
	s.page = page
	if page.plan == nil {
		return
	}
	s.page.question.Options = slices.Clone(page.question.Options)
	s.page.question.Options = slices.DeleteFunc(s.page.question.Options, func(o ui.Option) bool {
		return strings.HasPrefix(o.Value, "edit:")
	})
	for _, action := range s.reviewActions() {
		s.page.question.Options = append(s.page.question.Options, ui.Option{Value: "edit:" + action.key, Label: action.label})
	}
}

func (e *cliEnv) installPlain(title string, upgrade bool) (preparedInstallPlan, error) {
	e.ui.Title(title)
	session := e.newInstallSession(upgrade)
	defer session.stop()
	next := session.restart(nil)
	for next != nil {
		session.showPage(next())
		page := session.page
		if page.err != nil {
			return preparedInstallPlan{}, page.err
		}
		if page.plan != nil {
			fmt.Fprintln(e.ui.Stdout(), page.review)
		}
		q := page.question
		if !q.Multiple && !q.Secret {
			q.Default = session.defaults()[0]
		}
		for {
			var answer []string
			var value string
			var err error
			switch {
			case q.Secret:
				value, err = e.prompter.AskValidatedSecret(q.Name, q.Text, q.Validate)
			case q.Multiple:
				answer, err = e.prompter.MultiChooseNamed(q.Name, q.Text, q.Default, q.Options)
			case len(q.Options) != 0:
				value, err = e.prompter.Choose(q.Name, q.Text, q.Default, q.Options)
			default:
				value, err = e.prompter.AskQuestion(q)
			}
			if err != nil {
				return preparedInstallPlan{}, err
			}
			if !q.Multiple {
				answer = []string{value}
			}
			next, err = session.submit(answer)
			if err == nil {
				break
			}
			e.ui.Warn("%v", err)
		}
	}
	return session.result()
}

func (s *installSession) defaults() []string {
	q := s.page.question
	if saved := s.saved[s.page.key]; s.page.plan == nil && saved != nil && validateInstallAnswer(q, saved) == nil {
		return saved
	}
	return []string{q.Default}
}

// submit returns the operation that loads the next page. A valid review
// decision finishes the session and leaves no next page to load.
func (s *installSession) submit(values []string) (func() installPage, error) {
	q := s.page.question
	if err := validateInstallAnswer(q, values); err != nil {
		return nil, err
	}
	if s.page.plan != nil {
		if strings.HasPrefix(values[0], "edit:") {
			return s.runReviewAction(strings.TrimPrefix(values[0], "edit:")), nil
		}
		s.applied = values[0] == "apply"
		return nil, nil
	}
	if !q.Secret && s.saved == nil {
		s.saved = make(map[installQuestionKey][]string)
	}
	values = slices.Clone(values)
	if !q.Secret {
		s.saved[s.page.key] = values
	}
	a := s.attempt
	return func() installPage {
		select {
		case a.replies <- values:
			return a.next()
		case <-a.ctx.Done():
			return installPage{err: a.ctx.Err()}
		}
	}, nil
}

func (s *installSession) result() (preparedInstallPlan, error) {
	if s.page.err != nil {
		return preparedInstallPlan{}, s.page.err
	}
	if !s.applied {
		return preparedInstallPlan{}, ui.ErrPromptCancelled
	}
	return *s.page.plan, nil
}

func (s *installSession) stop() {
	if s.attempt.cancel != nil {
		s.attempt.cancel()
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
