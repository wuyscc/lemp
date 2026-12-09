package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestInstallWizardBackRetainsChoiceAndReviewDefaultsToCancel(t *testing.T) {
	session := &installSession{
		ctx: context.Background(),
		prepare: func(_ context.Context, present func(ui.Question) ([]string, error), _ installSections) (preparedInstallPlan, error) {
			_, err := present(ui.Question{Name: "PROFILE", Text: "Profile", Default: "web", Options: []ui.Option{
				{Value: "web", Label: "Web"}, {Value: "panel", Label: "Panel"},
			}})
			return preparedInstallPlan{}, err
		},
	}
	defer session.stop()
	m := &installWizard{session: session}
	m.Update(m.Init()())
	m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_, next := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(next())
	_, back := m.Update(tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl})
	m.Update(back())
	if m.selection.Cursor() != 1 {
		t.Fatalf("returning cursor = %d, want panel", m.selection.Cursor())
	}
	_, next = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m.Update(next())
	_, quit := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	_, err := session.result()
	if quit == nil || !errors.Is(err, ui.ErrPromptCancelled) {
		t.Fatalf("Enter on the default review action should cancel, got %v", err)
	}
}

func TestInstallWizardRejectsInvalidInputInPlace(t *testing.T) {
	m := &installWizard{session: &installSession{}}
	m.Update(installPage{question: ui.Question{Name: "DOMAIN", Text: "Domain", Validate: func(string) error {
		return errors.New("invalid domain")
	}}})
	_, next := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if next != nil || m.validation == nil || len(m.session.saved) != 0 {
		t.Fatal("invalid value advanced the wizard")
	}
}

func TestInstallWizardDoesNotRestoreInvalidInput(t *testing.T) {
	q := ui.Question{Name: "DOMAIN", Text: "Domain", Default: "new.example.com", Validate: func(value string) error {
		if value != "new.example.com" {
			return errors.New("invalid domain")
		}
		return nil
	}}
	key := installQuestionKey{name: q.Name, occurrence: 1}
	m := &installWizard{session: &installSession{saved: map[installQuestionKey][]string{key: {"old.example.com"}}}}
	m.Update(installPage{question: q, key: key})
	if got := m.input.Value(); got != "new.example.com" {
		t.Fatalf("domain after the context changed = %q, want new.example.com", got)
	}
}

func TestInstallSessionDoesNotRestoreAnswerFromDifferentScope(t *testing.T) {
	q := ui.Question{Name: "VERSION", Scope: "mysql", Text: "Version", Default: "8.4", Options: []ui.Option{
		{Value: "8.4", Label: "8.4"}, {Value: "8.0", Label: "8.0"},
	}}
	session := &installSession{
		page: installPage{question: q, key: installQuestionKey{name: q.Name, scope: q.Scope, occurrence: 1}},
		saved: map[installQuestionKey][]string{
			{name: q.Name, scope: "mariadb", occurrence: 1}: {"8.0"},
		},
	}
	if got := session.defaults(); !slices.Equal(got, []string{"8.4"}) {
		t.Fatalf("mysql version defaults = %v, want [8.4]", got)
	}
}

