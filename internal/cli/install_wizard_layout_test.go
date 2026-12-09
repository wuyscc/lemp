package cli

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"meow/internal/core/stack"
	"meow/internal/core/stack/panel"
	"meow/internal/core/ui"
)

func assertWizardFrameFits(t *testing.T, view tea.View, width, height int) {
	t.Helper()
	lines := strings.Split(view.Content, "\n")
	if len(lines) > height {
		t.Fatalf("view occupies %d rows of %d: %q", len(lines), height, view.Content)
	}
	for _, line := range lines {
		if n := ansi.StringWidth(line); n > width {
			t.Fatalf("line occupies %d columns of %d: %q", n, width, line)
		}
	}
}

func TestInstallWizardShortTerminalKeepsFocusedChoice(t *testing.T) {
	wizard := &installWizard{session: &installSession{}, title: "Install meow on a very long host name"}
	wizard.Update(tea.WindowSizeMsg{Width: 25, Height: 9})
	question := ui.Question{
		Text:    "Select PHP versions for legacy sites and modern applications",
		Options: []ui.Option{{Value: "8.4", Label: "PHP 8.4 🌱"}, {Value: "5.6", Label: "PHP 5.6 End of upstream support"}},
		Default: "8.4", Multiple: true,
	}
	wizard.Update(installPage{question: question})
	wizard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	wizard.validation = errors.New("Select one or more options before you continue")
	view := wizard.View()
	assertWizardFrameFits(t, view, 25, 9)
	if !strings.Contains(view.Content, "> [ ] PHP 5.6") || !strings.Contains(view.Content, "Esc cancel") {
		t.Fatalf("focused option or cancel hint hidden: %q", view.Content)
	}
}

func TestInstallWizardReviewPagesByMeasuredRowsAfterResize(t *testing.T) {
	wizard := &installWizard{session: &installSession{}, title: "Install meow"}
	var review []string
	for i := 1; i <= 30; i++ {
		review = append(review, fmt.Sprintf("Review item %02d", i))
	}
	wizard.Update(tea.WindowSizeMsg{Width: 36, Height: 12})
	wizard.Update(installPage{plan: &preparedInstallPlan{}, review: strings.Join(review, "\n"), question: ui.Question{
		Text: "Apply this plan?", Options: []ui.Option{{Value: "apply", Label: "Install"}, {Value: "cancel", Label: "Cancel"}},
		Default: "cancel",
	}})
	initial := wizard.measureFrame()
	if initial.reviewRows < 1 {
		t.Fatal("review has no viewport")
	}
	wizard.Update(tea.WindowSizeMsg{Width: 36, Height: 1})
	_, cmd := wizard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil || !strings.Contains(wizard.View().Content, "Resize to review") {
		t.Fatal("approval must wait until there is room to show the review")
	}
	wizard.Update(tea.WindowSizeMsg{Width: 36, Height: 2})
	if view := wizard.View(); !strings.Contains(view.Content, "Review item 01") || !strings.Contains(view.Content, "> Cancel") {
		t.Fatalf("review or focused action hidden: %q", view.Content)
	}
	wizard.Update(tea.WindowSizeMsg{Width: 36, Height: 12})
	wizard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if wizard.scroll != initial.reviewRows {
		t.Fatalf("page advanced by %d rows, want %d", wizard.scroll, initial.reviewRows)
	}
	for range 40 {
		wizard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	wizard.Update(tea.WindowSizeMsg{Width: 30, Height: 10})
	view := wizard.View()
	assertWizardFrameFits(t, view, 30, 10)
	if !strings.Contains(view.Content, "Review item 30") || !strings.Contains(view.Content, "> Cancel") {
		t.Fatalf("last review item or focused approval action hidden: %q", view.Content)
	}
}

func TestInstallWizardCompactReviewKeepsDecisionsVisible(t *testing.T) {
	wizard := &installWizard{session: &installSession{}, title: "Install meow"}
	wizard.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	const domain = "panel.example.com"
	plan := &preparedInstallPlan{
		editable: true,
		core: stack.InstallPlan{
			DBEngine: "mariadb", DBVersion: "11.4",
			PHPVersions: []string{"8.4", "8.3"},
		},
		extras: preparedInstallExtras{
			{name: "panel", panel: &preparedPanel{
				InstallOptions: panel.InstallOptions{Domain: domain, DeferHTTPS: true},
			}},
		},
	}
	wizard.Update(installPage{plan: plan, review: renderInstallReview(*plan), question: ui.Question{
		Options: []ui.Option{{Value: "apply", Label: "Install"}, {Value: "cancel", Label: "Cancel"}},
		Default: "cancel",
	}})
	view := wizard.View()
	assertWizardFrameFits(t, view, 40, 10)
	for _, line := range []string{
		"nginx + mariadb 11.4", "PHP 8.4 (default) + 1 more",
		"Panel HTTPS pending", domain, "Install  > Cancel", "Change settings",
	} {
		if !strings.Contains(view.Content, line) {
			t.Fatalf("compact review lacks %q: %q", line, view.Content)
		}
	}
	if strings.Contains(view.Content, "Edit PHP") {
		t.Fatalf("edit controls took space in the overview: %q", view.Content)
	}

	wizard.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	wizard.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	view = wizard.View()
	assertWizardFrameFits(t, view, 40, 10)
	if !strings.Contains(view.Content, "> Back to review") || !strings.Contains(view.Content, "P  Edit PHP") {
		t.Fatalf("settings menu hid navigation or shortcuts: %q", view.Content)
	}
	wizard.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !strings.Contains(wizard.View().Content, "Install  > Cancel") {
		t.Fatal("returning from settings did not restore the safe default")
	}
	wizard.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if wizard.scroll == 0 || !strings.Contains(wizard.View().Content, "Install  > Cancel") {
		t.Fatal("bringing details into view moved the installation decisions")
	}
}
