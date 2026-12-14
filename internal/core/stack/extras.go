//lint:file-ignore ST1005 error texts match the bash oracle (init/lib/extras.sh)

package stack

import (
	"fmt"
	"slices"
	"strings"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/pma"
	"meow/internal/core/stack/site"
)

// extraSpec is everything the stack knows about one optional app: how it is
// named and offered, whether it has a domain, which server names that domain
// brings, and how to tell it is already set up. Install, resume and review
// read the app from here rather than switching on its name.
type extraSpec struct {
	name  string
	label string
	// domain reports that the app is served on a domain the operator picks.
	domain bool
	// www reports that the domain also answers on its www alias.
	www bool
	// installed reports whether the app is set up, on domain when it has one.
	installed func(s *Stack, domain string) (bool, error)
}

// extraSpecs lists every supported optional app in prompt order.
var extraSpecs = []extraSpec{
	{name: "pma", label: "phpMyAdmin", domain: true,
		installed: func(s *Stack, domain string) (bool, error) {
			return s.PMA().Installed() && s.opts.State.Get(pma.StateKey) == domain, nil
		}},
	{name: "composer", label: "Composer",
		installed: func(s *Stack, _ string) (bool, error) { return s.Composer().Installed(), nil }},
	{name: "wp", label: "WordPress", domain: true, www: true,
		installed: func(s *Stack, domain string) (bool, error) { return s.siteInstalled(domain, "wordpress") }},
	{name: "laravel", label: "Laravel", domain: true, www: true,
		installed: func(s *Stack, domain string) (bool, error) { return s.siteInstalled(domain, "laravel") }},
	{name: "certbot", label: "Certbot",
		installed: func(s *Stack, _ string) (bool, error) {
			_, err := s.opts.LookPath("certbot")
			return err == nil, nil
		}},
	{name: "panel", label: "Control panel", domain: true,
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

// ExtraLabel is the operator-facing name of an optional install.
func ExtraLabel(name string) string {
	if spec, ok := extraSpecOf(name); ok {
		return spec.label
	}
	return name
}

// UnknownExtraError returns the canonical error for an unrecognized extra name.
func UnknownExtraError(name string) error {
	return fmt.Errorf("Unknown extra '%s'. Choose from: %s", name, strings.Join(AllExtras, " "))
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
			return nil, UnknownExtraError(x)
		}
		out = append(out, x)
	}
	return out, nil
}

// ExtraServerNames returns the nginx server names (including www. alias when
// applicable) for an optional app and domain.
func ExtraServerNames(name, domain string) []string {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if domain == "" {
		return nil
	}
	if spec, ok := extraSpecOf(name); ok && spec.www {
		return []string{domain, "www." + domain}
	}
	return []string{domain}
}

// ExtraDomain pairs an optional app name with its normalized domain.
type ExtraDomain struct {
	Name   string
	Domain string
}

// ValidateExtraDomain normalizes raw, checks that it is a valid domain, and
// ensures none of its server names collide with any other app in others.
func ValidateExtraDomain(name, raw string, others []ExtraDomain) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(raw))
	if !site.ValidDomain(domain) {
		return "", fmt.Errorf("enter a valid domain such as panel.example.com")
	}
	used := make(map[string]ExtraDomain)
	for _, other := range others {
		if other.Name == name || other.Domain == "" {
			continue
		}
		for _, sn := range ExtraServerNames(other.Name, other.Domain) {
			used[sn] = other
		}
	}
	for _, sn := range ExtraServerNames(name, domain) {
		if prev, ok := used[sn]; ok {
			return "", fmt.Errorf("server name %q conflicts between %s (%s) and %s (%s)", sn, prev.Name, prev.Domain, name, domain)
		}
	}
	return domain, nil
}

// ExtraInstalled reports whether the optional app name is already set up, on
// domain for the apps that have one, so a resumed install can skip it.
func (s *Stack) ExtraInstalled(name, domain string) (bool, error) {
	spec, ok := extraSpecOf(name)
	if !ok {
		return false, UnknownExtraError(name)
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
