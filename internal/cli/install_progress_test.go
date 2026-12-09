package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"meow/internal/core/stack"
)

func TestInstallProgressPreservesOutputLines(t *testing.T) {
	var lines []string
	output := installProgressOutput{print: func(line string) { lines = append(lines, line) }}
	for _, chunk := range []string{"one", "\n\npart", "ial\n", "trailing"} {
		if _, err := output.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	output.flush()
	if want := []string{"one", "", "partial", "trailing"}; !slices.Equal(lines, want) {
		t.Fatalf("output = %q, want %q", lines, want)
	}
}

func TestInstallProgressCancellationWaitsForResult(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	model := &installProgress{cancel: cancel, width: 80}
	model.Update(stack.InstallProgress{
		ID: "fail2ban", Name: "Configuring fail2ban", Next: "Finalize the core stack", State: stack.InstallRunning,
	})
	if got := model.View().Content; !strings.Contains(got, "Configuring fail2ban") {
		t.Fatalf("progress view = %q", got)
	}
	if _, cmd := model.Update(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl})); cmd != nil {
		t.Fatal("Ctrl+C should wait for the cancelled worker")
	}
	view := model.View().Content
	if !errors.Is(ctx.Err(), context.Canceled) || !strings.Contains(view, "Stopping setup") {
		t.Fatal("Ctrl+C did not cancel the worker and update the view")
	}
	if strings.Contains(view, "Up next") || strings.Contains(view, "Ctrl+C to stop") {
		t.Fatalf("progress should stop suggesting later actions during cancellation: %q", view)
	}
	if _, cmd := model.Update(installProgressFinished{err: ctx.Err()}); cmd == nil {
		t.Fatal("the finished worker should close the progress view")
	}
}

func TestInstallProgressShowsMilestonesAndFitsShortTerminal(t *testing.T) {
	model := &installProgress{title: "Setting up this server", width: 40, height: 10, elapsed: 6 * time.Second}
	model.Update(stack.InstallProgress{ID: "core", Name: "Finalizing the core stack", State: stack.InstallDone})
	model.Update(stack.InstallProgress{ID: "skip", Name: "Skipped step", State: stack.InstallSkipped})
	model.Update(stack.InstallProgress{ID: "extra:panel", Name: "Installing the control panel", Next: "Install Certbot", State: stack.InstallRunning})
	model.Update(stack.InstallProgress{ID: "extra:panel", Name: "Installing the control panel", Detail: "Waiting for the certificate", State: stack.InstallRunning})
	view := model.View().Content
	for _, want := range []string{
		"Completed  Finalizing the core stack", "Installing the control panel", "Waiting for the certificate",
		"Up next  Install Certbot", "6s elapsed", "Ctrl+C to stop",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("progress missing %q:\n%s", want, view)
		}
	}
	if strings.Contains(view, "Skipped step") {
		t.Errorf("skipped work shown as completed:\n%s", view)
	}

	model.Update(tea.WindowSizeMsg{Width: 40, Height: 3})
	view = model.View().Content
	lines := strings.Split(view, "\n")
	if len(lines) != 3 || !strings.Contains(view, "Waiting for the certificate") || !strings.Contains(view, "6s elapsed") || !strings.Contains(view, "Ctrl+C to stop") {
		t.Fatalf("short progress should retain the current operation and controls:\n%s", view)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > 40 {
			t.Errorf("line exceeds terminal width: %q", line)
		}
	}
}
