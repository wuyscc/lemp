package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/ui"
)

func TestPanelDNSReviewKeepsEditedDomainWhenPlannerReplays(t *testing.T) {
	const original, corrected = "wrong.example.com", "panel.example.com"
	manager := panel.Manager{Layout: nginx.At(t.TempDir())}
	planAccess := func(domain string) (panel.AccessPlan, error) {
		if domain == "blog.example.com" {
			return panel.AccessPlan{}, errors.New("domain is already selected for WordPress")
		}
		return manager.PlanAccess(panel.InstallOptions{Domain: domain})
	}
	access, err := planAccess(original)
	if err != nil {
		t.Fatal(err)
	}
	preview := preparedPanel{InstallOptions: panel.InstallOptions{Domain: original}, access: access}
	cache := &installPanelDNS{}
	var lookups []string
	live := func(_ context.Context, domain string) certbot.DNSPreflight {
		lookups = append(lookups, domain)
		switch len(lookups) {
		case 1:
			return certbot.DNSPreflight{Problems: []string{"A record is 192.0.2.1 but this server is 192.0.2.2"}}
		case 2:
			return certbot.DNSPreflight{Unverified: []string{"DNS lookup failed for " + corrected}}
		default:
			return certbot.DNSPreflight{}
		}
	}
	for attempt := range 3 {
		var seen []string
		prompter := &ui.Prompter{Getenv: func(string) string { return "" }, Present: func(q ui.Question) ([]string, error) {
			seen = append(seen, q.Name)
			switch len(seen) {
			case 1:
				if !strings.Contains(q.Text, "Panel DNS needs changes") || !strings.Contains(q.Text, "A record is 192.0.2.1 but this server is 192.0.2.2") {
					t.Fatalf("mismatch does not explain the record: %q", q.Text)
				}
				wizard := &installWizard{session: &installSession{}, title: "Set up this server"}
				wizard.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
				wizard.Update(installPage{question: q})
				view := wizard.View()
				assertWizardFrameFits(t, view, 40, 10)
				if !strings.Contains(view.Content, "192.0.2.2") || !strings.Contains(view.Content, "> Recheck DNS") {
					t.Fatalf("narrow terminal hid the expected address or action: %q", view.Content)
				}
				return []string{"edit"}, nil
			case 2:
				if err := q.Validate("blog.example.com"); err == nil {
					t.Fatal("editing panel DNS accepted another selected domain")
				}
				return []string{" Panel.Example.Com "}, nil
			case 3:
				if !strings.Contains(q.Text, "Could not verify panel DNS") || !strings.Contains(q.Text, corrected) {
					t.Fatalf("unverified result does not identify domain and reason: %q", q.Text)
				}
				answer := []string{"recheck"}
				if attempt == 2 {
					if q.OnSubmit == nil {
						t.Fatal("DNS recheck has no fresh submission handler")
					}
					q.OnSubmit(answer)
				}
				return answer, nil
			default:
				t.Fatalf("unexpected DNS prompt: %s", q.Name)
				return nil, nil
			}
		}}
		got, err := reviewPanelDNS(context.Background(), prompter, preview, cache.lookupAttempt(live), planAccess)
		if err != nil || got.Domain != corrected || !got.access.NeedsCertificate() || got.DeferHTTPS {
			t.Fatalf("edited panel review = %+v, err = %v", got, err)
		}
		if !slices.Equal(seen, []string{"PANEL_DNS_ACTION", "PANEL_DNS_DOMAIN", "PANEL_DNS_ACTION"}) {
			t.Fatalf("unexpected DNS decision sequence: %v", seen)
		}
		want := []string{original, corrected, corrected}
		if attempt == 2 {
			want = append(want, corrected)
		}
		if !slices.Equal(lookups, want) {
			t.Fatalf("unexpected lookups after attempt %d: %v", attempt+1, lookups)
		}
	}
}

func TestPanelDNSReviewCanContinueWithHTTPSPending(t *testing.T) {
	manager := panel.Manager{Layout: nginx.At(t.TempDir())}
	opts := panel.InstallOptions{Domain: "panel.example.com"}
	access, err := manager.PlanAccess(opts)
	if err != nil {
		t.Fatal(err)
	}
	preview := preparedPanel{InstallOptions: opts, access: access}
	var menu ui.Question
	p := &ui.Prompter{Getenv: func(string) string { return "" }, Present: func(q ui.Question) ([]string, error) {
		menu = q
		return []string{"defer"}, nil
	}}
	dns := certbot.DNSPreflight{Unverified: []string{"could not verify the server's public address for A records"}}
	got, err := reviewPanelDNS(context.Background(), p, preview, panelDNSReview{lookup: func(context.Context, string) certbot.DNSPreflight { return dns }}, nil)
	if err != nil || !got.DeferHTTPS || got.HTTP || !got.access.NeedsCertificate() || got.dns == nil || menu.Default != "recheck" {
		t.Fatalf("deferred HTTPS review = %+v, default = %q, err = %v", got, menu.Default, err)
	}
	cache := &installPanelDNS{}
	refreshed := got
	refreshed.dns = &certbot.DNSPreflight{}
	cache.recordReview(refreshed)
	plan := &preparedInstallPlan{extras: preparedInstallExtras{
		{name: "panel", panel: &got},
	}}
	cache.applyReview(plan)
	got = *plan.extras[0].panel
	if !got.DeferHTTPS || len(got.dns.Unverified) > 0 {
		t.Fatalf("refresh should update DNS status while retaining the defer choice: %+v", got)
	}
}
