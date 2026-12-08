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
	results, used, err := p.selectTerminal(question, options, 1, false, true)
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
	if len(options) == 0 {
		return nil, errors.New("no options available")
	}
	if p.Present != nil {
		return p.Present(Question{Name: name, Text: question, Default: recommended, Options: options, Multiple: true})
	}
	i := defaultIndex(options, recommended)
	if result, used, err := p.selectTerminal(question, options, i, true, false); used {
		return result, err
	}
	fmt.Fprintln(p.UI.Stdout(), question)
	for j, option := range options {
		fmt.Fprintf(p.UI.Stdout(), "  %d) %s\n", j+1, option.Label)
	}
	for {
		line, err := p.read(fmt.Sprintf("  Select versions (comma-separated) [%d]: ", i+1))
		if err != nil {
			return nil, err
		}
		if line == "" {
			return []string{options[i].Value}, nil
		}
		values, ok := menuNumbers(line, options)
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

func defaultIndex(options []Option, value string) int {
	for i, option := range options {
		if option.Value == value {
			return i
		}
	}
	return 0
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
	menuBell
	menuDone
)

type selectionMenu struct {
	options []Option
	checked []bool
	cursor  int
	start   int
	visible int
	confirm bool
}

func newSelectionMenu(options []Option, cursor int, multiple, confirm bool) selectionMenu {
	menu := selectionMenu{options: options, cursor: cursor, visible: min(len(options), 8), confirm: confirm}
	if multiple {
		menu.checked = make([]bool, len(options))
		menu.checked[cursor] = true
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
		m.cursor = (m.cursor + len(m.options) - 1) % len(m.options)
	case menuDown:
		m.cursor = (m.cursor + 1) % len(m.options)
	case menuToggle:
		if m.checked == nil {
			return menuWait, nil
		}
		m.checked[m.cursor] = !m.checked[m.cursor]
	case menuYes, menuNo:
		if !m.confirm {
			return menuWait, nil
		}
		if key == menuYes {
			return menuDone, []string{"yes"}
		}
		return menuDone, []string{"no"}
	case menuAccept:
		if m.checked == nil {
			return menuDone, []string{m.options[m.cursor].Value}
		}
		var values []string
		for i, checked := range m.checked {
			if checked {
				values = append(values, m.options[i].Value)
			}
		}
		if len(values) == 0 {
			return menuBell, nil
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
		case menuBell:
			fmt.Fprint(out, "\a")
		case menuRedraw:
			fmt.Fprintf(out, "\x1b[%dA", m.visible+1)
			m.render(out)
		}
	}
}
