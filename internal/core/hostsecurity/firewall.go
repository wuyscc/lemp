package hostsecurity

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"regexp"
	"strings"

	"meow/internal/core/errs"
	"meow/internal/core/sys"
)

const MaxFirewallList = 100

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

// FirewallStatus reports the state of ufw, firewalld, and nftables on the host.
type FirewallStatus struct {
	Backends []FirewallBackend `json:"backends"`
}

// Firewall probes ufw, firewalld, and nftables and returns their status.
func (m Manager) Firewall(ctx context.Context) (FirewallStatus, error) {
	o := m.ops()
	res := FirewallStatus{}
	for _, probe := range []func(context.Context) (FirewallBackend, error){o.probeUFW, o.probeFirewalld, o.probeNFT} {
		b, err := probe(ctx)
		if err != nil {
			return FirewallStatus{}, err
		}
		res.Backends = append(res.Backends, b)
	}
	return res, nil
}

// ProbeUFW probes the ufw firewall backend.
func (m Manager) ProbeUFW(ctx context.Context) (FirewallBackend, error) {
	return m.ops().probeUFW(ctx)
}

// ProbeFirewalld probes the firewalld backend.
func (m Manager) ProbeFirewalld(ctx context.Context) (FirewallBackend, error) {
	return m.ops().probeFirewalld(ctx)
}

func newFirewallBackend(name string) FirewallBackend {
	return FirewallBackend{Name: name, Ports: []string{}, Services: []string{}}
}

func notInstalled(err error) bool {
	return errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)
}

func combinedOutput(r sys.Result) []byte {
	if len(r.Stderr) == 0 {
		return r.Stdout
	}
	if len(r.Stdout) == 0 {
		return r.Stderr
	}
	out := make([]byte, 0, len(r.Stdout)+len(r.Stderr))
	out = append(out, r.Stdout...)
	out = append(out, r.Stderr...)
	return out
}

// runProbe returns the command output; present is false when the binary is missing.
// A command that ran but failed returns its output with present true and ok false.
func (o hostOps) runProbe(ctx context.Context, name string, args ...string) (out string, present, ok bool, err error) {
	res, runErr := o.Runner.Run(ctx, sys.Cmd{
		Name: name,
		Args: args,
		Env:  []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"},
	})
	if ctx.Err() != nil {
		return "", false, false, &errs.Error{Kind: errs.KindTimeout, Message: name + ": " + ctx.Err().Error(), Err: ctx.Err()}
	}
	if runErr != nil && notInstalled(runErr) {
		return "", false, false, nil
	}
	return string(combinedOutput(res)), true, runErr == nil, nil
}

func (o hostOps) probeUFW(ctx context.Context) (FirewallBackend, error) {
	b := newFirewallBackend("ufw")
	out, present, ok, err := o.runProbe(ctx, "ufw", "status")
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

func (o hostOps) probeFirewalld(ctx context.Context) (FirewallBackend, error) {
	b := newFirewallBackend("firewalld")
	out, present, _, err := o.runProbe(ctx, "firewall-cmd", "--state")
	if err != nil {
		return b, err
	}
	b.Installed = present
	if !present || strings.TrimSpace(out) != "running" {
		return b, nil
	}
	b.Active = true
	all, _, ok, err := o.runProbe(ctx, "firewall-cmd", "--list-all")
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

func (o hostOps) probeNFT(ctx context.Context) (FirewallBackend, error) {
	b := newFirewallBackend("nftables")
	out, present, ok, err := o.runProbe(ctx, "nft", "list", "ruleset")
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
