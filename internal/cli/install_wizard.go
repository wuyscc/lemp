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
	width, height, scroll int
	selection             ui.Selection
	input                 textinput.Model
	busy                  bool
}

func (e *cliEnv) installWizard(title string, upgrade bool) (preparedInstallPlan, error) {
	session := e.newInstallSession(upgrade)
	defer session.stop()
	model := &installWizard{session: session, title: title}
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
		if m.session.page.review != "" {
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
		m.session.page = msg
		m.busy, m.scroll = false, 0
		q := msg.question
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
		q := m.session.page.question
		if next := m.session.runReviewAction(key); next != nil {
			return m, m.load(next)
		}
		switch {
		case key == "enter":
			return m, m.accept()
		case m.session.page.review != "" && key == "pgup":
			m.pageReview(-1)
		case m.session.page.review != "" && key == "pgdown":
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
	if m.session.page.review != "" && m.measureFrame().reviewRows == 0 {
		return nil
	}
	q := m.session.page.question
	answer := m.selection.Values()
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
