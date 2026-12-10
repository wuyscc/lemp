package cli

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/charmbracelet/x/term"

	"meow/internal/core/stack"
)

type installProgressResult struct {
	result       stack.InstallResult
	extras       installExtrasResult
	err          error
	coreComplete bool
}

func installProgressLine(event stack.InstallProgress) string {
	if event.Detail != "" {
		return event.Detail
	}
	return fmt.Sprintf("[%s] %s", event.State, event.Name)
}

func (e *cliEnv) runInstallProgress(title string, work func(context.Context, func(stack.InstallProgress)) installProgressResult) installProgressResult {
	ctx, stop := signal.NotifyContext(e.ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	e.ui.Title(title)
	return work(ctx, func(event stack.InstallProgress) {
		e.ui.Info("%s", installProgressLine(event))
	})
}

func (e *cliEnv) hasInstallTerminal() bool {
	input, inputOK := e.in.(interface{ Fd() uintptr })
	output, outputOK := e.out.(interface{ Fd() uintptr })
	return inputOK && outputOK && term.IsTerminal(input.Fd()) && term.IsTerminal(output.Fd())
}
