package cli

import (
	"fmt"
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
	if m.showingReview() && !m.busy && m.session.page.err == nil {
		return m.measureReview(width, height)
	}
	wrap := func(text string) []string { return wrapInstallText(text, width) }

	page := m.session.page
	question := m.question()
	title := wrap(m.title)
	help := wizardHintLines(strings.Split(m.wizardHelp(), "  ·  "), width)
	if len(help) >= height {
		help = nil
	}
	rows := height - len(help)
	var frame installWizardFrame
	if m.busy || page.err != nil {
		message := "Checking available choices…"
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
	const minimumBody = 1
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
	focusStart, focusEnd := 0, 1
	cursor := m.selection.Cursor()
	if len(question.Options) == 0 {
		controls = []string{ansi.Truncate(m.input.View(), width, "")}
	} else {
		for i, option := range question.Options {
			prefix := "  "
			if i == cursor {
				prefix = "> "
			}
			if question.Multiple {
				if m.selection.Checked(i) {
					prefix += "[x] "
				} else {
					prefix += "[ ] "
				}
			}
			indent := strings.Repeat(" ", len(prefix))
			labelWidth := max(1, width-len(prefix))
			label := ansi.Hardwrap(ansi.Wrap(ansi.Strip(option.Label), labelWidth, ""), labelWidth, false)
			start := len(controls)
			for j, line := range strings.Split(label, "\n") {
				pad := indent
				if j == 0 {
					pad = prefix
				}
				line = ansi.Truncate(pad+line, width, "")
				if i == cursor {
					line = m.accent + line + m.reset
				}
				controls = append(controls, line)
			}
			if i == cursor {
				focusStart, focusEnd = start, len(controls)
			}
		}
	}
	var validation []string
	if m.validation != nil {
		validation = firstWizardLines(wrap(m.validation.Error()), rows-minimumBody)
		rows -= len(validation)
	}

	minimum := min(len(controls), 2)
	if len(title)+1+minimum <= rows {
		frame.lines = append(title, "")
		rows -= len(title) + 1
	}
	visible := min(rows, len(controls))
	start := max(0, focusEnd-visible)
	if start > focusStart {
		start = focusStart
	}
	start = min(start, len(controls)-visible)
	frame.lines = append(frame.lines, prompt...)
	frame.lines = append(frame.lines, controls[start:start+visible]...)
	frame.lines = append(frame.lines, validation...)
	frame.lines = append(frame.lines, help...)
	return frame
}

func (m *installWizard) measureReview(width, height int) installWizardFrame {
	if height < 2 {
		return installWizardFrame{lines: firstWizardLines(wrapInstallText("Resize to review", width), height)}
	}

	q := m.question()
	var controls []string
	cursor := m.selection.Cursor()
	for i, option := range q.Options {
		control := "  " + option.Label
		if i == cursor {
			control = m.accent + "> " + option.Label + m.reset
		}
		controls = append(controls, ansi.Truncate(control, width, ""))
	}
	// Keep the decisions in the same place as the detail pane scrolls.
	var footer []string
	if len(controls) >= 2 {
		pair := strings.Join(controls[:2], "  ")
		if ansi.StringWidth(pair) <= width {
			footer = []string{pair}
		} else {
			footer = append(footer, controls[:2]...)
		}
		footer = append(footer, controls[2:]...)
	}
	if len(footer) >= height {
		footer = []string{controls[cursor]}
	}

	review := m.session.page.review
	if width <= 44 || height <= 14 {
		if overview := compactInstallReview(m.session.page.plan); overview != "" {
			review = overview + "\n\nDetails\n" + review
		}
	}
	body := wrapInstallText(review, width)
	room := height - len(footer)
	var frame installWizardFrame
	if room >= 4 {
		frame.lines = append(frame.lines, ansi.Truncate("Review installation", width, ""))
		room--
	}
	var hint string
	if len(body) > room && room >= 3 {
		hint = ansi.Truncate("Up/Down  Enter  PgUp/PgDn details", width, "")
		room--
	}
	start := min(max(0, m.scroll), max(0, len(body)-room))
	frame.reviewRows = min(room, len(body))
	frame.reviewEnd = max(0, len(body)-frame.reviewRows)
	frame.lines = append(frame.lines, body[start:start+frame.reviewRows]...)
	frame.lines = append(frame.lines, footer...)
	if hint != "" {
		frame.lines = append(frame.lines, hint)
	}
	return frame
}

func compactInstallReview(plan *preparedInstallPlan) string {
	if plan == nil || len(plan.core.PHPVersions) == 0 {
		return ""
	}
	stack := "nginx"
	if db := plan.databaseLabel(); db != "" {
		stack += " + " + strings.TrimSpace(db)
	}
	php := "PHP " + plan.core.PHPVersions[0] + " (default)"
	if additional := len(plan.core.PHPVersions) - 1; additional > 0 {
		php += fmt.Sprintf(" + %d more", additional)
	}
	lines := []string{stack, php}
	extras := 0
	for _, extra := range plan.extras {
		if extra.panel == nil {
			extras++
			continue
		}
		panel := extra.panel
		if !panel.RequestedAccess().UsesHTTPS() {
			lines = append(lines, "Panel HTTP  "+panel.Domain, "Public HTTP sends passwords unencrypted.")
			continue
		}
		status := "Panel HTTPS"
		if panel.DeferHTTPS {
			status = "Panel HTTPS pending"
		}
		lines = append(lines, status+"  "+panel.Domain)
		if panel.dns != nil {
			switch {
			case len(panel.dns.Problems) > 0:
				lines = append(lines, "Panel DNS needs changes.")
			case len(panel.dns.Unverified) > 0:
				lines = append(lines, "Panel DNS could not be verified.")
			}
		}
	}
	if plan.core.UpgradePackages {
		lines = append(lines, "Upgrade installed OS packages.")
	}
	if extras > 0 {
		lines = append(lines, fmt.Sprintf("Optional apps selected  %d", extras))
	}
	return strings.Join(lines, "\n")
}

func wrapInstallText(text string, width int) []string {
	if text == "" {
		return nil
	}
	return strings.Split(ansi.Hardwrap(ansi.Wrap(ansi.Strip(text), width, ""), width, false), "\n")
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
	if m.changingSettings && !m.busy {
		return "↑↓ move  ·  Enter select  ·  Esc back"
	}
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
