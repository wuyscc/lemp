package helper

import (
	"regexp"
	"slices"

	"meow/internal/core/stack/nginx/snippets"
	"meow/internal/panel/helper/rpc"
)

// maxSockPath is the longest usable unix socket path (sun_path minus NUL).
const maxSockPath = 107

var bcryptRe = regexp.MustCompile(`^\$2[aby]\$(?:0[4-9]|[12][0-9]|3[01])\$[./A-Za-z0-9]{53}$`)

func validPM(pm string) bool { return slices.Contains(rpc.PMs, pm) }

func (s *Server) checkVhost(a rpc.VhostArgs) error {
	switch {
	case !rpc.ValidDomain(a.Domain):
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	case a.PHP != "" && !s.hasPHP(a.PHP):
		return errf(rpc.CodeInvalidArgs, "php version not installed")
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

func (s *Server) checkPool(a rpc.PoolArgs) error {
	switch {
	case !rpc.ValidDomain(a.Domain):
		return errf(rpc.CodeInvalidArgs, "invalid domain")
	case !s.hasPHP(a.PHP):
		return errf(rpc.CodeInvalidArgs, "php version not installed")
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
