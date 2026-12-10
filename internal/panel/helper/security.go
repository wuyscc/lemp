package helper

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os/exec"
	"regexp"
	"strings"

	"meow/internal/core/fail2ban"
	"meow/internal/panel/helper/rpc"
)

func notInstalled(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

func (s *Server) fail2ban(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	client := fail2ban.Client{Runner: s.cfg.Runner, Env: helperEnv}
	status, err := client.Status(ctx)
	if err != nil {
		return nil, errf(rpc.CodeTimeout, err.Error())
	}
	return status, nil
}

func (s *Server) fail2banChange(ctx context.Context, raw json.RawMessage) (any, error) {
	args, err := decodeArgs[rpc.Fail2banChangeArgs](raw)
	if err != nil {
		return nil, err
	}
	client := fail2ban.Client{Runner: s.cfg.Runner, Env: helperEnv}
	if err := client.Change(ctx, args.Jail, args.IP, args.Ban); err != nil {
		code := rpc.CodeExecFailed
		if errors.Is(err, fail2ban.ErrInvalid) {
			code = rpc.CodeInvalidArgs
		} else if ctx.Err() != nil {
			code = rpc.CodeTimeout
		}
		return nil, errf(code, err.Error())
	}
	return struct{}{}, nil
}

func (s *Server) firewall(ctx context.Context, raw json.RawMessage) (any, error) {
	if _, err := decodeArgs[struct{}](raw); err != nil {
		return nil, err
	}
	res := rpc.FirewallResult{}
	for _, probe := range []func(context.Context) (rpc.FirewallBackend, error){s.probeUFW, s.probeFirewalld, s.probeNft} {
		b, err := probe(ctx)
		if err != nil {
			return nil, err
		}
		res.Backends = append(res.Backends, b)
	}
	return res, nil
}

func newBackend(name string) rpc.FirewallBackend {
	return rpc.FirewallBackend{Name: name, Ports: []string{}, Services: []string{}}
}

// runProbe returns the command output; present is false when the binary is missing.
// A command that ran but failed returns its output with present true and ok false.
func (s *Server) runProbe(ctx context.Context, name string, args ...string) (out string, present, ok bool, err error) {
	res, runErr := s.cfg.Runner.Run(ctx, s.cmd(name, args...))
	if ctx.Err() != nil {
		return "", false, false, errf(rpc.CodeTimeout, name+": "+ctx.Err().Error())
	}
	if runErr != nil && notInstalled(runErr) {
		return "", false, false, nil
	}
	return string(combinedOutput(res)), true, runErr == nil, nil
}

func (s *Server) probeUFW(ctx context.Context) (rpc.FirewallBackend, error) {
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
		if len(b.Ports) >= rpc.MaxFirewallList {
			b.Truncated = true
			break
		}
		b.Ports = append(b.Ports, t)
	}
	return b, nil
}

func (s *Server) probeFirewalld(ctx context.Context) (rpc.FirewallBackend, error) {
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
			if len(*dst) >= rpc.MaxFirewallList {
				b.Truncated = true
				break
			}
			*dst = append(*dst, w)
		}
	}
	return b, nil
}

var nftRuleRe = regexp.MustCompile(`\b(accept|drop|reject)\b`)

func (s *Server) probeNft(ctx context.Context) (rpc.FirewallBackend, error) {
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
