package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"meow/internal/core/buildinfo"
	"meow/internal/core/stack"
	"meow/internal/core/state"
)

func newDashboardCmd(h Host) *cobra.Command {
	return &cobra.Command{
		Use:     "tui",
		Short:   "open the read-only server status dashboard",
		GroupID: groupInfo,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			out := cmd.OutOrStdout()
			in := cmd.InOrStdin()
			if !h.IsTTY(out) || !dashboardTerminal(out) || !dashboardTerminal(in) || h.Getenv("TERM") == "dumb" {
				return errors.New("meow tui requires an interactive terminal. Use meow status for text output")
			}
			ctx, cancel := context.WithCancel(cmdCtx(cmd))
			defer cancel()
			model := newDashboard(func() tea.Msg { return readDashboard(ctx, h) })
			_, err := tea.NewProgram(model,
				tea.WithContext(ctx), tea.WithInput(in), tea.WithOutput(out),
			).Run()
			return err
		},
	}
}

func dashboardTerminal(stream any) bool {
	file, ok := stream.(*os.File)
	return ok && term.IsTerminal(file.Fd())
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

type dashboard struct {
	load     tea.Cmd
	viewport viewport.Model
	loading  bool
}

func newDashboard(load tea.Cmd) *dashboard {
	m := &dashboard{load: load, viewport: viewport.New(viewport.WithWidth(80), viewport.WithHeight(20))}
	m.viewport.SoftWrap = true
	m.startLoad()
	return m
}

func (m *dashboard) startLoad() tea.Cmd {
	m.loading = true
	m.viewport.SetContent("Loading server status…")
	m.viewport.GotoTop()
	return m.load
}

func (m *dashboard) Init() tea.Cmd { return m.load }

func (m *dashboard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "r":
			if !m.loading {
				return m, m.startLoad()
			}
			return m, nil
		}
	case tea.WindowSizeMsg:
		m.viewport.SetWidth(max(1, msg.Width))
		m.viewport.SetHeight(max(1, msg.Height-3))
		return m, nil
	case dashboardStatus:
		m.loading = false
		m.viewport.SetContent(msg.content())
		return m, nil
	}

	var cmd tea.Cmd
	m.viewport, cmd = m.viewport.Update(msg)
	return m, cmd
}

func (m *dashboard) View() tea.View {
	v := tea.NewView("meow " + dashboardText(buildinfo.Version) + " · Server status\n\n" + m.viewport.View() + "\nr Refresh   ↑↓ Scroll   q Quit")
	v.AltScreen = true
	return v
}

func (s dashboardStatus) content() string {
	if s.err != nil {
		return "Couldn't read server status.\n" + dashboardText(s.err.Error()) + "\n\nPress r to retry."
	}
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
