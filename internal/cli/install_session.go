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
)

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
	ctx        context.Context
	prepare    func(context.Context, func(ui.Question) ([]string, error)) (preparedInstallPlan, error)
	dry        bool
	refreshDNS func(preparedPanel) preparedPanel
	attempt    installAttempt
	page       installPage
	saved      map[installQuestionKey][]string
	applied    bool
}

func (e *cliEnv) newInstallSession(upgrade bool) *installSession {
	return &installSession{
		ctx: e.ctx, dry: e.dry,
		refreshDNS: e.panelPreview,
		prepare: func(ctx context.Context, present func(ui.Question) ([]string, error)) (preparedInstallPlan, error) {
			env := *e
			env.ctx = ctx
			prompter := *e.prompter
			prompter.UI = ui.New(ui.Options{Out: io.Discard, Err: io.Discard})
			prompter.Present = present
			env.prompter = &prompter
			return env.prepareInstall(true, upgrade)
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
	prepare, dry := s.prepare, s.dry
	return func() installPage {
		go a.run(prepare, replay, dry, editing)
		return a.next()
	}
}

func (a installAttempt) run(prepare func(context.Context, func(ui.Question) ([]string, error)) (preparedInstallPlan, error), replay map[installQuestionKey][]string, dry, editing bool) {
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
			case <-a.ctx.Done():
				return nil, a.ctx.Err()
			}
		}
		delete(replay, key)
		path = append(path, installAnswer{key: key, section: q.Section, values: answer})
		return slices.Clone(answer), nil
	})
	if err != nil {
		publish(installPage{err: err})
		return
	}
	action := "Install"
	if dry {
		action = "Preview"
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
		{installSectionPHP, "p", "P edit PHP"},
		{installSectionPanel, "a", "A edit panel"},
		{installSectionSystem, "s", "S edit system"},
	} {
		if slices.ContainsFunc(s.page.path, func(answer installAnswer) bool { return answer.section == section.name }) {
			actions = append(actions, installReviewAction{key: section.key, label: section.label, run: func() func() installPage {
				return s.edit(section.name)
			}})
		}
	}
	if s.canRecheckDNS() {
		actions = append(actions, installReviewAction{key: "r", label: "R recheck DNS", run: s.recheckDNS})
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
	path := slices.Clone(s.page.path)
	path = slices.DeleteFunc(path, func(answer installAnswer) bool {
		return answer.section == section
	})
	return s.replay(path, true)
}

func (s *installSession) canRecheckDNS() bool {
	if s.refreshDNS == nil || s.page.plan == nil {
		return false
	}
	for _, panel := range s.page.plan.extras.panels {
		if panel.access.NeedsCertificate() {
			return true
		}
	}
	return false
}

func (s *installSession) recheckDNS() func() installPage {
	if !s.canRecheckDNS() {
		return nil
	}
	page := s.page
	plan := *page.plan
	refresh := s.refreshDNS
	return func() installPage {
		panels := make(map[string]preparedPanel, len(plan.extras.panels))
		for domain, panel := range plan.extras.panels {
			if panel.access.NeedsCertificate() {
				panel = refresh(panel)
			}
			panels[domain] = panel
		}
		plan.extras.panels = panels
		page.plan, page.review = &plan, renderInstallReview(plan)
		return page
	}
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
		q.Section = section
		return p.Present(q)
	}
	return &scoped
}
