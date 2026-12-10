package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"meow/internal/core/stack"
	"meow/internal/core/ui"
)

func TestInstallProgressPreservesTranscriptOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	env := cliEnv{ctx: ctx, ui: ui.New(ui.Options{Out: &out})}
	got := env.runInstallProgress("Setting up this server", func(ctx context.Context, report func(stack.InstallProgress)) installProgressResult {
		report(stack.InstallProgress{Name: "Configure Fail2Ban", State: stack.InstallRunning})
		cancel()
		report(stack.InstallProgress{Name: "Configure Fail2Ban", State: stack.InstallStopped})
		return installProgressResult{err: ctx.Err()}
	})
	if !errors.Is(got.err, context.Canceled) || !strings.Contains(out.String(), "[Running] Configure Fail2Ban") ||
		!strings.Contains(out.String(), "[Stopped] Configure Fail2Ban") {
		t.Fatalf("result = %v, transcript = %q", got.err, out.String())
	}
}
