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
)

type installProgressResult struct {
	result stack.InstallResult
	err    error
}

type installProgressTick time.Time

type installProgress struct {
	work     tea.Cmd
	cancel   context.CancelFunc
	started  time.Time
	elapsed  time.Duration
	phase    stack.InstallProgress
	width    int
	stopping bool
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
		m.phase = msg
	case tea.WindowSizeMsg:
		m.width = max(1, msg.Width)
	case installProgressTick:
		m.elapsed = time.Time(msg).Sub(m.started).Truncate(time.Second)
		return m, tickInstallProgress()
	case tea.KeyPressMsg:
		if msg.Keystroke() == "ctrl+c" && !m.stopping {
			m.stopping = true
			m.cancel()
		}
	case installProgressResult:
		if msg.err != nil {
			m.phase = stack.InstallProgress{Name: "Core setup stopped"}
		} else {
			m.phase = stack.InstallProgress{Name: "Core stack installed"}
		}
		m.stopping = false
		return m, tea.Quit
	}
	return m, nil
}

func (m *installProgress) View() tea.View {
	phase := "Checking the server"
	if m.phase.Number > 0 {
		phase = fmt.Sprintf("%d/%d  %s", m.phase.Number, m.phase.Total, m.phase.Name)
	} else if m.phase.Name != "" {
		phase = m.phase.Name
	}
	if m.stopping {
		phase = "Stopping setup…"
	}
	status := fmt.Sprintf("%s  ·  %s elapsed", phase, m.elapsed)
	return tea.NewView("Installing the core stack\n" + ansi.Wrap(status, m.width, ""))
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

func (e *cliEnv) installCore(plan stack.InstallPlan, interactive bool) (stack.InstallResult, error) {
	e.ui.StepsTotal(stack.InstallPhaseCount + 1) // Extras follow the core install.
	if !interactive || e.dry || !e.canRunInstallWizard() {
		return e.stack.InstallFresh(e.ctx, plan)
	}
	ctx, cancel := context.WithCancel(e.ctx)
	defer cancel()

	var claimed atomic.Bool
	done := make(chan installProgressResult, 1)
	model := &installProgress{started: time.Now(), cancel: cancel, width: 80}
	program := tea.NewProgram(model, tea.WithContext(e.ctx), tea.WithInput(e.in), tea.WithOutput(e.out))
	model.work = func() tea.Msg {
		if !claimed.CompareAndSwap(false, true) {
			return nil
		}
		output := &installProgressOutput{print: func(line string) { program.Println(line) }}
		restore := e.ui.RedirectOutput(output)
		var finished installProgressResult
		defer func() {
			restore()
			done <- finished
		}()
		finished.result, finished.err = e.stack.InstallFreshWithProgress(ctx, plan, func(event stack.InstallProgress) {
			program.Send(event)
		})
		output.flush()
		return finished
	}
	_, termErr := program.Run()
	cancel()
	if claimed.CompareAndSwap(false, true) {
		// A terminal setup failure can fall back safely because the worker
		// never ran. An interrupt before setup must not start the install.
		if e.ctx.Err() != nil {
			return stack.InstallResult{}, e.ctx.Err()
		}
		if errors.Is(termErr, tea.ErrProgramKilled) || errors.Is(termErr, tea.ErrInterrupted) {
			return stack.InstallResult{}, termErr
		}
		e.ui.Warn("Could not start the progress view; continuing with text output")
		return e.stack.InstallFresh(e.ctx, plan)
	}
	// An external signal can end the renderer first. Wait for the cancelled
	// installer to release its lock and restore the UI before reporting errors.
	finished := <-done
	if finished.err != nil {
		return finished.result, finished.err
	}
	return finished.result, termErr
}
