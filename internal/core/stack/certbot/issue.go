package certbot

import "meow/internal/core/wwwalias"

// Plan is one certificate request, independent of how certbot validates it.
// Both pipelines build the same Plan (names from the www alias rule, the
// default contact email) and hand it to a Method, the seam between them:
// NginxPlugin is `meow ssl`, Webroot is the panel helper.
type Plan struct {
	Domain string
	// WWW: the request names www.<domain> too (wwwalias.Decision.Serve).
	WWW bool
	// Expand: a certificate for Domain exists and lacks www.<domain>, so the
	// request widens it instead of failing.
	Expand bool
	// Email is the ACME contact; "" registers without one where the method
	// allows it.
	Email string
}

// Names is the -d names of the request: the domain, then its www alias when
// the rule serves it.
func (p Plan) Names() []string {
	if p.WWW {
		return []string{p.Domain, wwwalias.Name(p.Domain)}
	}
	return []string{p.Domain}
}

func (p Plan) nameArgs() []string {
	var args []string
	for _, n := range p.Names() {
		args = append(args, "-d", n)
	}
	return args
}

// Method turns a Plan into certbot arguments. The two adapters differ in how
// certbot proves control of the names and where it runs: NginxPlugin edits
// and reloads the vhost, so it is the one ACME run allowed under the
// configuration lock (ADR 0001, rule B); Webroot only writes the challenge
// file, so it must run outside every lock.
type Method interface {
	Args(Plan) []string
}

// NginxPlugin is certbot's --nginx authenticator and installer, used by
// `meow ssl`. The contact email is required.
type NginxPlugin struct {
	Staging bool
}

func (n NginxPlugin) Args(p Plan) []string {
	args := append([]string{"--nginx"}, p.nameArgs()...)
	args = append(args, "--redirect", "--non-interactive", "--agree-tos", "-m", p.Email)
	if n.Staging {
		args = append(args, "--staging")
	}
	return args
}

// Webroot is certbot certonly with the webroot authenticator, used by the
// panel helper: Dir is the shared ACME challenge directory and ConfigDir
// certbot's --config-dir.
type Webroot struct {
	Dir       string
	ConfigDir string
}

func (w Webroot) Args(p Plan) []string {
	args := []string{"certonly", "--webroot", "-w", w.Dir, "--cert-name", p.Domain}
	args = append(args, p.nameArgs()...)
	if p.Expand {
		args = append(args, "--expand")
	}
	args = append(args, "--non-interactive", "--agree-tos", "--keep-until-expiring", "--config-dir", w.ConfigDir)
	if p.Email != "" {
		return append(args, "-m", p.Email)
	}
	return append(args, "--register-unsafely-without-email")
}

// DefaultEmail is the first non-empty contact: the one asked for, else the
// fallbacks in order (the environment, the installer's recorded acme_email).
// The caller validates the result.
func DefaultEmail(explicit string, fallbacks ...string) string {
	if explicit != "" {
		return explicit
	}
	for _, f := range fallbacks {
		if f != "" {
			return f
		}
	}
	return ""
}
