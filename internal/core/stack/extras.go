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

// WithPanelDomain returns the plan with an edited panel domain after checking
// the new name against every other optional site's names and aliases.
func (p PreparedExtras) WithPanelDomain(previous, domain string) (PreparedExtras, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !site.ValidDomain(domain) {
		return PreparedExtras{}, fmt.Errorf("enter a valid domain such as panel.example.com")
	}
	index := -1
	for i, choice := range p.choices {
		if choice.Name == "panel" && choice.Domain == previous {
			index = i
			continue
		}
		if slices.Contains(choice.serverNames(), domain) {
			return PreparedExtras{}, fmt.Errorf("server name %q conflicts with %s (%s)", domain, ExtraLabel(choice.Name), choice.Domain)
		}
	}
	if index == -1 {
		return PreparedExtras{}, fmt.Errorf("no panel selected for %s", previous)
	}
	choices := p.Choices()
	choices[index].Domain = domain
	return PreparedExtras{choices: choices}, nil
}

func (e PreparedExtra) serverNames() []string {
	if e.Domain == "" {
		return nil
	}
	if e.Name == "wp" || e.Name == "laravel" {
		return []string{e.Domain, "www." + e.Domain}
	}
	return []string{e.Domain}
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
			validate := func(raw string) error {
				domain := strings.ToLower(strings.TrimSpace(raw))
				if !site.ValidDomain(domain) {
					return fmt.Errorf("enter a valid domain such as panel.example.com")
				}
				for _, serverName := range (PreparedExtra{Name: name, Domain: domain}).serverNames() {
					if previous, exists := serverNames[serverName]; exists {
						return fmt.Errorf("server name %q conflicts between %s (%s) and %s (%s)", serverName, previous.Name, previous.Domain, name, domain)
					}
				}
				return nil
			}
			raw, err := p.AskQuestion(ui.Question{Name: upper + "_DOMAIN", Text: ExtraLabel(name) + " domain", Section: name, Validate: validate})
			if err != nil {
				return PreparedExtras{}, err
			}
			if strings.TrimSpace(raw) == "" {
				return PreparedExtras{}, fmt.Errorf("A domain is required for %s (set MEOW_%s_DOMAIN).", name, upper)
			}
			if err := validate(raw); err != nil {
				return PreparedExtras{}, fmt.Errorf("invalid %s domain: %w", name, err)
			}
			choice.Domain = strings.ToLower(strings.TrimSpace(raw))
			for _, serverName := range choice.serverNames() {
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
	return p.RunWithProgress(ctx, phpVer, u, target, nil)
}

// RunWithProgress reports each optional install around the existing execution.
func (p PreparedExtras) RunWithProgress(ctx context.Context, phpVer string, u *ui.UI, target ExtrasTarget, report func(InstallProgress)) error {
	return RunPreparedExtras(ctx, p.choices, phpVer, u, target, report)
}

// RunPreparedExtras executes validated choices in order.
func RunPreparedExtras(ctx context.Context, choices []PreparedExtra, phpVer string, u *ui.UI, target ExtrasTarget, report func(InstallProgress)) (err error) {
	progress := &installProgress{ui: u, report: report}
	defer func() { progress.finish(err) }()
	for i, choice := range choices {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := "Installing " + ExtraLabel(choice.Name)
		if choice.Domain != "" {
			name += " for " + choice.Domain
		}
		var next string
		if i+1 < len(choices) {
			next = "Install " + ExtraLabel(choices[i+1].Name)
		}
		progress.enterPhase(InstallProgress{ID: "extra:" + choice.Name, Name: name, Next: next, Extra: choice, ExtraIndex: i})
		if choice.Name == "certbot" && u != nil && u.DrySkip("install certbot") {
			progress.complete(InstallSkipped)
			continue
		}
		if err := choice.install(ctx, phpVer, target); err != nil {
			return &ExtraFailure{Extra: choice.Name, Domain: choice.Domain, Err: err}
		}
		progress.finish(nil)
	}
	return nil
}

// ExtraLabel is the operator-facing name of an optional install.
func ExtraLabel(name string) string {
	switch name {
	case "pma":
		return "phpMyAdmin"
	case "wp":
		return "WordPress"
	case "laravel":
		return "Laravel"
	case "panel":
		return "Control panel"
	case "composer":
		return "Composer"
	case "certbot":
		return "Certbot"
	default:
		return name
	}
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
