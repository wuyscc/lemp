package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
)

type installProgressResult struct {
	result       stack.InstallResult
	panels       []panel.InstallResult
	handoffs     []func() error
	err          error
	coreComplete bool
}

type installProgressFinished struct{ err error }

type installProgressActivity string

type installProgressTick time.Time

type installProgress struct {
	title         string
	work          tea.Cmd
	cancel        context.CancelFunc
	started       time.Time
	elapsed       time.Duration
	phase         stack.InstallProgress
	lastCompleted string
	changed       time.Duration
	width, height int
	stopping      bool
	finished      bool
}

func (m *installProgress) Init() tea.Cmd {
	return tea.Batch(m.work, tickInstallProgress())
}

func tickInstallProgress() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return installProgressTick(t) })
}

func (m *installProgress) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case stack.InstallProgress:
		switch msg.State {
		case stack.InstallRunning:
			if msg.ID == m.phase.ID && msg.Detail != "" && msg.Next == "" {
				msg.Next = m.phase.Next
			}
			if msg != m.phase {
				m.changed = m.elapsed
			}
			m.phase = msg
		case stack.InstallDone:
			m.lastCompleted = msg.Name
		}
	case installProgressActivity:
		m.phase.Detail = string(msg)
		m.changed = m.elapsed
	case tea.WindowSizeMsg:
		m.width, m.height = max(1, msg.Width), msg.Height
	case installProgressTick:
		m.elapsed = time.Time(msg).Sub(m.started).Truncate(time.Second)
		return m, tickInstallProgress()
	case tea.KeyPressMsg:
		if msg.Keystroke() == "ctrl+c" && !m.stopping {
			m.stopping = true
			m.cancel()
		}
	case installProgressFinished:
		if msg.err != nil {
			m.phase = stack.InstallProgress{Name: "Setup stopped"}
		} else {
			m.phase = stack.InstallProgress{Name: "Setup complete"}
		}
		m.stopping = false
		m.finished = true
		return m, tea.Quit
	}
	return m, nil
}

func (m *installProgress) View() tea.View {
	phase := m.phase.Name
	if phase == "" {
		phase = "Checking the server"
	}
	detail, next := m.phase.Detail, m.phase.Next
	elapsed := fmt.Sprintf("%s elapsed", m.elapsed)
	if m.elapsed-m.changed >= 15*time.Second && m.phase.State == stack.InstallRunning {
		elapsed += " (still running)"
	}
	if m.stopping {
		phase, detail, next = "Stopping setup", "", ""
	}
	width := max(1, m.width)
	wrap := func(text string) []string {
		if text == "" {
			return nil
		}
		return strings.Split(ansi.Hardwrap(ansi.Wrap(text, width, ""), width, false), "\n")
	}
	var last string
	if m.lastCompleted != "" {
		last = "Completed  " + m.lastCompleted
	}
	if next != "" {
		next = "Up next  " + next
	}
	footerText := elapsed
	if !m.finished && !m.stopping {
		const stop = "Ctrl+C to stop"
		footerText = elapsed + "  |  " + stop
		if ansi.StringWidth(footerText) > width {
			footerText = stop + "\n" + elapsed
		}
	}
	title, previous, current, operation, upcoming, footer := wrap(m.title), wrap(last), wrap(phase), wrap(detail), wrap(next), wrap(footerText)
	if m.height > 0 {
		footer = firstWizardLines(footer, m.height-1)
		current = firstWizardLines(current, m.height-len(footer))
		remaining := m.height - len(current) - len(footer)
		operation = firstWizardLines(operation, remaining)
		remaining -= len(operation)
		keep := func(lines []string) []string {
			if len(lines) > remaining {
				return nil
			}
			remaining -= len(lines)
			return lines
		}
		previous, upcoming, title = keep(previous), keep(upcoming), keep(title)
	}
	var lines []string
	for _, section := range [][]string{title, previous, current, operation, upcoming, footer} {
		lines = append(lines, section...)
	}
	return tea.NewView(strings.Join(lines, "\n"))
}

// installProgressOutput sends complete lines to Bubble Tea's scrollback.
type installProgressOutput struct {
	partial string
	print   func(string)
}

func (w *installProgressOutput) Write(data []byte) (int, error) {
	w.partial += string(data)
	for {
		line, rest, found := strings.Cut(w.partial, "\n")
		if !found {
			return len(data), nil
		}
		w.print(line)
		w.partial = rest
	}
}

func (w *installProgressOutput) flush() {
	if w.partial != "" {
		w.print(w.partial)
		w.partial = ""
	}
}

func installProgressLine(event stack.InstallProgress) string {
	if event.Detail != "" {
		return event.Detail
	}
	return fmt.Sprintf("[%s] %s", event.State, event.Name)
}

func (e *cliEnv) runInstallProgress(title string, interactive bool, work func(context.Context, func(stack.InstallProgress)) installProgressResult) installProgressResult {
	plain := func() installProgressResult {
		return work(e.ctx, func(event stack.InstallProgress) {
			e.ui.Info("%s", installProgressLine(event))
		})
	}
	if !interactive || e.dry || !e.canRunInstallWizard() {
		return plain()
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()

	var claimed atomic.Bool
	done := make(chan installProgressResult, 1)
	model := &installProgress{title: title, started: time.Now(), cancel: cancel, width: 80}
	program := tea.NewProgram(model, tea.WithContext(e.ctx), tea.WithInput(e.in), tea.WithOutput(e.out))
	model.work = func() tea.Msg {
		if !claimed.CompareAndSwap(false, true) {
			return nil
		}
		output := &installProgressOutput{print: func(line string) { program.Println(line) }}
		restore := e.ui.RedirectOutput(output, func(desc string) {
			program.Send(installProgressActivity(desc))
		})
		var finished installProgressResult
		defer func() {
			restore()
			done <- finished
		}()
		finished = work(ctx, func(event stack.InstallProgress) {
			program.Send(event)
			if event.State != stack.InstallRunning {
				program.Println(installProgressLine(event))
			}
		})
		output.flush()
		return installProgressFinished{err: finished.err}
	}
	_, termErr := program.Run()
	cancel()
	if claimed.CompareAndSwap(false, true) {
		// A terminal setup failure can fall back safely because the worker
		// never ran. An interrupt before setup must not start the install.
		if e.ctx.Err() != nil {
			return installProgressResult{err: e.ctx.Err()}
		}
		if errors.Is(termErr, tea.ErrProgramKilled) || errors.Is(termErr, tea.ErrInterrupted) {
			return installProgressResult{err: termErr}
		}
		e.ui.Warn("Could not start the progress view; continuing with text output")
		return plain()
	}
	// An external signal can end the renderer first. Wait for the cancelled
	// installer to release its lock and restore the UI before reporting errors.
	finished := <-done
	if finished.err == nil {
		finished.err = termErr
	}
	return finished
}
