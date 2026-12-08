package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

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
	model.Update(stack.InstallProgress{Number: 6, Total: 8, Name: "Configuring fail2ban"})
	if got := model.View().Content; !strings.Contains(got, "6/8  Configuring fail2ban") {
		t.Fatalf("progress view = %q", got)
	}
	if _, cmd := model.Update(tea.KeyPressMsg(tea.Key{Code: 'c', Mod: tea.ModCtrl})); cmd != nil {
		t.Fatal("Ctrl+C should wait for the cancelled worker")
	}
	if !errors.Is(ctx.Err(), context.Canceled) || !strings.Contains(model.View().Content, "Stopping setup") {
		t.Fatal("Ctrl+C did not cancel the worker and update the view")
	}
	if _, cmd := model.Update(installProgressResult{err: ctx.Err()}); cmd == nil {
		t.Fatal("the finished worker should close the progress view")
	}
}
