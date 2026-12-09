package cli

import (
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"

	"meow/internal/core/ui"
)

func (e *cliEnv) canRunInstallWizard() bool {
	return e.hasInstallTerminal() && e.getenv("TERM") != "dumb"
}

func (e *cliEnv) hasInstallTerminal() bool {
	input, inputOK := e.in.(interface{ Fd() uintptr })
	output, outputOK := e.out.(interface{ Fd() uintptr })
	return inputOK && outputOK && term.IsTerminal(input.Fd()) &&
		term.IsTerminal(output.Fd())
}

type installWizard struct {
	session               *installSession
	validation            error
	title                 string
	accent, reset         string
	width, height, scroll int
	selection             ui.Selection
	input                 textinput.Model
	busy                  bool
	changingSettings      bool
}

func (e *cliEnv) installWizard(title string, upgrade bool) (preparedInstallPlan, error) {
	session := e.newInstallSession(upgrade)
	defer session.stop()
	_, _, accent, reset := e.ui.Styles()
	model := &installWizard{session: session, title: title, accent: accent, reset: reset}
	_, err := tea.NewProgram(model, tea.WithInput(e.in), tea.WithOutput(e.out), tea.WithContext(e.ctx)).Run()
	if err != nil {
		return preparedInstallPlan{}, err
	}
	return session.result()
}

func (m *installWizard) Init() tea.Cmd { return m.load(m.session.restart(nil)) }

func (m *installWizard) load(next func() installPage) tea.Cmd {
	m.busy = true
	return func() tea.Msg { return next() }
}

func (m *installWizard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		stickToReviewEnd := false
		if m.showingReview() {
			end := m.measureFrame().reviewEnd
			stickToReviewEnd = end > 0 && m.scroll >= end
		}
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(max(1, m.contentWidth()-2))
		if stickToReviewEnd {
			m.scroll = m.measureFrame().reviewEnd
		}
	case installPage:
		m.validation = nil
		m.session.showPage(msg)
		m.busy, m.scroll, m.changingSettings = false, 0, false
		q := m.question()
		defaults := m.session.defaults()
		m.selection = ui.NewSelection(q.Options, defaults, q.Multiple)
		if len(q.Options) == 0 && msg.err == nil {
			m.input = textinput.New()
			m.input.Prompt = "> "
			if q.Secret {
				m.input.EchoMode = textinput.EchoPassword
			}
			m.input.SetWidth(max(1, m.contentWidth()-2))
			m.input.SetValue(defaults[0])
			return m, m.input.Focus()
		}
	case tea.KeyPressMsg:
		key := msg.Keystroke()
		if key == "esc" && m.changingSettings && !m.busy {
			m.returnToReview()
			return m, nil
		}
		if key == "esc" || key == "ctrl+c" {
			return m, tea.Quit
		}
		if m.busy {
			return m, nil
		}
		if key == "ctrl+b" && len(m.session.page.path) > 0 {
			return m, m.load(m.session.back())
		}
		if m.session.page.err != nil {
			return m, nil
		}
		q := m.question()
		if next := m.session.runReviewAction(key); next != nil {
			return m, m.load(next)
		}
		switch {
		case key == "enter":
			return m, m.accept()
		case m.showingReview() && key == "pgup":
			m.pageReview(-1)
		case m.showingReview() && key == "pgdown":
			m.pageReview(1)
		case len(q.Options) == 0:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		case key == "up":
			m.selection.Move(-1)
		case key == "down":
			m.selection.Move(1)
		case key == "space" && q.Multiple:
			m.selection.Toggle()
		}
	default:
		if !m.busy && len(m.session.page.question.Options) == 0 && m.session.page.err == nil {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
	}
	return m, nil
}

func (m *installWizard) accept() tea.Cmd {
	if m.showingReview() && m.measureFrame().reviewRows == 0 {
		return nil
	}
	q := m.question()
	answer := m.selection.Values()
	if len(answer) == 1 {
		switch answer[0] {
		case "settings":
			m.changingSettings = true
			m.selection = ui.NewSelection(m.question().Options, []string{"back-review"}, false)
			return nil
		case "back-review":
			m.returnToReview()
			return nil
		}
	}
	if len(q.Options) == 0 {
		answer = []string{strings.TrimSpace(m.input.Value())}
	}
	next, err := m.session.submit(answer)
	m.validation = err
	if err != nil {
		return nil
	}
	if next == nil {
		return tea.Quit
	}
	return m.load(next)
}

func (m *installWizard) showingReview() bool {
	return m.session.page.review != "" && !m.changingSettings
}

func (m *installWizard) question() ui.Question {
	q := m.session.page.question
	if m.session.page.plan == nil {
		return q
	}
	actions := m.session.reviewActions()
	if m.changingSettings {
		options := []ui.Option{{Value: "back-review", Label: "Back to review"}}
		for _, action := range actions {
			options = append(options, ui.Option{
				Value: "edit:" + action.key,
				Label: strings.ToUpper(action.key) + "  " + action.label,
			})
		}
		return ui.Question{Text: "Change settings", Options: options, Default: "back-review"}
	}
	var options []ui.Option
	for _, option := range q.Options {
		if option.Value == "apply" || option.Value == "cancel" {
			options = append(options, option)
		}
	}
	if len(actions) != 0 {
		options = append(options, ui.Option{Value: "settings", Label: "Change settings"})
	}
	q.Options = options
	return q
}

func (m *installWizard) returnToReview() {
	m.changingSettings = false
	m.selection = ui.NewSelection(m.question().Options, []string{"cancel"}, false)
}

func (m *installWizard) View() tea.View {
	frame := m.measureFrame()
	view := tea.NewView(centerInstallView(strings.Join(frame.lines, "\n"), m.width, m.height))
	view.AltScreen = true
	return view
}

func (m *installWizard) pageReview(direction int) {
	frame := m.measureFrame()
	m.scroll = min(max(0, m.scroll), frame.reviewEnd)
	m.scroll = min(max(0, m.scroll+direction*frame.reviewRows), frame.reviewEnd)
}
