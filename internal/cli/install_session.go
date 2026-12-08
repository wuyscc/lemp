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

type installAnswer struct {
	key    installQuestionKey
	values []string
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
	prepare func(context.Context, func(ui.Question) ([]string, error)) (preparedInstallPlan, error)
	dry     bool
	attempt installAttempt
	page    installPage
	saved   map[installQuestionKey][]string
	applied bool
}

func (e *cliEnv) newInstallSession(upgrade bool) *installSession {
	return &installSession{
		ctx: e.ctx, dry: e.dry,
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
		go a.run(prepare, replay, dry)
		return a.next()
	}
}

func (a installAttempt) run(prepare func(context.Context, func(ui.Question) ([]string, error)) (preparedInstallPlan, error), replay map[installQuestionKey][]string, dry bool) {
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
			replay = nil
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
		path = append(path, installAnswer{key: key, values: answer})
		return slices.Clone(answer), nil
	})
	if err != nil {
		publish(installPage{err: err})
		return
	}
	var review bytes.Buffer
	plan.review(ui.New(ui.Options{Out: &review, Err: &review}))
	action := "Install"
	if dry {
		action = "Preview"
	}
	publish(installPage{plan: &plan, review: strings.TrimSpace(review.String()), question: ui.Question{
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
	if s.saved == nil {
		s.saved = make(map[installQuestionKey][]string)
	}
	values = slices.Clone(values)
	s.saved[s.page.key] = values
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
