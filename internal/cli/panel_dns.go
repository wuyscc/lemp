package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/panel"
	"meow/internal/core/ui"
)

type panelDNSLookup func(context.Context, string) certbot.DNSPreflight

type panelDNSReview struct {
	lookup  panelDNSLookup
	recheck func(context.Context, string)
}

// review keeps address checks ahead of ACME and credential questions.
// The access plan is rebuilt on a domain edit, including any existing TLS.
func (review panelDNSReview) review(ctx context.Context, p *ui.Prompter, preview preparedPanel, planAccess func(string) (panel.AccessPlan, error)) (preparedPanel, error) {
	if preview.continueDNS != "" {
		return preview, nil
	}
	for preview.access.NeedsCertificate() {
		dns := review.lookup(ctx, preview.Domain)
		if err := ctx.Err(); err != nil {
			return preparedPanel{}, err
		}
		preview.dns = &dns
		status, details := panelDNSStatus(dns)
		if len(details) == 0 {
			return preview, nil
		}
		domain := preview.Domain
		domainPrompt := scopedInstallPrompt(p, domain)
		if review.recheck != nil && domainPrompt.Present != nil {
			present := domainPrompt.Present
			domainPrompt.Present = func(q ui.Question) ([]string, error) {
				q.OnSubmit = func(answer []string) {
					if slices.Equal(answer, []string{"recheck"}) {
						review.recheck(ctx, domain)
					}
				}
				return present(q)
			}
		}
		question := strings.Join(append([]string{status + " for " + preview.Domain}, details...), "\n")
		action, err := domainPrompt.Choose("PANEL_DNS_ACTION", question, "recheck", []ui.Option{
			{Value: "edit", Label: "Edit domain"},
			{Value: "recheck", Label: "Recheck DNS"},
			{Value: "defer", Label: "Continue with HTTPS pending"},
		})
		if err != nil {
			return preparedPanel{}, err
		}
		switch action {
		case "recheck":
			continue
		case "edit":
			domain, access, err := editPanelDNSDomain(scopedInstallPrompt(p, domain), domain, planAccess)
			if err != nil {
				return preparedPanel{}, err
			}
			preview.Domain, preview.access, preview.dns = domain, access, nil
		case "defer":
			preview.DeferHTTPS = true
			return preview, nil
		default:
			return preparedPanel{}, fmt.Errorf("invalid panel DNS action %q", action)
		}
	}
	return preview, nil
}

func editPanelDNSDomain(p *ui.Prompter, current string, planAccess func(string) (panel.AccessPlan, error)) (string, panel.AccessPlan, error) {
	normalize := func(raw string) string { return strings.ToLower(strings.TrimSpace(raw)) }
	validate := func(raw string) error {
		_, err := planAccess(normalize(raw))
		return err
	}
	for {
		raw, err := p.AskValidated("PANEL_DNS_DOMAIN", "Control panel domain", current, validate)
		if err != nil {
			return "", panel.AccessPlan{}, err
		}
		domain := normalize(raw)
		access, err := planAccess(domain)
		if err == nil || p.Present != nil || p.Getenv("MEOW_PANEL_DNS_DOMAIN") != "" {
			return domain, access, err
		}
		p.UI.Warn("%v", err)
	}
}

func panelDNSStatus(dns certbot.DNSPreflight) (string, []string) {
	if len(dns.Problems) > 0 {
		details := append([]string{}, dns.Problems...)
		return "Panel DNS needs changes", append(details, dns.Unverified...)
	}
	if len(dns.Unverified) > 0 {
		return "Could not verify panel DNS", dns.Unverified
	}
	return "Panel DNS matches the server's public addresses", nil
}

// observe adds display-only DNS for standalone setup or a preset DNS override.
// A replay uses the same read as an interactive DNS question.
func (review panelDNSReview) observe(ctx context.Context, preview preparedPanel, standalone bool) preparedPanel {
	if preview.access.NeedsCertificate() && (standalone || preview.continueDNS != "") {
		report := review.lookup(ctx, preview.Domain)
		preview.dns = &report
	}
	return preview
}

// installPanelDNS holds read-only observations for one installer session, so
// replaying the planner cannot skip answers when DNS changes halfway through.
// A deliberate review refresh supplies the display observation separately.
type installPanelDNS struct {
	lookup   panelDNSLookup
	observed map[string][]certbot.DNSPreflight
	reviewed map[string]certbot.DNSPreflight
}

func (d *installPanelDNS) lookupAttempt() panelDNSReview {
	visits := map[string]int{}
	lookup := func(ctx context.Context, domain string) certbot.DNSPreflight {
		i := visits[domain]
		visits[domain]++
		if i < len(d.observed[domain]) {
			result := d.observed[domain][i]
			return result
		}
		result := d.lookup(ctx, domain)
		if ctx.Err() == nil && i == len(d.observed[domain]) {
			if d.observed == nil {
				d.observed = make(map[string][]certbot.DNSPreflight)
			}
			d.observed[domain] = append(d.observed[domain], result)
		}
		return result
	}
	return panelDNSReview{
		lookup: lookup,
		recheck: func(ctx context.Context, domain string) {
			if ctx.Err() != nil {
				return
			}
			if observations := d.observed[domain]; visits[domain] < len(observations) {
				d.observed[domain] = observations[:visits[domain]]
			}
			delete(d.reviewed, domain)
		},
	}
}

func (d *installPanelDNS) applyReview(plan preparedInstallPlan) preparedInstallPlan {
	return withPanelDNS(plan, func(domain string) (certbot.DNSPreflight, bool) {
		result, ok := d.reviewed[domain]
		return result, ok
	})
}

func (d *installPanelDNS) canRefresh(plan preparedInstallPlan) bool {
	return d.lookup != nil && slices.ContainsFunc(plan.extras, func(extra preparedInstallExtra) bool {
		return extra.panel != nil && extra.panel.access.NeedsCertificate()
	})
}

// refreshReview updates the displayed observation without changing the answer
// to a DNS question or the approved access mode.
func (d *installPanelDNS) refreshReview(ctx context.Context, plan preparedInstallPlan) preparedInstallPlan {
	return withPanelDNS(plan, func(domain string) (certbot.DNSPreflight, bool) {
		result := d.lookup(ctx, domain)
		if ctx.Err() != nil {
			return certbot.DNSPreflight{}, false
		}
		if d.reviewed == nil {
			d.reviewed = make(map[string]certbot.DNSPreflight)
		}
		d.reviewed[domain] = result
		return result, true
	})
}

func withPanelDNS(plan preparedInstallPlan, observation func(string) (certbot.DNSPreflight, bool)) preparedInstallPlan {
	var updated preparedInstallExtras
	for i, extra := range plan.extras {
		if extra.panel == nil || !extra.panel.access.NeedsCertificate() {
			continue
		}
		if result, ok := observation(extra.panel.Domain); ok {
			if updated == nil {
				updated = slices.Clone(plan.extras)
			}
			preview := *extra.panel
			preview.dns = &result
			updated[i].panel = &preview
		}
	}
	if updated != nil {
		plan.extras = updated
	}
	return plan
}

func (d *installPanelDNS) reset() {
	d.observed, d.reviewed = nil, nil
}
