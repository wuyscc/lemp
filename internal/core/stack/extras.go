//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/extras.sh)

// Package extras parses, selects, and runs optional add-ons offered at the end
// of `meow install` (port of init/lib/extras.sh).
package stack

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/ui"
)

// extraPrompts maps each optional extra to its interactive confirmation prompt.
var extraPrompts = map[string]string{
	"pma":      "Install phpMyAdmin (web database manager)?",
	"composer": "Install Composer (PHP package manager)?",
	"wp":       "Install a WordPress site?",
	"laravel":  "Install a Laravel site?",
	"certbot":  "Install Certbot (Let's Encrypt SSL)?",
	"panel":    "Install lemp-panel (web control panel)?",
}
// AllExtras lists every supported optional extra in prompt order.
var AllExtras = []string{"pma", "composer", "wp", "laravel", "certbot", "panel"}

// ExtrasTarget executes individual optional extras during RunExtras.
type ExtrasTarget interface {
	InstallPMA(ctx context.Context) error
	InstallComposer(ctx context.Context, phpVer string) error
	InstallCertbot(ctx context.Context) error
	InstallWP(ctx context.Context, domain, phpVer string) error
	InstallLaravel(ctx context.Context, domain, phpVer string) error
	InstallPanel(ctx context.Context, domain string) error
}

// ParseExtras splits raw on commas (case-insensitive) and validates every entry
// against AllExtras.
func ParseExtras(raw string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(strings.ToLower(raw), ",") {
		x := strings.TrimSpace(part)
		if x == "" {
			continue
		}
		if !slices.Contains(AllExtras, x) {
			return nil, fmt.Errorf("Unknown extra '%s'. Choose from: %s", x, strings.Join(AllExtras, " "))
		}
		out = append(out, x)
	}
	return out, nil
}

// SelectExtras returns the extras selected via MEOW_EXTRAS, MEOW_YES, or interactive
// AskYN prompts for each entry in AllExtras.
func SelectExtras(p *ui.Prompter, getenv func(string) string) ([]string, error) {
	if getenv == nil {
		if p != nil && p.Getenv != nil {
			getenv = p.Getenv
		} else {
			getenv = func(string) string { return "" }
		}
	}
	if raw := getenv("MEOW_EXTRAS"); raw != "" {
		return ParseExtras(raw)
	}
	if getenv("MEOW_YES") == "1" {
		return nil, nil
	}
	if p == nil {
		return nil, ui.ErrNoInput
	}
	fullEdition := getenv("MEOW_EDITION") == "full"
	var out []string
	for _, x := range AllExtras {
		if x == "panel" && fullEdition && getenv("MEOW_EXTRA_PANEL") == "" {
			out = append(out, x)
			continue
		}
		prompt := extraPrompts[x]
		if prompt == "" {
			prompt = "Install extra: " + x + "?"
		}
		ok, err := p.AskYN("EXTRA_"+strings.ToUpper(x), prompt, false)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, x)
		}
	}
	return out, nil
}

// RunExtras executes each extra in list against target.
func RunExtras(ctx context.Context, list []string, phpVer string, u *ui.UI, p *ui.Prompter, target ExtrasTarget) error {
	for _, x := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		if u != nil {
			u.Title("Extra: " + x)
		}
		switch x {
		case "pma":
			if target == nil {
				return fmt.Errorf("extra %s target is not configured", x)
			}
			if err := target.InstallPMA(ctx); err != nil {
				return err
			}
		case "composer":
			if target == nil {
				return fmt.Errorf("extra %s target is not configured", x)
			}
			if err := target.InstallComposer(ctx, phpVer); err != nil {
				return err
			}
		case "certbot":
			if u != nil && u.DrySkip("install certbot") {
				continue
			}
			if target == nil {
				return fmt.Errorf("extra %s target is not configured", x)
			}
			if err := target.InstallCertbot(ctx); err != nil {
				return err
			}
		case "wp", "laravel", "panel":
			if err := runDomainExtra(ctx, x, phpVer, p, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("Unknown extra '%s'. Choose from: %s", x, strings.Join(AllExtras, " "))
		}
	}
	return nil
}

func runDomainExtra(ctx context.Context, x, phpVer string, p *ui.Prompter, target ExtrasTarget) error {
	if target == nil {
		return fmt.Errorf("extra %s target is not configured", x)
	}
	if p == nil {
		return ui.ErrNoInput
	}
	upper := strings.ToUpper(x)
	domain, err := p.Ask(upper+"_DOMAIN", "Domain for "+x, "")
	if err != nil {
		return err
	}
	if domain == "" {
		return fmt.Errorf("A domain is required for %s (set MEOW_%s_DOMAIN).", x, upper)
	}
	switch x {
	case "wp":
		return target.InstallWP(ctx, domain, phpVer)
	case "laravel":
		return target.InstallLaravel(ctx, domain, phpVer)
	case "panel":
		return target.InstallPanel(ctx, domain)
	default:
		return fmt.Errorf("Unknown extra '%s'. Choose from: %s", x, strings.Join(AllExtras, " "))
	}
}
