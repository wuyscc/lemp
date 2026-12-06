package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Caps keep a response small however large the host's ban list or ruleset is.
const (
	MaxJails        = 50
	MaxBannedIPs    = 100
	MaxFirewallList = 100
)

// JailRe is the shape of a fail2ban jail name (checked before it reaches argv).
var JailRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

type Jail struct {
	Name            string   `json:"name"`
	CurrentlyFailed int      `json:"currently_failed"`
	TotalFailed     int      `json:"total_failed"`
	CurrentlyBanned int      `json:"currently_banned"`
	TotalBanned     int      `json:"total_banned"`
	BannedIPs       []string `json:"banned_ips"`
	IPsTruncated    bool     `json:"ips_truncated"` // BannedIPs holds only the first MaxBannedIPs
}

// Fail2banResult: Installed false = no fail2ban-client; Running false = installed
// but the server did not answer.
type Fail2banResult struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Jails     []Jail `json:"jails"`
	Truncated bool   `json:"truncated"` // more than MaxJails jails exist
}

func notInstalled(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

func (s *Server) fail2ban(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	res := Fail2banResult{Jails: []Jail{}}
	r, err := s.cfg.Runner.Run(ctx, s.cmd("fail2ban-client", "status"))
	if err != nil {
		if ctx.Err() != nil {
			return nil, errf(CodeTimeout, "fail2ban-client: "+ctx.Err().Error())
		}
		res.Installed = !notInstalled(err)
		return res, nil
	}
	res.Installed, res.Running = true, true
	names := parseJailList(string(r.Stdout))
	if len(names) > MaxJails {
		names, res.Truncated = names[:MaxJails], true
	}
	for _, n := range names {
		jres, err := s.cfg.Runner.Run(ctx, s.cmd("fail2ban-client", "status", n))
		if err != nil {
			if ctx.Err() != nil {
				return nil, errf(CodeTimeout, "fail2ban-client: "+ctx.Err().Error())
			}
			res.Jails = append(res.Jails, Jail{Name: n, BannedIPs: []string{}})
			continue
		}
		res.Jails = append(res.Jails, parseJail(n, string(jres.Stdout)))
	}
	return res, nil
}

// parseJailList reads the "Jail list:" line of `fail2ban-client status`, keeping only valid names.
func parseJailList(out string) []string {
	names := []string{}
	for _, l := range strings.Split(out, "\n") {
		if _, v, ok := strings.Cut(l, "Jail list:"); ok {
			for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				if JailRe.MatchString(n) {
					names = append(names, n)
				}
			}
		}
	}
	return names
}

func parseJail(name, out string) Jail {
	j := Jail{Name: name, BannedIPs: []string{}}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimLeft(k, "|`- \t"), strings.TrimSpace(v)
		switch k {
		case "Currently failed":
			j.CurrentlyFailed, _ = strconv.Atoi(v)
		case "Total failed":
			j.TotalFailed, _ = strconv.Atoi(v)
		case "Currently banned":
			j.CurrentlyBanned, _ = strconv.Atoi(v)
		case "Total banned":
			j.TotalBanned, _ = strconv.Atoi(v)
		case "Banned IP list":
			for _, f := range strings.Fields(v) {
				if _, err := netip.ParseAddr(f); err != nil {
					continue
				}
				if len(j.BannedIPs) == MaxBannedIPs {
					j.IPsTruncated = true
					break
				}
				j.BannedIPs = append(j.BannedIPs, f)
			}
		}
	}
	return j
}

// FirewallBackend is one firewall implementation. Ports and Services are
// rule summaries ("22/tcp", "ssh"), capped at MaxFirewallList.
type FirewallBackend struct {
	Name      string   `json:"name"` // ufw | firewalld | nftables
	Installed bool     `json:"installed"`
	Active    bool     `json:"active"`
	Ports     []string `json:"ports"`
	Services  []string `json:"services"`
	Rules     int      `json:"rules"` // nftables: number of rule lines
	Truncated bool     `json:"truncated"`
}

