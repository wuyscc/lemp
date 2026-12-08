package cli

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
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
	session                       *installSession
	validation                    error
	title                         string
	cursor, width, height, scroll int
	selected                      map[string]bool
	input                         textinput.Model
	busy                          bool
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
		m.width, m.height = msg.Width, msg.Height
		m.input.SetWidth(max(1, msg.Width-4))
	case installPage:
		m.validation = nil
		m.session.page = msg
		m.busy, m.cursor, m.scroll = false, 0, 0
		m.selected = make(map[string]bool)
		q := msg.question
		defaults := m.session.defaults()
		for index, option := range q.Options {
			if slices.Contains(defaults, option.Value) {
				m.selected[option.Value] = true
			}
			if option.Value == defaults[0] {
				m.cursor = index
			}
		}
		if q.Multiple && len(m.selected) == 0 {
			m.selected[q.Options[m.cursor].Value] = true
		}
		if len(q.Options) == 0 && msg.err == nil {
			m.input = textinput.New()
			m.input.Prompt = "> "
			if q.Secret {
				m.input.EchoMode = textinput.EchoPassword
			}
			m.input.SetWidth(max(1, m.width-4))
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
			m.scroll -= m.reviewHeight()
		case m.session.page.review != "" && key == "pgdown":
			m.scroll += m.reviewHeight()
		case len(q.Options) == 0:
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		case key == "up":
			m.cursor = (m.cursor + len(q.Options) - 1) % len(q.Options)
		case key == "down":
			m.cursor = (m.cursor + 1) % len(q.Options)
		case key == "space" && q.Multiple:
			value := q.Options[m.cursor].Value
			m.selected[value] = !m.selected[value]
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
	q := m.session.page.question
	var answer []string
	switch {
	case len(q.Options) == 0:
		answer = []string{strings.TrimSpace(m.input.Value())}
	case q.Multiple:
		for _, option := range q.Options {
			if m.selected[option.Value] {
				answer = append(answer, option.Value)
			}
		}
		if len(answer) == 0 {
			return nil
		}
	default:
		answer = []string{q.Options[m.cursor].Value}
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

func (m *installWizard) reviewHeight() int { return max(1, m.height-11) }

func (m *installWizard) View() tea.View {
	width := max(1, m.width)
	wrap := func(value string) string { return ansi.Wrap(ansi.Strip(value), width, "") }
	var out strings.Builder
	fmt.Fprintln(&out, wrap(m.title))
	fmt.Fprintln(&out)
	switch {
	case m.busy:
		fmt.Fprintln(&out, "Preparing setup…")
	case m.session.page.err != nil:
		fmt.Fprintln(&out, wrap(m.session.page.err.Error()))
	default:
		q := m.session.page.question
		if m.session.page.review != "" {
			var actions []string
			for _, action := range m.session.reviewActions() {
				actions = append(actions, action.label)
			}
			if len(actions) > 0 {
				fmt.Fprintln(&out, wrap(strings.Join(actions, "  ·  ")))
			}
			lines := strings.Split(wrap(m.session.page.review), "\n")
			height := m.reviewHeight()
			start := min(max(0, m.scroll), max(0, len(lines)-height))
			fmt.Fprintln(&out, strings.Join(lines[start:min(len(lines), start+height)], "\n"))
			if len(lines) > height {
				fmt.Fprintln(&out, "PgUp/PgDn scroll review")
			}
		}
		fmt.Fprintln(&out, wrap(q.Text))
		if len(q.Options) == 0 {
			fmt.Fprintln(&out, m.input.View())
			if m.validation != nil {
				fmt.Fprintln(&out, wrap(m.validation.Error()))
			}
		} else {
			visible := min(len(q.Options), max(2, m.height-8))
			start := max(0, m.cursor-visible+1)
			for i := start; i < min(len(q.Options), start+visible); i++ {
				pointer, checked := "  ", ""
				if i == m.cursor {
					pointer = "> "
				}
				if q.Multiple {
					checked = "[ ] "
					if m.selected[q.Options[i].Value] {
						checked = "[x] "
					}
				}
				fmt.Fprintln(&out, ansi.Truncate(pointer+checked+ansi.Strip(q.Options[i].Label), width, ""))
			}
		}
	}
	help := "Esc cancel"
	if len(m.session.page.path) > 0 && !m.busy {
		help = "Ctrl+B back  ·  " + help
	}
	if !m.busy && m.session.page.err == nil {
		help = "Enter continue  ·  " + help
		if len(m.session.page.question.Options) != 0 {
			help = "↑↓ move  ·  " + help
		}
		if m.session.page.question.Multiple {
			help = "Space toggle  ·  " + help
		}
	}
	fmt.Fprint(&out, wrap(help))
	return tea.NewView(out.String())
}
