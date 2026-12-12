package helper

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"

	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/core/stack/site"
	"meow/internal/panel/helper/rpc"
)

// maxSockPath is the longest usable unix socket path (sun_path minus NUL).
const maxSockPath = 107

var bcryptRe = regexp.MustCompile(`^\$2[aby]\$(?:0[4-9]|[12][0-9]|3[01])\$[./A-Za-z0-9]{53}$`)

func validPM(pm string) bool { return slices.Contains(rpc.PMs, pm) }

func checkVhost(a rpc.VhostArgs) error {
	if field, msg := site.PortError(site.Ports(a.HTTPPort, a.HTTPSPort)); field != "" {
		return &rpc.Error{Code: rpc.CodeInvalidArgs, Field: field, Message: msg}
	}
	if a.PreviousAppOrigin != "" && !validAppOrigin(a.PreviousAppOrigin, a.Domain) {
		return errf(rpc.CodeInvalidArgs, "invalid previous application origin")
	}
	if a.AppType != "" && !site.Types[a.AppType] {
		return errf(rpc.CodeInvalidArgs, "unknown site type")
	}
	switch {
	case !rpc.ValidDomain(a.Domain):
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	case !rpc.ValidRelDocRoot(a.Root):
		return errf(rpc.CodeInvalidArgs, "invalid root")
	case len(a.Redirects) > rpc.MaxRedirects:
		return errf(rpc.CodeInvalidArgs, "too many redirects")
	case a.BasicAuth != nil && (!rpc.ValidAuthUser(a.BasicAuth.User) || !bcryptRe.MatchString(a.BasicAuth.Hash)):
		return errf(rpc.CodeInvalidArgs, "invalid basic auth user or hash")
	}
	seenSnip := map[string]bool{}
	for _, n := range a.Snippets {
		if _, ok := snippets.Lookup(n); !ok || seenSnip[n] {
			return errf(rpc.CodeInvalidArgs, "unknown or duplicate snippet "+n)
		}
		seenSnip[n] = true
	}
	seen := map[string]bool{}
	for _, r := range a.Redirects {
		if !rpc.ValidRedirectFrom(r.From) || !rpc.ValidRedirectTo(r.To) || (r.Code != 301 && r.Code != 302) || seen[r.From] {
			return errf(rpc.CodeInvalidArgs, "invalid or duplicate redirect")
		}
		seen[r.From] = true
	}
	return nil
}

func checkPool(a rpc.PoolArgs) error {
	switch {
	case !rpc.ValidDomain(a.Domain):
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	case !validPM(a.PM):
		return errf(rpc.CodeInvalidArgs, "pm must be static|dynamic|ondemand")
	case a.MaxChildren < rpc.MinChildren || a.MaxChildren > rpc.MaxChildren:
		return errf(rpc.CodeInvalidArgs, "max_children out of range")
	}
	if k, m := rpc.CheckIni(a.Ini); k != "" {
		return errf(rpc.CodeInvalidArgs, "ini "+k+" "+m)
	}
	return nil
}

func validAppOrigin(v, domain string) bool {
	u, err := url.Parse(v)
	if err != nil || u.Hostname() != domain || u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	if u.Port() == "" {
		return v == u.Scheme+"://"+domain
	}
	port, err := strconv.Atoi(u.Port())
	return err == nil && port > 0 && port <= 65535 && v == u.Scheme+"://"+domain+":"+strconv.Itoa(port)
}

// checkDomain answers the invalid-args error every domain-taking action gives
// for a domain rpc.ValidDomain rejects.
func checkDomain(domain string) error {
	if !rpc.ValidDomain(domain) {
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	}
	return nil
}
