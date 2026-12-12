// Package prompt is the Go port of init/lib/prompt.sh: questions with
// MEOW_<NAME> presets for unattended runs.
package ui

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrNoInput is returned when an interactive read is needed but impossible.
var ErrNoInput = errors.New("no input available; set MEOW_* variables for unattended use")

// noAnswerError is ErrNoInput for a named question, naming its preset.
type noAnswerError struct{ name, question string }

func (e *noAnswerError) Error() string {
	return fmt.Sprintf("no answer for %q: set MEOW_%s or run in a terminal", e.question, e.name)
}

func (e *noAnswerError) Unwrap() error { return ErrNoInput }

// noAnswer names the preset for name when err is ErrNoInput. Errors already
// naming a preset and other errors pass through unchanged.
func noAnswer(err error, name, question string) error {
	var named *noAnswerError
	if name == "" || !errors.Is(err, ErrNoInput) || errors.As(err, &named) {
		return err
	}
	return &noAnswerError{name: name, question: question}
}

// Option is one entry of a Choose menu.
type Option struct{ Value, Label string }

// Question describes an interactive prompt for an alternate presentation.
type Question struct {
	Name, Scope   string
	Section       string
	Text, Default string
	Options       []Option
	Multiple      bool
	// Checkboxes requests keyboard controls for a multiple-choice question.
	Checkboxes bool
	// Selected overrides the single default with checked choices.
	Selected []string
	Secret   bool
	Validate func(string) error
	// Saved answers the question when no MEOW_<NAME> preset does, as a
	// recorded answer from an earlier run.
	Saved string
	// OnSubmit is called by replaying presenters only for newly submitted answers.
	OnSubmit func([]string)
}

// Prompter asks questions. In nil means any interactive read fails with
// ErrNoInput. Getenv supplies MEOW_<NAME> presets and MEOW_YES.
//
// A Prompter is not goroutine-safe. In is read through one buffered reader
// created on first use, so reassigning In after the first read has no effect.
type Prompter struct {
	UI     *UI
	In     io.Reader
	Getenv func(string) string
	// MenuDefaults selects the default without displaying a choice menu. Presets still win.
	MenuDefaults  bool
	Keyboard      bool
	Interruptible bool
	Present       func(Question) ([]string, error)

	br *bufio.Reader
}

func (p *Prompter) preset(name string) string { return p.Getenv("MEOW_" + name) }

func (p *Prompter) yes() bool { return p.Getenv("MEOW_YES") == "1" }

// echo prints "  ? question value" for a preset answer.
func (p *Prompter) echo(q, v string) {
	_, dim, cyn, rst := p.UI.Styles()
	fmt.Fprintf(p.UI.Stdout(), "  %s?%s %s %s%s%s\n", cyn, rst, q, dim, v, rst)
}

// readLine reads one trimmed line from p.In without printing a prompt.
func (p *Prompter) readLine() (string, error) {
	if p.br == nil {
		p.br = bufio.NewReader(p.In)
	}
	if p.Interruptible {
		if f, ok := p.In.(*os.File); ok {
			if _, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios); err == nil {
				return p.readTerminalLine(f, false)
			}
		}
	}
	return p.readBufferedLine()
}

func (p *Prompter) readBufferedLine() (string, error) {
	line, err := p.br.ReadString('\n')
	if err != nil && line == "" {
		return "", ErrNoInput
	}
	// like bash `read -r`: strip the newline and surrounding blanks
	return strings.Trim(strings.TrimRight(line, "\r\n"), " \t"), nil
}

// read prints prompt and returns one line; "" under MEOW_YES.
func (p *Prompter) read(prompt string) (string, error) {
	if p.yes() {
		return "", nil
	}
	if p.In == nil {
		return "", ErrNoInput
	}
	fmt.Fprint(p.UI.Stdout(), prompt)
	return p.readLine()
}

// AskSecret returns the preset (without echoing its value) or reads a line with
// terminal echo disabled when input is a TTY. Returns "" under MEOW_YES.
func (p *Prompter) AskSecret(name, question string) (string, error) {
	return p.AskValidatedSecret(name, question, nil)
}

func (p *Prompter) AskValidatedSecret(name, question string, validate func(string) error) (string, error) {
	for {
		value, err := p.askSecret(name, question, validate)
		if err != nil || validate == nil {
			return value, err
		}
		if err := validate(value); err != nil {
			if p.preset(name) != "" || p.yes() || p.Present != nil {
				return "", err
			}
			p.UI.Warn("%s", err)
			continue
		}
		return value, nil
	}
}

func (p *Prompter) askSecret(name, question string, validate func(string) error) (string, error) {
	if v := p.preset(name); v != "" {
		p.echo(question, "(hidden)")
		return v, nil
	}
	if p.yes() {
		return "", nil
	}
	if p.Present != nil {
		answer, err := p.Present(Question{Name: name, Text: question, Secret: true, Validate: validate})
		if err != nil {
			return "", err
		}
		return answer[0], nil
	}
	value, err := p.readSecret(question)
	return value, noAnswer(err, name, question)
}

