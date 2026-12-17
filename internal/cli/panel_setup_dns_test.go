package cli

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/nginx"
	"meow/internal/core/stack/panel"
	"meow/internal/core/ui"
)

func TestPanelDNSReviewEditsInvalidDomainAndRechecks(t *testing.T) {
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
	var out bytes.Buffer
	prompter := &ui.Prompter{
		UI:     ui.New(ui.Options{Out: &out, Err: &out}),
		In:     strings.NewReader("1\nblog.example.com\n Panel.Example.Com \n2\n"),
		Getenv: func(string) string { return "" },
	}
	cache := &installPanelDNS{lookup: live}
	got, err := cache.review().review(context.Background(), prompter, preview, planAccess)
	if err != nil || got.Domain != corrected || !got.access.NeedsCertificate() || got.DeferHTTPS {
		t.Fatalf("edited panel review = %+v, err = %v", got, err)
	}
	transcript := out.String()
	for _, want := range []string{
		"Panel DNS needs changes",
		"A record is 192.0.2.1 but this server is 192.0.2.2",
		"domain is already selected for WordPress",
		"Could not verify panel DNS",
		corrected,
	} {
		if !strings.Contains(transcript, want) {
			t.Errorf("transcript missing %q:\n%s", want, transcript)
		}
	}
	if !slices.Equal(lookups, []string{original, corrected, corrected}) {
		t.Fatalf("unexpected lookups: %v", lookups)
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
	var out bytes.Buffer
	p := &ui.Prompter{
		UI:     ui.New(ui.Options{Out: &out, Err: &out}),
		In:     strings.NewReader("3\n"),
		Getenv: func(string) string { return "" },
	}
	dns := certbot.DNSPreflight{Unverified: []string{"could not verify the server's public address for A records"}}
	got, err := (panelDNSReview{lookup: func(context.Context, string) certbot.DNSPreflight { return dns }}).review(context.Background(), p, preview, nil)
	if err != nil || !got.DeferHTTPS || got.HTTP || !got.access.NeedsCertificate() || got.dns == nil {
		t.Fatalf("deferred HTTPS review = %+v, err = %v", got, err)
	}
	if !strings.Contains(out.String(), "Choose [2]:") {
		t.Fatalf("DNS action menu did not default to Recheck DNS (option 2):\n%s", out.String())
	}
	cache := &installPanelDNS{lookup: func(context.Context, string) certbot.DNSPreflight {
		return certbot.DNSPreflight{}
	}}
	plan := preparedInstallPlan{extras: preparedInstallExtras{
		{name: "panel", panel: &got},
	}}
	refreshed := cache.refreshReview(context.Background(), plan)
	got = *refreshed.extras[0].panel
	if !got.DeferHTTPS || len(got.dns.Unverified) > 0 {
		t.Fatalf("refresh should update DNS status while retaining the defer choice: %+v", got)
	}
}
