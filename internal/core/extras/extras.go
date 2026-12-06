//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/extras.sh)

// Package extras parses, selects, and runs optional add-ons offered at the end
// of `meow install` (port of init/lib/extras.sh).
package extras

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/prompt"
	"meow/internal/core/ui"
)

// All lists every supported optional extra in prompt order.
var All = []string{"pma", "composer", "wp", "laravel", "certbot", "panel"}

// Hooks provides the callbacks executed by Run for each selected extra.
type Hooks struct {
	UI       *ui.UI
	Prompter *prompt.Prompter
	PMA      func(context.Context) error
	Composer func(context.Context) error
	Certbot  func(context.Context) error
	WP       func(ctx context.Context, domain string) error
	Laravel  func(ctx context.Context, domain string) error
	Panel    func(ctx context.Context, domain string) error
}

// Parse splits raw on commas (case-insensitive) and validates every entry
// against All.
func Parse(raw string) ([]string, error) {
	var out []string
	for _, part := range strings.Split(strings.ToLower(raw), ",") {
		x := strings.TrimSpace(part)
		if x == "" {
			continue
		}
		if !slices.Contains(All, x) {
			return nil, fmt.Errorf("Unknown extra '%s'. Choose from: %s", x, strings.Join(All, " "))
		}
		out = append(out, x)
	}
	return out, nil
}

// Select returns the extras selected via MEOW_EXTRAS, MEOW_YES, or interactive
// AskYN prompts for each entry in All.
func Select(p *prompt.Prompter, getenv func(string) string) ([]string, error) {
	if getenv == nil {
		if p != nil && p.Getenv != nil {
			getenv = p.Getenv
		} else {
			getenv = func(string) string { return "" }
		}
	}
	if raw := getenv("MEOW_EXTRAS"); raw != "" {
		return Parse(raw)
	}
	if getenv("MEOW_YES") == "1" {
		return nil, nil
	}
	if p == nil {
		return nil, prompt.ErrNoInput
	}
	var out []string
	for _, x := range All {
		ok, err := p.AskYN("EXTRA_"+strings.ToUpper(x), "Install extra: "+x+"?", false)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, x)
		}
	}
	return out, nil
}

// Run executes each extra in list using the callbacks in hooks.
func Run(ctx context.Context, list []string, hooks Hooks) error {
	for _, x := range list {
		if err := ctx.Err(); err != nil {
			return err
		}
		if hooks.UI != nil {
			hooks.UI.Title("Extra: " + x)
		}
		switch x {
		case "pma", "composer":
			fn := hooks.PMA
			if x == "composer" {
				fn = hooks.Composer
			}
			if fn == nil {
				return fmt.Errorf("extra %s hook is not configured", x)
			}
			if err := fn(ctx); err != nil {
				return err
			}
		case "certbot":
			if hooks.UI != nil && hooks.UI.DrySkip("install certbot") {
				continue
			}
			if hooks.Certbot == nil {
				return fmt.Errorf("extra %s hook is not configured", x)
			}
			if err := hooks.Certbot(ctx); err != nil {
				return err
			}
		case "wp", "laravel", "panel":
			if err := runDomainExtra(ctx, x, hooks); err != nil {
				return err
			}
		default:
			return fmt.Errorf("Unknown extra '%s'. Choose from: %s", x, strings.Join(All, " "))
		}
	}
	return nil
}

func runDomainExtra(ctx context.Context, x string, hooks Hooks) error {
	var fn func(context.Context, string) error
	switch x {
	case "wp":
		fn = hooks.WP
	case "laravel":
		fn = hooks.Laravel
	case "panel":
		fn = hooks.Panel
	}
	if fn == nil {
		return fmt.Errorf("extra %s hook is not configured", x)
	}
	if hooks.Prompter == nil {
		return prompt.ErrNoInput
	}
	upper := strings.ToUpper(x)
	domain, err := hooks.Prompter.Ask(upper+"_DOMAIN", "Domain for "+x, "")
	if err != nil {
		return err
	}
	if domain == "" {
		return fmt.Errorf("A domain is required for %s (set MEOW_%s_DOMAIN).", x, upper)
	}
	return fn(ctx, domain)
}
