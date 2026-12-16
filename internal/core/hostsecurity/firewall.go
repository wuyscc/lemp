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

const (
	MaxFirewallList         = 100
	maxFirewallRulesetBytes = 131072
)

// FirewallBackend is one firewall implementation. Ports and Services are
// rule summaries ("22/tcp", "ssh"), capped at MaxFirewallList.
type FirewallBackend struct {
	Name      string   `json:"name"` // nftables
	Installed bool     `json:"installed"`
	Active    bool     `json:"active"`
	Ports     []string `json:"ports"`
	Services  []string `json:"services"`
	Rules     int      `json:"rules"` // nftables: number of rule lines
	Ruleset   string   `json:"ruleset,omitempty"`
	Truncated bool     `json:"truncated"`
}

// FirewallStatus reports the state of nftables on the host.
type FirewallStatus struct {
	Backends []FirewallBackend `json:"backends"`
}

// Firewall probes nftables and returns its status.
func (m Manager) Firewall(ctx context.Context) (FirewallStatus, error) {
	b, err := m.ops().probeNFT(ctx)
	if err != nil {
		return FirewallStatus{}, err
	}
	return FirewallStatus{Backends: []FirewallBackend{b}}, nil
}

// ProbeNFT probes the nftables firewall backend.
func (m Manager) ProbeNFT(ctx context.Context) (FirewallBackend, error) {
	return m.ops().probeNFT(ctx)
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

var (
	nftRuleRe   = regexp.MustCompile(`\b(accept|drop|reject)\b`)
	nftAcceptRe = regexp.MustCompile(`\baccept\b`)
	nftDportRe  = regexp.MustCompile(`\b(tcp|udp)\s+dport\s+(?:\{\s*([^}]+)\}|(\d+(?:-\d+)?))`)
)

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
	ruleset := strings.TrimSpace(out)
	if len(ruleset) > maxFirewallRulesetBytes {
		ruleset = ruleset[:maxFirewallRulesetBytes]
		b.Truncated = true
	}
	b.Ruleset = ruleset

	tables := 0
	seen := map[string]bool{}
	addPort := func(entry string) {
		if seen[entry] {
			return
		}
		seen[entry] = true
		if len(b.Ports) >= MaxFirewallList {
			b.Truncated = true
			return
		}
		b.Ports = append(b.Ports, entry)
	}
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "table "):
			tables++
		case nftRuleRe.MatchString(t) && !strings.HasPrefix(t, "type ") && !strings.HasPrefix(t, "policy "):
			b.Rules++
			if nftAcceptRe.MatchString(t) {
				for _, m := range nftDportRe.FindAllStringSubmatch(t, -1) {
					proto := m[1]
					if m[2] != "" {
						for _, tok := range strings.Split(m[2], ",") {
							tok = strings.TrimSpace(tok)
							if tok == "" {
								continue
							}
							addPort(tok + "/" + proto)
						}
					} else if m[3] != "" {
						addPort(m[3] + "/" + proto)
					}
				}
			}
		}
	}
	b.Active = tables > 0
	return b, nil
}
