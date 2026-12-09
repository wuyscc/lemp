package panel

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"meow/internal/core/stack/certbot"
	"meow/internal/core/stack/site"
)

// AccessMode is the operator's requested panel transport.
type AccessMode uint8

const (
	AccessHTTPS AccessMode = iota
	AccessPublicHTTP
)

func (m AccessMode) UsesHTTPS() bool { return m == AccessHTTPS }

func (m AccessMode) String() string {
	if m.UsesHTTPS() {
		return "HTTPS"
	}
	return "public HTTP"
}

func (o InstallOptions) RequestedAccess() AccessMode {
	if o.HTTP {
		return AccessPublicHTTP
	}
	return AccessHTTPS
}

// AccessPlan describes how the requested transport affects the current vhost.
// Installation recalculates it from disk so the review cannot become authoritative
// over a vhost that changed after it was shown.
type AccessPlan struct {
	domain    string
	mode      AccessMode
	retainTLS bool
}

func (p AccessPlan) RetainsHTTPS() bool { return p.retainTLS }

func (p AccessPlan) NeedsCertificate() bool { return p.mode.UsesHTTPS() && !p.retainTLS }

func (m *Manager) PlanAccess(opts InstallOptions) (AccessPlan, error) {
	p := AccessPlan{domain: strings.ToLower(opts.Domain), mode: opts.RequestedAccess()}
	if !site.ValidDomain(p.domain) {
		return AccessPlan{}, errors.New("invalid panel domain; use meow panel install --domain DOMAIN")
	}
	conf := m.Layout.Vhost(p.domain)
	if _, err := os.Lstat(conf); os.IsNotExist(err) {
		return p, nil
	} else if err != nil {
		return AccessPlan{}, err
	}
	existing, err := m.Vhosts.Read(p.domain)
	if err != nil {
		return AccessPlan{}, err
	}
	vhost := site.Parse(existing)
	if !vhost.Meow || vhost.Type != "panel" {
		return AccessPlan{}, fmt.Errorf("%s exists and is not a panel vhost", conf)
	}
	p.retainTLS = vhost.SSL && p.mode.UsesHTTPS()
	return p, nil
}

// AccessState describes the outcome of applying the access plan.
type AccessState uint8

const (
	AccessUnchanged AccessState = iota
	AccessHTTPReady
	AccessHTTPSReady
	AccessHTTPSPending
)

// InstallResult describes the installed panel's access and renewal state.
// A dry run leaves State at AccessUnchanged.
type InstallResult struct {
	Domain                   string
	State                    AccessState
	RenewalActive            bool
	BasicAuthCredentialsPath string
}

func (r InstallResult) URL() string {
	switch r.State {
	case AccessHTTPReady:
		return "http://" + r.Domain + "/"
	case AccessHTTPSReady:
		return "https://" + r.Domain + "/"
	default:
		return ""
	}
}

func (r InstallResult) RetryHTTPS() string {
	if r.State != AccessHTTPSPending {
		return ""
	}
	return "sudo meow ssl " + r.Domain
}

func (r InstallResult) Status() string {
	switch r.State {
	case AccessHTTPReady:
		return "Configured for public HTTP"
	case AccessHTTPSReady:
		return "Configured for HTTPS"
	case AccessHTTPSPending:
		return "Installed, HTTPS needs attention"
	default:
		return ""
	}
}

func (r InstallResult) RenewalStatus() string {
	switch r.State {
	case AccessHTTPReady:
		return "Not applicable"
	case AccessHTTPSReady:
		if r.RenewalActive {
			return "Active"
		}
		return "Not verified"
	case AccessHTTPSPending:
		return "Pending certificate"
	default:
		return ""
	}
}

func (m *Manager) installAccess(ctx context.Context, p AccessPlan, email string, deferHTTPS bool) (InstallResult, error) {
	if err := ctx.Err(); err != nil {
		return InstallResult{}, err
	}
	result := InstallResult{Domain: p.domain}
	u := m.ui()
	if !p.mode.UsesHTTPS() {
		u.Warn("Public HTTP sends panel credentials and session cookies in plaintext.")
		result.State = AccessHTTPReady
		return result, nil
	}
	if p.NeedsCertificate() {
		if deferHTTPS {
			result.State = AccessHTTPSPending
			return result, nil
		}
		var err error
		if m.Certbot == nil {
			err = errors.New("certificate manager is unavailable")
		} else {
			err = m.Certbot.SSL(ctx, certbot.Options{Domain: p.domain, Email: email})
		}
		if err != nil {
			if ctx.Err() != nil {
				return InstallResult{}, ctx.Err()
			}
			var incomplete *certbot.PostIssuanceError
			if errors.As(err, &incomplete) {
				result.State = AccessHTTPSReady
				u.Warn("%v", incomplete)
				return result, nil
			}
			result.State = AccessHTTPSPending
			u.Warn("HTTPS certificate could not be issued: %v. Retry with %s.", err, result.RetryHTTPS())
			return result, nil
		}
	}
	result.State = AccessHTTPSReady
	result.RenewalActive = m.Certbot != nil && m.Certbot.RenewalActive(ctx)
	return result, nil
}
