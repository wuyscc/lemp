// Package wwwalias decides whether a site serves, and its certificate covers,
// www.<domain> (GLOSSARY.md, "www alias"). Every caller (the CLI, the panel
// helper and the panel server) asks it instead of re-deciding the rule, so a
// failed DNS lookup means the same thing everywhere. It does no I/O: the
// caller hands in the DNS answer and what the vhost and certificate say.
package wwwalias

import "meow/internal/core/resolver"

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

// Request is what the decision needs.
type Request struct {
	Phase Phase
	// Explicit is the operator's choice; nil asks the rule to decide.
	Explicit *bool
	// DNS is the lookup of www.<domain>. Decide reads it only when NeedsDNS
	// says so, so callers may skip the lookup otherwise.
	DNS resolver.Status
	// VhostServes: the vhost being replaced, or certified, names the alias.
	VhostServes bool
	// HTTPS: the vhost serves a certificate; CertCovers: that certificate
	// covers the alias.
	HTTPS      bool
	CertCovers bool
}

// NeedsDNS reports whether Decide reads Request.DNS for r.
func (r Request) NeedsDNS() bool {
	switch r.Phase {
	case NewSite, ReEnable:
		return r.Explicit == nil
	case Certificate:
		return r.Explicit == nil && r.VhostServes
	}
	return false
}

// Notice is what the operator should hear about the outcome.
type Notice int

const (
	NoNotice Notice = iota
	// LeftOut: the name has no DNS record, so the alias was left out (of the
	// vhost, the certificate, or both).
	LeftOut
	// NoRecord: the alias is served but the name has no DNS record yet.
	NoRecord
	// Unchecked: the alias is served but its DNS record could not be checked.
	Unchecked
)

// Text is the sentence for a served alias that may not be reachable, "" for
// any other notice: the wording of LeftOut depends on what was left out.
func (n Notice) Text(domain string) string {
	alias := Name(domain)
	switch n {
	case NoRecord:
		return alias + " is on, but it has no DNS record yet. Add the record so visitors can reach it."
	case Unchecked:
		return alias + " is on, but its DNS record could not be checked. Make sure the record exists."
	}
	return ""
}

// Reachability is the notice for an alias that is served, from its lookup.
func Reachability(dns resolver.Status) Notice {
	switch dns {
	case resolver.NotFound:
		return NoRecord
	case resolver.Unknown:
		return Unchecked
	}
	return NoNotice
}

// Decision is the outcome.
type Decision struct {
	// Serve: the vhost serves, and the certificate request names, the alias.
	Serve bool
	// Drop: Certificate only; the vhost names an alias that has no DNS record
	// and must lose it before the certificate is requested.
	Drop bool
	// Refuse: the operator asked for an alias an HTTPS vhost's certificate
	// cannot serve, so the change cannot be made.
	Refuse bool
	Notice Notice
}

// Decide applies the rule.
func Decide(r Request) Decision {
	if r.Phase == Certificate {
		if r.Explicit != nil {
			return Decision{Serve: *r.Explicit}
		}
		if !r.VhostServes {
			return Decision{}
		}
		if r.DNS == resolver.NotFound {
			return Decision{Drop: true, Notice: LeftOut}
		}
		return Decision{Serve: true}
	}

	var d Decision
	switch {
	case r.Explicit != nil:
		d.Serve = *r.Explicit
	case r.Phase == Edit:
		d.Serve = r.VhostServes
	default:
		d.Serve = r.DNS == resolver.Found || r.DNS == resolver.Unknown && r.Phase == ReEnable
		if r.DNS == resolver.NotFound {
			d.Notice = LeftOut
		}
		if d.Serve && r.HTTPS && !r.CertCovers {
			// Detection never names a host the certificate cannot serve.
			d.Serve = false
		}
		return d
	}
	d.Refuse = d.Serve && r.HTTPS && !r.VhostServes && !r.CertCovers
	return d
}

// CoversSite reports whether a certificate serves a vhost: it covers the
// domain, and the alias when the vhost names it.
func CoversSite(coversDomain, vhostServesAlias, coversAlias bool) bool {
	return coversDomain && (!vhostServesAlias || coversAlias)
}