type FirewallResult struct {
	Backends []FirewallBackend `json:"backends"`
}

func (s *Server) firewall(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	res := FirewallResult{}
	for _, probe := range []func(context.Context) (FirewallBackend, error){s.probeUFW, s.probeFirewalld, s.probeNft} {
		b, err := probe(ctx)
		if err != nil {
			return nil, err
		}
		res.Backends = append(res.Backends, b)
	}
	return res, nil
}

func newBackend(name string) FirewallBackend {
	return FirewallBackend{Name: name, Ports: []string{}, Services: []string{}}
}

// runProbe returns the command output; present is false when the binary is missing.
// A command that ran but failed returns its output with present true and ok false.
func (s *Server) runProbe(ctx context.Context, name string, args ...string) (out string, present, ok bool, err error) {
	res, runErr := s.cfg.Runner.Run(ctx, s.cmd(name, args...))
	if ctx.Err() != nil {
		return "", false, false, errf(CodeTimeout, name+": "+ctx.Err().Error())
	}
	if runErr != nil && notInstalled(runErr) {
		return "", false, false, nil
	}
	return string(combinedOutput(res)), true, runErr == nil, nil
}

func (s *Server) probeUFW(ctx context.Context) (FirewallBackend, error) {
	b := newBackend("ufw")
	out, present, ok, err := s.runProbe(ctx, "ufw", "status")
	if err != nil {
		return b, err
	}
	b.Installed = present
	if !ok || !strings.Contains(out, "Status: active") {
		return b, nil
	}
	b.Active = true
	seen := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		i := -1
		for k, w := range f {
			if w == "ALLOW" || w == "LIMIT" {
				i = k
				break
			}
		}
		if i < 1 {
			continue
		}
		var to []string
		for _, w := range f[:i] {
			if w != "(v6)" {
				to = append(to, w)
			}
		}
		t := strings.Join(to, " ")
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		if len(b.Ports) >= MaxFirewallList {
			b.Truncated = true
			break
		}
		b.Ports = append(b.Ports, t)
	}
	return b, nil
}

func (s *Server) probeFirewalld(ctx context.Context) (FirewallBackend, error) {
	b := newBackend("firewalld")
	out, present, _, err := s.runProbe(ctx, "firewall-cmd", "--state")
	if err != nil {
		return b, err
	}
	b.Installed = present
	if !present || strings.TrimSpace(out) != "running" {
		return b, nil
	}
	b.Active = true
	all, _, ok, err := s.runProbe(ctx, "firewall-cmd", "--list-all")
	if err != nil || !ok {
		return b, err
	}
	for _, l := range strings.Split(all, "\n") {
		k, v, found := strings.Cut(l, ":")
		if !found {
			continue
		}
		var dst *[]string
		switch strings.TrimSpace(k) {
		case "ports":
			dst = &b.Ports
		case "services":
			dst = &b.Services
		default:
			continue
		}
		for _, w := range strings.Fields(v) {
			if len(*dst) >= MaxFirewallList {
				b.Truncated = true
				break
			}
			*dst = append(*dst, w)
		}
	}
	return b, nil
}

var nftRuleRe = regexp.MustCompile(`\b(accept|drop|reject)\b`)

func (s *Server) probeNft(ctx context.Context) (FirewallBackend, error) {
	b := newBackend("nftables")
	out, present, ok, err := s.runProbe(ctx, "nft", "list", "ruleset")
	if err != nil {
		return b, err
	}
	b.Installed = present
	if !ok {
		return b, nil
	}
	tables := 0
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "table "):
			tables++
		case nftRuleRe.MatchString(t) && !strings.HasPrefix(t, "type ") && !strings.HasPrefix(t, "policy "):
			b.Rules++
		}
	}
	b.Active = tables > 0
	return b, nil
}
