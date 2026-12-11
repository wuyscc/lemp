//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/extras.sh)

package stack

import (
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/pma"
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

// ExtraInstalled reports whether the optional app name is already set up, on
// domain for the apps that have one, so a resumed install can skip it.
func (s *Stack) ExtraInstalled(name, domain string) (bool, error) {
	switch name {
	case "pma":
		return s.PMA().Installed() && s.opts.State.Get(pma.StateKey) == domain, nil
	case "composer":
		return s.Composer().Installed(), nil
	case "certbot":
		_, err := s.opts.LookPath("certbot")
		return err == nil, nil
	case "panel":
		current, err := s.Panel().Domain()
		if err != nil {
			return false, err
		}
		return current == domain, nil
	case "wp":
		return s.siteInstalled(domain, "wordpress")
	case "laravel":
		return s.siteInstalled(domain, "laravel")
	default:
		return false, unknownExtra(name)
	}
}

// siteInstalled reports whether domain is a finished site of type typ: active
// in the registry and served by a vhost of that type.
func (s *Stack) siteInstalled(domain, typ string) (bool, error) {
	entry, ok, err := isolation.RegistryAt(s.opts.State.Root).Get(domain)
	if err != nil || !ok || entry.State != isolation.StateActive {
		return false, err
	}
	got, err := site.In(s.Layout).Get(domain, "type")
	return err == nil && got == typ, nil
}
