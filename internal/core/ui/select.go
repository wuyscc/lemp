package ui

import (
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// ErrPromptCancelled indicates the user left a keyboard menu.
var ErrPromptCancelled = errors.New("selection cancelled")

// Confirm offers a keyboard selection on supported terminals and a plain
// yes/no prompt elsewhere. Environment presets work in both modes.
func (p *Prompter) Confirm(name, question string) (bool, error) {
	if p.preset(name) != "" || p.yes() {
		return p.AskYN(name, question, true)
	}
	options := []Option{{Value: "yes", Label: "Install"}, {Value: "no", Label: "Cancel"}}
	results, used, err := p.selectTerminal(question, NewSelection(options, []string{"no"}, false), true, p.Keyboard)
	if used {
		if errors.Is(err, ErrPromptCancelled) {
			return false, nil
		}
		return err == nil && results[0] == "yes", err
	}
	return p.AskYN(name, question, false)
}

// MultiChoose selects one or more options, using comma-separated numbers
// when terminal controls are unavailable.
func (p *Prompter) MultiChoose(question, recommended string, options []Option) ([]string, error) {
	return p.MultiChooseNamed("", question, recommended, options)
}

// MultiChooseNamed supplies a stable identity to alternate presentations.
func (p *Prompter) MultiChooseNamed(name, question, recommended string, options []Option) ([]string, error) {
	return p.AskMultiple(Question{Name: name, Text: question, Default: recommended, Options: options})
}

// AskMultiple presents a multiple-choice question with its display settings.
func (p *Prompter) AskMultiple(q Question) ([]string, error) {
	if len(q.Options) == 0 {
		return nil, errors.New("no options available")
	}
	q.Multiple = true
	if p.Present != nil {
		return p.Present(q)
	}
	initial := q.Selected
	if len(initial) == 0 && q.Default != "" {
		initial = []string{q.Options[defaultIndex(q.Options, q.Default)].Value}
	}
	selection := NewSelection(q.Options, initial, true)
	if result, used, err := p.selectTerminal(q.Text, selection, false, p.Keyboard || q.Checkboxes); used {
		return result, err
	}
	fmt.Fprintln(p.UI.Stdout(), q.Text)
	var indexes []string
	for j, option := range q.Options {
		fmt.Fprintf(p.UI.Stdout(), "  %d) %s\n", j+1, option.Label)
		if selection.Checked(j) {
			indexes = append(indexes, strconv.Itoa(j+1))
		}
	}
	defaults := selection.Values()
	prompt := "  Select options (comma-separated): "
	if len(defaults) > 0 {
		prompt = fmt.Sprintf("  Select options (comma-separated) [%s]: ", strings.Join(indexes, ","))
	}
	for {
		line, err := p.read(prompt)
		if err != nil {
			return nil, noAnswer(err, q.Name, q.Text)
		}
		if line == "" && len(defaults) > 0 {
			return defaults, nil
		}
		values, ok := menuNumbers(line, q.Options)
		if ok {
			return values, nil
		}
		p.UI.Warn("Enter one or more menu numbers separated by commas.")
	}
}

func menuNumbers(line string, options []Option) ([]string, bool) {
	var values []string
	seen := make(map[int]bool)
	for _, part := range strings.Split(line, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > len(options) {
			return nil, false
		}
		if !seen[n] {
			values = append(values, options[n-1].Value)
			seen[n] = true
		}
	}
	return values, true
}

type menuKey uint8

const (
	menuUnknown menuKey = iota
	menuUp
	menuDown
	menuToggle
	menuAccept
	menuYes
	menuNo
)

type menuAction uint8

const (
	menuWait menuAction = iota
	menuRedraw
	menuEmpty
	menuDone
)

type selectionMenu struct {
	Selection
	start   int
	visible int
	confirm bool
}

func newSelectionMenu(selection Selection, confirm bool) selectionMenu {
	menu := selectionMenu{
		Selection: selection,
		visible:   min(len(selection.options), 8),
		confirm:   confirm,
	}
	menu.scroll()
	return menu
}

func (m *selectionMenu) scroll() {
	if m.cursor < m.start {
		m.start = m.cursor
	}
	if m.cursor >= m.start+m.visible {
		m.start = m.cursor - m.visible + 1
	}
}

func (m *selectionMenu) apply(key menuKey) (menuAction, []string) {
	switch key {
	case menuUp:
		m.Move(-1)
	case menuDown:
		m.Move(1)
	case menuToggle:
		if m.checked == nil {
			return menuWait, nil
		}
		m.Toggle()
	case menuYes, menuNo:
		if !m.confirm {
			return menuWait, nil
		}
		if key == menuYes {
			return menuDone, []string{"yes"}
		}
		return menuDone, []string{"no"}
	case menuAccept:
		values := m.Values()
		if len(values) == 0 {
			return menuEmpty, nil
		}
		return menuDone, values
	default:
		return menuWait, nil
	}
	m.scroll()
	return menuRedraw, nil
}

func (m *selectionMenu) render(out io.Writer) {
	for i := m.start; i < m.start+m.visible; i++ {
		pointer := " "
		if i == m.cursor {
			pointer = ">"
		}
		box := ""
		if m.checked != nil {
			box = "[ ] "
			if m.checked[i] {
				box = "[x] "
			}
		}
		fmt.Fprintf(out, "\x1b[2K\r  %s %s%s\n", pointer, box, m.options[i].Label)
	}
	if m.checked != nil {
		fmt.Fprintln(out, "\x1b[2K\r  Up/down move | Space toggle | Enter continue | Esc cancel")
	} else {
		fmt.Fprintln(out, "\x1b[2K\r  Up/down move | Enter select | Esc cancel")
	}
}

func (m *selectionMenu) run(out io.Writer, question string, readKey func() (menuKey, error)) ([]string, error) {
	fmt.Fprintln(out, question)
	m.render(out)
	for {
		key, err := readKey()
		if err != nil {
			return nil, err
		}
		action, values := m.apply(key)
		switch action {
		case menuDone:
			return values, nil
		case menuEmpty:
			fmt.Fprintln(out, "\x1b[1A\x1b[2K\r  Select at least one option. Space toggle | Esc cancel")
		case menuRedraw:
			fmt.Fprintf(out, "\x1b[%dA", m.visible+1)
			m.render(out)
		}
	}
}
