package cli

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type installWizardFrame struct {
	lines      []string
	reviewRows int
	reviewEnd  int
}

func (m *installWizard) contentWidth() int {
	if m.width <= 0 {
		return 76
	}
	margin := 0
	if m.width >= 36 {
		margin = 4
	}
	return min(76, max(1, m.width-margin))
}

func (m *installWizard) measureFrame() installWizardFrame {
	width, height := m.contentWidth(), m.height
	if height <= 0 {
		height = 24
	}
	wrap := func(text string) []string {
		if text == "" {
			return nil
		}
		return strings.Split(ansi.Hardwrap(ansi.Wrap(ansi.Strip(text), width, ""), width, false), "\n")
	}

	page := m.session.page
	question := page.question
	title := wrap(m.title)
	help := wizardHintLines(strings.Split(m.wizardHelp(), "  ·  "), width)
	if len(help) >= height {
		help = nil
	}
	rows := height - len(help)
	var frame installWizardFrame
	if m.busy || page.err != nil {
		message := "Preparing setup…"
		if !m.busy {
			message = page.err.Error()
		}
		body := wrap(message)
		if len(body)+len(title)+1 <= rows {
			frame.lines = append(title, "")
		}
		frame.lines = append(frame.lines, firstWizardLines(body, rows-len(frame.lines))...)
		frame.lines = append(frame.lines, help...)
		return frame
	}

	prompt := wrap(question.Text)
	minimumBody := 1
	if page.review != "" {
		minimumBody = 2
	}
	if len(prompt)+minimumBody > rows && len(help) > 1 {
		help = []string{ansi.Truncate("Esc cancel", width, "")}
		rows = height - len(help)
	}
	if rows < minimumBody && len(help) > 0 {
		rows, help = height, nil
	}
	if rows < minimumBody {
		frame.lines = firstWizardLines(wrap("Resize to review"), rows)
		return frame
	}
	prompt = firstWizardLines(prompt, rows-minimumBody)
	rows -= len(prompt)

	var controls []string
	cursor := m.selection.Cursor()
	if len(question.Options) == 0 {
		controls = []string{ansi.Truncate(m.input.View(), width, "")}
	} else {
		for i, option := range question.Options {
			pointer, checked := "  ", ""
			if i == cursor {
				pointer = "> "
			}
			if question.Multiple {
				checked = "[ ] "
				if m.selection.Checked(i) {
					checked = "[x] "
				}
			}
			controls = append(controls, ansi.Truncate(pointer+checked+ansi.Strip(option.Label), width, ""))
		}
	}
	cursor = min(max(0, cursor), len(controls)-1)
	var validation []string
	if m.validation != nil {
		validation = firstWizardLines(wrap(m.validation.Error()), rows-minimumBody)
		rows -= len(validation)
	}

	review := wrap(page.review)
	var actions []string
	if len(review) > 0 {
		var labels []string
		for _, action := range m.session.reviewActions() {
			labels = append(labels, action.label)
		}
		actions = wizardHintLines(labels, width)
	}
	minimum := min(len(controls), 2)
	if len(review) != 0 {
		minimum++
	}
	if len(title)+1+minimum <= rows {
		frame.lines = append(title, "")
		rows -= len(title) + 1
	}
	if len(actions)+minimum <= rows {
		frame.lines = append(frame.lines, actions...)
		rows -= len(actions)
	}
	if len(review) > 0 && rows > 1 {
		frame.reviewRows = min(len(review), max(1, rows-len(controls)))
		frame.reviewEnd = len(review) - frame.reviewRows
		start := min(max(0, m.scroll), frame.reviewEnd)
		frame.lines = append(frame.lines, review[start:start+frame.reviewRows]...)
		rows -= frame.reviewRows
	}
	visible := min(rows, len(controls))
	start := max(0, cursor-visible+1)
	frame.lines = append(frame.lines, prompt...)
	frame.lines = append(frame.lines, controls[start:start+visible]...)
	frame.lines = append(frame.lines, validation...)
	frame.lines = append(frame.lines, help...)
	return frame
}

// Keep an action key with its label when wrapping hints.
func wizardHintLines(hints []string, width int) []string {
	const separator = "  ·  "
	var lines []string
	for _, hint := range hints {
		hint = ansi.Truncate(hint, width, "")
		if len(lines) > 0 {
			last := len(lines) - 1
			joined := lines[last] + separator + hint
			if ansi.StringWidth(joined) <= width {
				lines[last] = joined
				continue
			}
		}
		lines = append(lines, hint)
	}
	return lines
}

func firstWizardLines(lines []string, count int) []string {
	return lines[:min(len(lines), max(0, count))]
}

func (m *installWizard) wizardHelp() string {
	help := "Esc cancel"
	if len(m.session.page.path) > 0 && !m.busy {
		help = "Ctrl+B back  ·  " + help
	}
	if m.busy || m.session.page.err != nil {
		return help
	}
	question := m.session.page.question
	help = "Enter continue  ·  " + help
	if len(question.Options) != 0 {
		help = "↑↓ move  ·  " + help
	}
	if question.Multiple {
		help = "Space toggle  ·  " + help
	}
	if m.session.page.review != "" {
		help = "PgUp/PgDn review  ·  " + help
	}
	return help
}

func centerInstallView(body string, width, height int) string {
	lines := strings.Split(body, "\n")
	longest := 0
	for _, line := range lines {
		longest = max(longest, ansi.StringWidth(line))
	}
	pad := strings.Repeat(" ", max(0, (width-longest)/2))
	for i := range lines {
		if lines[i] != "" {
			lines[i] = pad + lines[i]
		}
	}
	return strings.Repeat("\n", max(0, (height-len(lines))/2)) + strings.Join(lines, "\n")
}
