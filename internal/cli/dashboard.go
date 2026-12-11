package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/stack"
	"meow/internal/core/state"
)

func newDashboardCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:     "tui",
		Short:   "print a short server status summary",
		Hidden:  true,
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			status := readDashboard(cmdCtx(cmd), h)
			if status.err != nil {
				return status.err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "meow %s · Server status\n\n%s\n", buildinfo.Version, status.content())
			return nil
		},
	}
}

type dashboardStatus struct {
	report *stack.StatusReport
	err    error
}

func readDashboard(ctx context.Context, h Host) dashboardStatus {
	store := state.Store{Root: h.Root}
	// The usual CLI entry may migrate legacy configuration as root.
	stk := stack.New(stack.Options{Root: h.Root, State: store, Runner: h.Runner, LookPath: h.LookPath})
	report, err := stk.CollectStatus(ctx)
	if errors.Is(err, stack.ErrStatusUnconfigured) {
		return dashboardStatus{}
	}
	return dashboardStatus{report: report, err: err}
}

func (s dashboardStatus) content() string {
	if s.report == nil {
		return "This host has no meow configuration yet.\nRun sudo meow install to set it up."
	}

	var out strings.Builder
	os := s.report.OS
	fmt.Fprintf(&out, "%s %s · %s\n\nServices\n", dashboardText(os.ID), dashboardText(os.Version), dashboardText(os.Arch))
	for _, svc := range s.report.Services() {
		name := svc.Name
		if name == "php" {
			name = "PHP-FPM"
		}
		fmt.Fprintf(&out, "  %s %s — %s\n", dashboardText(name), dashboardText(svc.Version), dashboardServiceState(svc.Active, svc.State))
	}
	if s.report.PanelDomain != "" {
		fmt.Fprintf(&out, "  Panel · %s — %s\n", dashboardText(s.report.PanelDomain), dashboardServiceState(s.report.PanelActive, ""))
	}
	fmt.Fprintf(&out, "\nManaged sites: %d", len(s.report.Sites))
	return out.String()
}

func dashboardServiceState(active bool, state string) string {
	if active {
		return "running"
	}
	if state != "" {
		return dashboardText(state)
	}
	return "not running"
}

func dashboardText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}
