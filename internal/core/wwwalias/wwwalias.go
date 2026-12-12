// Package wwwalias decides whether a site serves, and its certificate covers,
// www.<domain> (GLOSSARY.md, "www alias"). Every caller (the CLI, the panel
// helper and the panel server) hands it the facts it has and takes back what
// to serve, so a failed DNS lookup means the same thing everywhere. The module
// decides when DNS is needed and asks the resolver it is given only then.
package wwwalias

import (
	"context"
	"slices"
	"strings"

	"meow/internal/core/resolver"
)

// Name is the alias of domain.
func Name(domain string) string { return "www." + domain }

// Phase is the moment the decision is made.
type Phase int

const (
	// NewSite: a vhost is created for a site that has none to inherit from.
	// Detection serves www only when the name resolves.
	NewSite Phase = iota
	// ReEnable: a new vhost replaces one that may have served www. Detection
	// keeps www when the lookup fails, and leaves it out when no record exists.
	ReEnable
	// Edit: the vhost exists and is rewritten; it keeps what it serves unless
	// told otherwise. DNS is not consulted.
	Edit
	// Certificate: a certificate is requested for a site whose vhost may name
	// www. The alias is left out, and dropped from the vhost, only when the
	// name has no DNS record; a failed lookup keeps it.
	Certificate
)

// Facts is what the caller knows when it asks.
type Facts struct {
	Phase  Phase
	Domain string
	// Explicit is the operator's choice; nil asks the rule to decide.
	Explicit *bool
	// VhostNames is the server_name of the vhost being replaced, edited or
	// certified; nil when there is none.
	VhostNames []string
	// Cert: a certificate is in play, with names CertNames. For NewSite,
	// ReEnable and Edit it is the one the vhost will serve over HTTPS (false:
	// HTTP only); for Certificate it is the one the request replaces (false:
	// the site has none).
	Cert      bool
	CertNames []string
	// DNS looks up the alias, only when the rule needs it. The zero value is
	// the system resolver.
	DNS resolver.Resolver
}

// Outcome is what to do.
type Outcome struct {
	// Serve: the vhost serves, and the certificate request names, the alias.
	Serve bool
	// ServerName is the vhost's server_name: the domain, then the alias when
	// it is served.
	ServerName string
	// Skipped: detection left the alias out because the name has no DNS
	// record (out of the vhost, the certificate request, or both).
	Skipped bool
	// Drop: Certificate only; the vhost names an alias that has no DNS record
	// and must lose it before the certificate is requested.
	Drop bool
	// Expand: Certificate only; the existing certificate lacks the alias the
	// request names, so the request widens it.
	Expand bool
	// Refuse: the operator asked for an alias an HTTPS vhost's certificate
	// cannot serve, so the change cannot be made.
	Refuse bool
}

// Decide applies the rule to f, looking the alias up through f.DNS only when
// the phase and the facts leave the answer to DNS.
func Decide(ctx context.Context, f Facts) Outcome {
	alias := Name(f.Domain)
	vhostServes := slices.Contains(f.VhostNames, alias)
	certCovers := f.Cert && Covers(f.CertNames, alias)
	var dns resolver.Status
	if needsDNS(f.Phase, f.Explicit, vhostServes) {
		dns = f.DNS.Lookup(ctx, alias).Status
	}

	var o Outcome
	switch {
	case f.Phase == Certificate:
		switch {
		case f.Explicit != nil:
			o.Serve = *f.Explicit
		case !vhostServes:
		case dns == resolver.NotFound:
			o.Drop, o.Skipped = true, true
		default:
			o.Serve = true
		}
		o.Expand = o.Serve && f.Cert && !certCovers
	case f.Explicit != nil || f.Phase == Edit:
		o.Serve = vhostServes
		if f.Explicit != nil {
			o.Serve = *f.Explicit
		}
		o.Refuse = o.Serve && f.Cert && !vhostServes && !certCovers
	default:
		o.Serve = dns == resolver.Found || dns == resolver.Unknown && f.Phase == ReEnable
		o.Skipped = dns == resolver.NotFound
		if o.Serve && f.Cert && !certCovers {
			// Detection never names a host the certificate cannot serve.
			o.Serve = false
		}
	}
	o.ServerName = f.Domain
	if o.Serve {
		o.ServerName += " " + alias
	}
	return o
}

// needsDNS reports whether the rule reads the lookup of the alias.
func needsDNS(p Phase, explicit *bool, vhostServes bool) bool {
	switch p {
	case NewSite, ReEnable:
		return explicit == nil
	case Certificate:
		return explicit == nil && vhostServes
	}
	return false
}

// Report is what to tell the operator once a write has settled the alias:
// serves is what the vhost now names, dns a fresh lookup of the alias, and
// explicit the choice the write carried (nil: the rule decided). A served
// alias gets a notice when it may not be reachable; one the rule left out
// for want of a DNS record is skipped.
func Report(domain string, serves bool, explicit *bool, dns resolver.Status) (notice string, skipped bool) {
	alias := Name(domain)
	switch {
	case !serves:
		return "", explicit == nil && dns == resolver.NotFound
	case dns == resolver.NotFound:
		return alias + " is on, but it has no DNS record yet. Add the record so visitors can reach it.", false
	case dns == resolver.Unknown:
		return alias + " is on, but its DNS record could not be checked. Make sure the record exists.", false
	}
	return "", false
}

// Covers reports whether a certificate with names covers host, exactly or by
// a one-label wildcard, ignoring case.
func Covers(names []string, host string) bool {
	_, rest, _ := strings.Cut(host, ".")
	for _, name := range names {
		if strings.EqualFold(name, host) || rest != "" && strings.EqualFold(name, "*."+rest) {
			return true
		}
	}
	return false
}

// CoversSite reports whether a certificate with certNames serves a vhost
// with vhostNames for domain: it covers the domain, and the alias when the
// vhost names it.
func CoversSite(domain string, vhostNames, certNames []string) bool {
	alias := Name(domain)
	return Covers(certNames, domain) && (!slices.Contains(vhostNames, alias) || Covers(certNames, alias))
}