func TestInstallSessionRebuildsPlanAfterProfileChange(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"etc/os-release":                        "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		"var/cache/meow-lemp/php.ubuntu24.rows": "8.4|false|2030-12-31|2024-11-21|y\n8.3|false|2030-12-31|2023-11-23|y\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runner := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "systemctl":
			if slices.Equal(c.Args, []string{"--version"}) {
				return sys.Result{}, nil
			}
		}
		t.Errorf("planning ran an unexpected command: %v", c)
		return sys.Result{}, errors.New("unexpected command")
	}}
	host := testHost(root, map[string]string{"MEOW_DB_ENGINE": "none"}, true, runner)
	e, err := newCLIEnvWithHost(NewRootWith(io.Discard, io.Discard, host), host)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.stack.EnsureDistro(); err != nil {
		t.Fatal(err)
	}
	s := e.newInstallSession(false)
	defer s.stop()
	submit := func(value string) {
		t.Helper()
		next, err := s.submit([]string{value})
		if err != nil {
			t.Fatal(err)
		}
		if next != nil {
			s.page = next()
		}
		if s.page.err != nil {
			t.Fatal(s.page.err)
		}
	}

	s.page = s.restart(nil)()
	if got := s.page.question.Name; got != "INSTALL_PROFILE" {
		t.Fatalf("first prompt = %q, want INSTALL_PROFILE", got)
	}
	submit("panel")
	if got := s.page.question.Name; got != "PANEL_DOMAIN" {
		t.Fatalf("panel prompt = %q, want PANEL_DOMAIN", got)
	}
	submit("panel.example.com")
	submit("http")
	submit("operator")
	submit("set")
	const password = "sufficient-test-password"
	if !s.page.question.Secret {
		t.Fatal("panel password prompt is not masked")
	}
	submit(password)
	if _, err := s.submit([]string{"mismatched-confirmation"}); err == nil {
		t.Fatal("password mismatch should keep the confirmation prompt open")
	}
	submit(password)
	if strings.Contains(s.page.review, password) {
		t.Fatal("password was exposed in the install review")
	}
	if s.page.plan == nil || len(s.page.plan.extras) != 1 {
		t.Fatal("panel plan was missing from review")
	}
	if _, err := s.result(); !errors.Is(err, ui.ErrPromptCancelled) {
		t.Fatalf("plan available before approval: %v", err)
	}
	for len(s.page.path) > 0 {
		s.page = s.back()()
	}
	submit("web")
	submit("apply")
	plan, err := s.result()
	if err != nil || len(plan.extras) != 0 || plan.core.DBEngine != "none" {
		t.Fatalf("approved web plan = %+v, error = %v", plan, err)
	}
}

func TestInstallSessionCancelReleasesPlannerWaitingForAnswer(t *testing.T) {
	finished := make(chan error, 1)
	s := &installSession{
		ctx: context.Background(),
		prepare: func(_ context.Context, present func(ui.Question) ([]string, error), _ installSections) (preparedInstallPlan, error) {
			_, err := present(ui.Question{Name: "PROFILE"})
			finished <- err
			return preparedInstallPlan{}, err
		},
	}
	s.page = s.restart(nil)()
	s.stop()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("planner error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("planner remained blocked after cancellation")
	}
	if _, err := s.result(); !errors.Is(err, ui.ErrPromptCancelled) {
		t.Fatalf("cancelled session returned %v", err)
	}
}

func TestInstallSessionRevalidatesConfirmedAnswersWhenGoingBack(t *testing.T) {
	version := "8.0"
	s := &installSession{
		ctx: context.Background(),
		prepare: func(_ context.Context, present func(ui.Question) ([]string, error), _ installSections) (preparedInstallPlan, error) {
			_, err := present(ui.Question{Name: "DB_VERSION", Default: version, Options: []ui.Option{{Value: version}}})
			if err == nil {
				_, err = present(ui.Question{Name: "DOMAIN"})
			}
			return preparedInstallPlan{}, err
		},
	}
	defer s.stop()
	s.page = s.restart(nil)()
	for _, value := range []string{"8.0", "example.com"} {
		next, err := s.submit([]string{value})
		if err != nil {
			t.Fatal(err)
		}
		s.page = next()
	}
	version = "8.4"
	s.page = s.back()()
	if got := s.page.question.Name; got != "DB_VERSION" {
		t.Fatalf("back after version disappeared showed %q, want DB_VERSION", got)
	}
	if got := s.defaults(); !slices.Equal(got, []string{"8.4"}) {
		t.Fatalf("defaults for changed options = %v, want [8.4]", got)
	}
}

