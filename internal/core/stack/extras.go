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

// extraSpec is everything the stack knows about one optional app: how it is
// named and offered, whether it has a domain, which server names that domain
// brings, and how to tell it is already set up. Install, resume and review
// read the app from here rather than switching on its name.
type extraSpec struct {
	name   string
	label  string
	prompt string
	// domain reports that the app is served on a domain the operator picks.
	domain bool
	// www reports that the domain also answers on its www alias.
	www bool
	// installed reports whether the app is set up, on domain when it has one.
	installed func(s *Stack, domain string) (bool, error)
}

// extraSpecs lists every supported optional app in prompt order.
var extraSpecs = []extraSpec{
	{name: "pma", label: "phpMyAdmin", prompt: "Install phpMyAdmin (web database manager)?", domain: true,
		installed: func(s *Stack, domain string) (bool, error) {
			return s.PMA().Installed() && s.opts.State.Get(pma.StateKey) == domain, nil
		}},
	{name: "composer", label: "Composer", prompt: "Install Composer (PHP package manager)?",
		installed: func(s *Stack, _ string) (bool, error) { return s.Composer().Installed(), nil }},
	{name: "wp", label: "WordPress", prompt: "Install a WordPress site?", domain: true, www: true,
		installed: func(s *Stack, domain string) (bool, error) { return s.siteInstalled(domain, "wordpress") }},
	{name: "laravel", label: "Laravel", prompt: "Install a Laravel site?", domain: true, www: true,
		installed: func(s *Stack, domain string) (bool, error) { return s.siteInstalled(domain, "laravel") }},
	{name: "certbot", label: "Certbot", prompt: "Install Certbot (Let's Encrypt SSL)?",
		installed: func(s *Stack, _ string) (bool, error) {
			_, err := s.opts.LookPath("certbot")
			return err == nil, nil
		}},
	{name: "panel", label: "Control panel", prompt: "Install meow-panel (web control panel)?", domain: true,
		installed: func(s *Stack, domain string) (bool, error) {
			current, err := s.Panel().Domain()
			if err != nil {
				return false, err
			}
			return current == domain, nil
		}},
}

func extraSpecOf(name string) (extraSpec, bool) {
	for _, spec := range extraSpecs {
		if spec.name == name {
			return spec, true
		}
	}
	return extraSpec{}, false
}

// AllExtras lists every supported optional extra in prompt order.
var AllExtras = func() []string {
	names := make([]string, len(extraSpecs))
	for i, spec := range extraSpecs {
		names[i] = spec.name
	}
	return names
}()

// ExtraHasDomain reports whether the optional app is served on a domain the
// operator chooses.
func ExtraHasDomain(name string) bool {
	spec, ok := extraSpecOf(name)
	return ok && spec.domain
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
		spec, _ := extraSpecOf(x)
		prompt := spec.prompt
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
	if spec, _ := extraSpecOf(e.Name); spec.www {
		return []string{e.Domain, "www." + e.Domain}
	}
	return []string{e.Domain}
}

func unknownExtra(name string) error {
	return fmt.Errorf("Unknown extra '%s'. Choose from: %s", name, strings.Join(AllExtras, " "))
}

// PrepareExtras gathers and validates the inputs for all selected extras.
func PrepareExtras(list []string, p *ui.Prompter) (PreparedExtras, error) {
	return PrepareExtrasWith(list, nil, p)
}

// PrepareExtrasWith is PrepareExtras with saved domains, keyed by extra name,
// that answer the domain question unless the operator's own MEOW_<NAME>_DOMAIN
// already does. A saved domain is validated like a typed one.
func PrepareExtrasWith(list []string, saved map[string]string, p *ui.Prompter) (PreparedExtras, error) {
	choices := make([]PreparedExtra, 0, len(list))
	serverNames := make(map[string]PreparedExtra)
	for _, name := range list {
		spec, ok := extraSpecOf(name)
		if !ok {
			return PreparedExtras{}, unknownExtra(name)
		}
		choice := PreparedExtra{Name: name}
		if spec.domain {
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
			raw, err := p.AskQuestion(ui.Question{Name: upper + "_DOMAIN", Text: spec.label + " domain", Section: name, Saved: saved[name], Validate: validate})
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
	if spec, ok := extraSpecOf(name); ok {
		return spec.label
	}
	return name
}

// ExtraInstalled reports whether the optional app name is already set up, on
// domain for the apps that have one, so a resumed install can skip it.
func (s *Stack) ExtraInstalled(name, domain string) (bool, error) {
	spec, ok := extraSpecOf(name)
	if !ok {
		return false, unknownExtra(name)
	}
	return spec.installed(s, domain)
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