// readSecret prints question and reads a line with echo off on a terminal.
func (p *Prompter) readSecret(question string) (string, error) {
	if p.In == nil {
		return "", ErrNoInput
	}
	_, _, cyn, rst := p.UI.Styles()
	fmt.Fprintf(p.UI.Stdout(), "  %s?%s %s: ", cyn, rst, question)
	if f, ok := p.In.(*os.File); ok {
		if _, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios); err == nil {
			return p.readTerminalLine(f, true)
		}
	}
	return p.readLine()
}

// Ask returns the preset, or the typed line, or def when empty.
func (p *Prompter) Ask(name, question, def string) (string, error) {
	return p.AskValidated(name, question, def, nil)
}

// AskValidated gives alternate presentations a way to validate input in place.
func (p *Prompter) AskValidated(name, question, def string, validate func(string) error) (string, error) {
	return p.AskQuestion(Question{Name: name, Text: question, Default: def, Validate: validate})
}

// AskQuestion presents a text question with metadata for alternate presentations.
func (p *Prompter) AskQuestion(q Question) (string, error) {
	name, question, def := q.Name, q.Text, q.Default
	if v := p.preset(name); v != "" {
		p.echo(question, v)
		return v, nil
	}
	if q.Saved != "" {
		p.echo(question, q.Saved)
		return q.Saved, nil
	}
	if p.Present != nil {
		answer, err := p.Present(q)
		if err != nil {
			return "", err
		}
		return answer[0], nil
	}
	_, dim, cyn, rst := p.UI.Styles()
	hint := ""
	if def != "" {
		hint = " " + dim + "[" + def + "]" + rst
	}
	ans, err := p.read(fmt.Sprintf("  %s?%s %s%s: ", cyn, rst, question, hint))
	if err != nil {
		return "", noAnswer(err, name, question)
	}
	if ans == "" {
		ans = def
	}
	return ans, nil
}

// AskYN asks a yes/no question; an answer starting with Y or y is yes.
func (p *Prompter) AskYN(name, question string, defYes bool) (bool, error) {
	def, hint := "n", "y/N"
	if defYes {
		def, hint = "y", "Y/n"
	}
	var ans string
	if v := p.preset(name); v != "" {
		ans = v
		p.echo(question, v)
	} else if p.Present != nil && !p.yes() {
		answer, err := p.Present(Question{Name: name, Text: question, Default: def, Options: []Option{
			{Value: "y", Label: "Yes"}, {Value: "n", Label: "No"},
		}})
		if err != nil {
			return false, err
		}
		ans = answer[0]
	} else {
		_, dim, cyn, rst := p.UI.Styles()
		a, err := p.read(fmt.Sprintf("  %s?%s %s %s[%s]%s: ", cyn, rst, question, dim, hint, rst))
		if err != nil {
			return false, noAnswer(err, name, question)
		}
		if ans = a; ans == "" {
			ans = def
		}
	}
	return ans != "" && (ans[0] == 'y' || ans[0] == 'Y'), nil
}

// Choose shows a numbered menu and returns the chosen Option.Value. A preset
// is returned as-is; validating it is the caller's job.
func (p *Prompter) Choose(name, question, def string, opts []Option) (string, error) {
	if v := p.preset(name); v != "" {
		p.echo(question, v)
		return v, nil
	}
	if p.MenuDefaults {
		return def, nil
	}
	if p.Present != nil {
		answer, err := p.Present(Question{Name: name, Text: question, Default: def, Options: opts})
		if err != nil {
			return "", err
		}
		return answer[0], nil
	}
	if selected, used, err := p.selectTerminal(question, NewSelection(opts, []string{def}, false), false, p.Keyboard); used {
		if err != nil {
			return "", err
		}
		return selected[0], nil
	}
	b, dim, cyn, rst := p.UI.Styles()
	out := p.UI.Stdout()
	defn := 1
	fmt.Fprintf(out, "\n  %s%s%s\n", b, question, rst)
	for i, o := range opts {
		if o.Value == def {
			defn = i + 1
		}
		fmt.Fprintf(out, "    %s%d)%s %s\n", cyn, i+1, rst, o.Label)
	}
	for {
		ans, err := p.read(fmt.Sprintf("  %s>%s Choose %s[%d]%s: ", cyn, rst, dim, defn, rst))
		if err != nil {
			return "", noAnswer(err, name, question)
		}
		if ans == "" {
			ans = strconv.Itoa(defn)
		}
		if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(opts) && !strings.HasPrefix(ans, "+") && !strings.HasPrefix(ans, "-") {
			return opts[n-1].Value, nil
		}
		p.UI.Warn("Enter a number from 1 to %d.", len(opts))
	}
}