func TestInstallReviewRechecksDNSWithoutRestartingPlanner(t *testing.T) {
	const domain = "panel.example.com"
	public := panel.InstallOptions{Domain: "http.example.com", HTTP: true}
	manager := panel.Manager{Layout: nginx.At(t.TempDir())}
	publicAccess, err := manager.PlanAccess(public)
	if err != nil {
		t.Fatal(err)
	}
	original := preparedInstallPlan{extras: preparedInstallExtras{
		{name: "panel", panel: &preparedPanel{
			InstallOptions: panel.InstallOptions{Domain: domain, AdminPass: "private-password"},
		}},
		{name: "panel", panel: &preparedPanel{
			InstallOptions: public, access: publicAccess,
		}},
	}}
	calls := 0
	s := &installSession{
		page: installPage{plan: &original},
		dns: &installPanelDNS{refresh: func(p preparedPanel) preparedPanel {
			calls++
			if p.Domain != domain {
				t.Fatalf("unexpected DNS check for %s", p.Domain)
			}
			p.dns = &certbot.DNSPreflight{Problems: []string{"A record differs"}}
			return p
		}},
	}
	page := s.runReviewAction("r")()
	if calls != 1 || page.plan.extras[0].panel.dns == nil ||
		original.extras[0].panel.dns != nil ||
		page.plan.extras[0].panel.AdminPass != "private-password" {
		t.Fatal("DNS refresh did not preserve the prepared plan")
	}
}

func TestInstallReviewEditPreservesUnrelatedAnswers(t *testing.T) {
	questions := []ui.Question{
		{Name: "INSTALL_PROFILE"},
		{Name: "PHP_CHOICE", Section: installSectionPHP},
		{Name: "PANEL_DOMAIN", Section: installSectionPanel},
		{Name: "UPGRADE_PACKAGES", Section: installSectionSystem},
	}
	answers := []string{"panel", "8.3", "panel.example.com", "skip"}
	var path []installAnswer
	for i, question := range questions {
		path = append(path, installAnswer{
			key:     installQuestionKey{name: question.Name, occurrence: 1},
			section: question.Section, values: []string{answers[i]},
		})
	}
	s := &installSession{ctx: context.Background(),
		prepare: func(_ context.Context, present func(ui.Question) ([]string, error), _ installSections) (preparedInstallPlan, error) {
			for _, question := range questions {
				if _, err := present(question); err != nil {
					return preparedInstallPlan{}, err
				}
			}
			return preparedInstallPlan{}, nil
		},
		page: installPage{plan: &preparedInstallPlan{}, path: path},
	}
	defer s.stop()
	if got := len(s.reviewActions()); got != 3 {
		t.Fatalf("got %d review actions, want 3", got)
	}
	if s.runReviewAction("r") != nil {
		t.Fatal("DNS recheck was executable with no HTTPS panel")
	}
	s.page = s.runReviewAction("p")()
	if s.page.question.Name != "PHP_CHOICE" {
		t.Fatalf("editing PHP showed %q", s.page.question.Name)
	}
	if len(s.reviewActions()) != 0 {
		t.Fatal("review actions remain available outside review")
	}
	next, err := s.submit([]string{"8.4"})
	if err != nil {
		t.Fatal(err)
	}
	page := next()
	if page.plan == nil || len(page.path) != 4 || page.path[2].values[0] != "panel.example.com" {
		t.Fatalf("expected review with prior panel choice, got %#v", page)
	}
}

func TestInstallViewCentersWithoutDiscardingScrollback(t *testing.T) {
	got := centerInstallView("Install\nPHP", 11, 6)
	if want := "\n\n  Install\n  PHP"; got != want {
		t.Fatalf("centered view = %q, want %q", got, want)
	}
	if got := centerInstallView("PHP\nReview", 4, 1); got != "PHP\nReview" {
		t.Fatalf("tight layout unexpectedly padded: %q", got)
	}
	wizard := &installWizard{session: &installSession{}, busy: true, width: 80, height: 24}
	if !wizard.View().AltScreen {
		t.Fatal("wizard should preserve the normal screen in the alternate buffer")
	}
}
