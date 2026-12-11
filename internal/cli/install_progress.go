package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"

	"meow/internal/core/stack"
)

type installProgressResult struct {
	result       stack.InstallResult
	extras       installExtrasResult
	err          error
	coreComplete bool
}

// installProgressLine words a progress event for people: running phases read
// as plain headlines and finished ones lead with their outcome, so raw state
// names never reach the terminal.
func installProgressLine(event stack.InstallProgress, elapsed time.Duration) string {
	if event.Detail != "" {
		return event.Detail
	}
	switch event.State {
	case stack.InstallRunning:
		return event.Name
	case stack.InstallDone, stack.InstallPreviewed:
		if elapsed >= time.Second {
			return fmt.Sprintf("%s (%s)", event.Name, elapsed.Round(time.Second))
		}
		return event.Name
	default:
		return fmt.Sprintf("%s: %s", event.State, event.Name)
	}
}

// runInstallProgress prints each milestone as it starts and ends. With a
// known total, milestones are numbered "[n/total]" in the order they start.
func (e *cliEnv) runInstallProgress(title string, total int, work func(context.Context, func(stack.InstallProgress)) installProgressResult) installProgressResult {
	ctx, stop := signal.NotifyContext(e.ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	e.ui.Title(title)
	started := map[string]time.Time{}
	numbered := 0
	return work(ctx, func(event stack.InstallProgress) {
		key := event.ID + "\x00" + event.Name
		var elapsed time.Duration
		if event.State == stack.InstallRunning {
			if _, ok := started[key]; !ok || event.Detail == "" {
				started[key] = time.Now()
			}
		} else if t0, ok := started[key]; ok {
			elapsed = time.Since(t0)
			delete(started, key)
		}
		if event.DetailShown {
			return
		}
		line := installProgressLine(event, elapsed)
		// Each milestone starts with exactly one running event without detail.
		if event.State == stack.InstallRunning && event.Detail == "" && total > 0 {
			numbered++
			// A milestone beyond the expected total means the count is stale;
			// an unnumbered line is better than a wrong one.
			if numbered <= total {
				line = fmt.Sprintf("[%d/%d] %s", numbered, total, line)
			}
		}
		if event.Detail == "" && (event.State == stack.InstallDone || event.State == stack.InstallPreviewed) {
			e.ui.OK("%s", line)
			return
		}
		e.ui.Info("%s", line)
	})
}

func (e *cliEnv) hasInstallTerminal() bool {
	input, inputOK := e.in.(interface{ Fd() uintptr })
	output, outputOK := e.out.(interface{ Fd() uintptr })
	return inputOK && outputOK && term.IsTerminal(input.Fd()) && term.IsTerminal(output.Fd())
}
