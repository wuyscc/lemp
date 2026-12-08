//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/extras.sh)

// Package extras parses, selects, and runs optional add-ons offered at the end
// of `meow install` (port of init/lib/extras.sh).
package stack

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/stack/site"
	"meow/internal/core/ui"
)

// extraPrompts maps each optional extra to its interactive confirmation prompt.
var extraPrompts = map[string]string{
	"pma":      "Install phpMyAdmin (web database manager)?",
	"composer": "Install Composer (PHP package manager)?",
	"wp":       "Install a WordPress site?",
	"laravel":  "Install a Laravel site?",
	"certbot":  "Install Certbot (Let's Encrypt SSL)?",
	"panel":    "Install meow-panel (web control panel)?",
}

// AllExtras lists every supported optional extra in prompt order.
var AllExtras = []string{"pma", "composer", "wp", "laravel", "certbot", "panel"}

// ExtrasTarget executes individual optional extras during RunExtras.
type ExtrasTarget interface {
	InstallPMA(ctx context.Context, domain string) error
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
			return nil, unknownExtra(x)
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

// PreparedExtra describes one selected extra and its domain, if it has one.
type PreparedExtra struct {
	Name   string
	Domain string
}

// PreparedExtras holds validated choices in installation order.
type PreparedExtras struct {
	choices []PreparedExtra
}

// Choices returns a copy for display.
func (p PreparedExtras) Choices() []PreparedExtra {
	return slices.Clone(p.choices)
}

func unknownExtra(name string) error {
	return fmt.Errorf("Unknown extra '%s'. Choose from: %s", name, strings.Join(AllExtras, " "))
}

// PrepareExtras gathers and validates the inputs for all selected extras.
func PrepareExtras(list []string, p *ui.Prompter) (PreparedExtras, error) {
	choices := make([]PreparedExtra, 0, len(list))
	serverNames := make(map[string]PreparedExtra)
	for _, name := range list {
		if !slices.Contains(AllExtras, name) {
			return PreparedExtras{}, unknownExtra(name)
		}
		choice := PreparedExtra{Name: name}
		switch name {
		case "wp", "laravel", "panel", "pma":
			if p == nil {
				return PreparedExtras{}, ui.ErrNoInput
			}
			upper := strings.ToUpper(name)
			raw, err := p.AskQuestion(ui.Question{Name: upper + "_DOMAIN", Text: "Domain for " + name, Section: name, Validate: func(raw string) error {
				if !site.ValidDomain(strings.ToLower(strings.TrimSpace(raw))) {
					return fmt.Errorf("Enter a valid domain, such as panel.example.com")
				}
				return nil
			}})
			if err != nil {
				return PreparedExtras{}, err
			}
			choice.Domain = strings.ToLower(strings.TrimSpace(raw))
			if choice.Domain == "" {
				return PreparedExtras{}, fmt.Errorf("A domain is required for %s (set MEOW_%s_DOMAIN).", name, upper)
			}
			if !site.ValidDomain(choice.Domain) {
				return PreparedExtras{}, fmt.Errorf("invalid domain for %s: %q", name, raw)
			}
			names := []string{choice.Domain}
			// The WordPress and Laravel vhosts also serve a www alias.
			if name != "panel" && name != "pma" {
				names = append(names, "www."+choice.Domain)
			}
			for _, serverName := range names {
				if previous, exists := serverNames[serverName]; exists {
					return PreparedExtras{}, fmt.Errorf("server name %q conflicts between %s (%s) and %s (%s)",
						serverName, previous.Name, previous.Domain, choice.Name, choice.Domain)
				}
				serverNames[serverName] = choice
			}
		}
		choices = append(choices, choice)
	}
	return PreparedExtras{choices: choices}, nil
}

// ExtraFailure identifies the extra that failed to install.
type ExtraFailure struct {
	Extra  string
	Domain string
	Err    error
}

func (e *ExtraFailure) Error() string {
	if e.Domain != "" {
		return fmt.Sprintf("install extra %s for %s: %v", e.Extra, e.Domain, e.Err)
	}
	return fmt.Sprintf("install extra %s: %v", e.Extra, e.Err)
}

func (e *ExtraFailure) Unwrap() error {
	return e.Err
}

// Run installs the prepared choices without prompting and stops on failure.
func (p PreparedExtras) Run(ctx context.Context, phpVer string, u *ui.UI, target ExtrasTarget) error {
	for _, choice := range p.choices {
		if err := ctx.Err(); err != nil {
			return err
		}
		if u != nil {
			u.Title("Extra: " + choice.Name)
		}
		if choice.Name == "certbot" && u != nil && u.DrySkip("install certbot") {
			continue
		}
		if err := choice.install(ctx, phpVer, target); err != nil {
			return &ExtraFailure{Extra: choice.Name, Domain: choice.Domain, Err: err}
		}
		if u != nil && !u.DryRun() {
			u.OK("Installed %s", choice.Name)
		}
	}
	return nil
}

func (e PreparedExtra) install(ctx context.Context, phpVer string, target ExtrasTarget) error {
	if target == nil {
		return fmt.Errorf("extra %s target is not configured", e.Name)
	}
	switch e.Name {
	case "pma":
		return target.InstallPMA(ctx, e.Domain)
	case "composer":
		return target.InstallComposer(ctx, phpVer)
	case "certbot":
		return target.InstallCertbot(ctx)
	case "wp":
		return target.InstallWP(ctx, e.Domain, phpVer)
	case "laravel":
		return target.InstallLaravel(ctx, e.Domain, phpVer)
	case "panel":
		return target.InstallPanel(ctx, e.Domain)
	default:
		return unknownExtra(e.Name)
	}
}

// RunExtras gathers all necessary inputs before executing the selected extras.
func RunExtras(ctx context.Context, list []string, phpVer string, u *ui.UI, p *ui.Prompter, target ExtrasTarget) error {
	if len(list) > 0 && ctx.Err() != nil {
		return ctx.Err()
	}
	prepared, err := PrepareExtras(list, p)
	if err != nil {
		return err
	}
	return prepared.Run(ctx, phpVer, u, target)
}
