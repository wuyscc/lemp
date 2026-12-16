package hostsecurity

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"meow/internal/core/hostlock"
)

const (
	probeStatePath   = "/var/lib/lemp/probe-monitor/state.json"
	probeLog         = "/var/log/nginx/meow-probes/access.log"
	probeTimer       = "meow-probe-monitor.timer"
	probeService     = "meow-probe-monitor.service"
	probeWindow      = 10 * time.Minute
	probeBlockTime   = time.Hour
	probeRetention   = 7 * 24 * time.Hour
	maxProbeFindings = 10000
	maxProbeBlocks   = 1000
)

type ProbeMonitorConfig struct {
	Mode       string   `json:"mode"`
	Reputation bool     `json:"reputation"`
	Allow      []string `json:"allow"`
}

type ProbeFinding struct {
	ID               string    `json:"id"`
	Site             string    `json:"site"`
	Address          string    `json:"address"`
	Rule             string    `json:"rule"`
	Count            int       `json:"count"`
	LastSeen         time.Time `json:"last_seen"`
	PossibleExposure bool      `json:"possible_exposure"`
	Dismissed        bool      `json:"dismissed"`
	Sources          []string  `json:"sources,omitempty"`
}

type ProbeBlock struct {
	Address string    `json:"address"`
	Until   time.Time `json:"until"`
}

type ProbeMonitorStatus struct {
	Config    ProbeMonitorConfig `json:"config"`
	Proxy     bool               `json:"proxy"`
	Findings  []ProbeFinding     `json:"findings"`
	Blocks    []ProbeBlock       `json:"blocks"`
	Uncovered []string           `json:"uncovered"`
	Feeds     []ProbeFeedStatus  `json:"feeds"`
	LastRun   *time.Time         `json:"last_run"`
	Error     string             `json:"error"`
	More      bool               `json:"more"`
}

type ProbeMonitorQuery struct {
	Offset int `json:"offset" validate:"min=0,max=10000"`
}

type ProbeFindingAction struct {
	ID     string `json:"id" validate:"required,max=32"`
	Action string `json:"action" validate:"required,oneof=dismiss block unblock"`
}

type probeHit struct {
	At   time.Time
	Rule string
}

type probeMonitorState struct {
	ProbeMonitorStatus
	Cursor      probeCursor
	ActiveSince time.Time
	Hits        map[string][]probeHit
}

type probeManager struct {
	hostOps
}

func (m Manager) probes() probeManager {
	return probeManager{m.ops()}
}

func (p probeManager) probeLock(ctx context.Context) (context.Context, func(), error) {
	return hostlock.Acquire(ctx, hostlock.Spec{Path: hostlock.Path(p.Root, "probe-monitor"), Label: "probe monitoring", Rank: hostlock.Config(p.Root).Rank - 1}, hostlock.Options{Wait: 3 * time.Second})
}

func (p probeManager) loadProbeMonitor() (probeMonitorState, error) {
	s := probeMonitorState{ProbeMonitorStatus: ProbeMonitorStatus{
		Config: ProbeMonitorConfig{Mode: "off", Allow: []string{}}, Findings: []ProbeFinding{}, Blocks: []ProbeBlock{}, Uncovered: []string{}, Feeds: []ProbeFeedStatus{},
	}, Hits: map[string][]probeHit{}}
	b, err := os.ReadFile(p.path(probeStatePath))
	if err == nil {
		err = json.Unmarshal(b, &s)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if s.Hits == nil {
		s.Hits = map[string][]probeHit{}
	}
	pol, policyErr := p.policy()
	s.Proxy = pol.Mode == "proxy"
	return s, errors.Join(err, policyErr)
}

func (p probeManager) saveProbeMonitor(s probeMonitorState) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return p.write(probeStatePath, b, 0600)
}

func (m Manager) ProbeMonitor(_ context.Context, query ProbeMonitorQuery) (ProbeMonitorStatus, error) {
	return m.probes().status(query)
}

func (p probeManager) status(query ProbeMonitorQuery) (ProbeMonitorStatus, error) {
	if query.Offset < 0 || query.Offset > maxProbeFindings {
		return ProbeMonitorStatus{}, validationError("invalid findings offset")
	}
	s, err := p.loadProbeMonitor()
	if err != nil {
		return ProbeMonitorStatus{}, err
	}
	return s.page(query.Offset), nil
}

func (s probeMonitorState) page(offset int) ProbeMonitorStatus {
	out := s.ProbeMonitorStatus
	slices.SortFunc(out.Findings, func(a, b ProbeFinding) int {
		return cmp.Or(b.LastSeen.Compare(a.LastSeen), strings.Compare(a.ID, b.ID))
	})
	start := min(offset, len(out.Findings))
	end := min(start+50, len(out.Findings))
	out.More = end < len(out.Findings)
	out.Findings = out.Findings[start:end]
	return out
}

func normalizeProbeConfig(cfg *ProbeMonitorConfig) error {
	if !slices.Contains([]string{"off", "report", "active"}, cfg.Mode) || len(cfg.Allow) > 128 {
		return validationError("invalid probe mode or allowlist")
	}
	allow := []string{}
	for _, entry := range cfg.Allow {
		if ip, err := netip.ParseAddr(entry); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			allow = append(allow, netip.PrefixFrom(ip, ip.BitLen()).String())
		} else if p, err := netip.ParsePrefix(entry); err == nil && p.Bits() > 0 && !p.Addr().Is4In6() {
			allow = append(allow, p.Masked().String())
		} else {
			return validationError("allowlist entries must be IP addresses or CIDRs")
		}
	}
	slices.Sort(allow)
	cfg.Allow = slices.Compact(allow)
	return nil
}

func (s *probeMonitorState) setConfig(cfg ProbeMonitorConfig, now time.Time) {
	if s.Config.Mode != "active" && cfg.Mode == "active" {
		s.ActiveSince = now
	}
	s.Config = cfg
	if cfg.Mode != "active" {
		s.Blocks = []ProbeBlock{}
		s.Hits = map[string][]probeHit{}
	}
	s.prune(now)
}

func (s *probeMonitorState) blockable(ip netip.Addr) bool {
	if s.Proxy || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() {
		return false
	}
	for _, entry := range s.Config.Allow {
		if p, err := netip.ParsePrefix(entry); err == nil && p.Contains(ip) {
			return false
		}
	}
	return true
}

func (s *probeMonitorState) prune(now time.Time) {
	s.Findings = slices.DeleteFunc(s.Findings, func(f ProbeFinding) bool { return now.Sub(f.LastSeen) > probeRetention })
	s.Blocks = slices.DeleteFunc(s.Blocks, func(b ProbeBlock) bool {
		ip, err := netip.ParseAddr(b.Address)
		return err != nil || !b.Until.After(now) || !s.blockable(ip)
	})
	for ip, hits := range s.Hits {
		hits = slices.DeleteFunc(hits, func(h probeHit) bool { return now.Sub(h.At) > probeWindow })
		if len(hits) == 0 {
			delete(s.Hits, ip)
		} else {
			s.Hits[ip] = hits
		}
	}
}

func (s *probeMonitorState) observe(event probeEvent, now time.Time, feeds []probeFeed) {
	ip, err := netip.ParseAddr(event.Address)
	if err != nil || ip.Zone() != "" || !siteProbeDomain(event.Site) || event.At.Before(now.Add(-probeRetention)) || event.At.After(now.Add(time.Minute)) {
		return
	}
	ip = ip.Unmap()
	rule := probeSignature(event)
	if rule == "" {
		return
	}
	exposure := event.Status >= 200 && event.Status < 300
	// Include exposure in the key so a successful request never affects the
	// enforcement evidence for a rejected probe.
	id := fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%s/%s/%t", event.Site, ip, rule, exposure)))[:32]
	sources := probeSources(ip, feeds, now)
	i := slices.IndexFunc(s.Findings, func(f ProbeFinding) bool { return f.ID == id })
	if i < 0 {
		if len(s.Findings) >= maxProbeFindings {
			return
		}
		s.Findings = append(s.Findings, ProbeFinding{ID: id, Site: event.Site, Address: ip.String(), Rule: rule, PossibleExposure: exposure})
		i = len(s.Findings) - 1
	}
	f := &s.Findings[i]
	f.Count++
	if !event.At.Before(f.LastSeen) {
		f.LastSeen = event.At
		f.Sources = sources
	}
	if exposure || s.Config.Mode != "active" || f.Dismissed || event.At.Before(s.ActiveSince) || now.Sub(event.At) > probeWindow || !s.blockable(ip) {
		return
	}
	key := ip.String()
	if len(s.Hits) >= maxProbeFindings && len(s.Hits[key]) == 0 {
		return
	}
	hits := s.Hits[key]
	if len(hits) >= 32 {
		hits = hits[1:]
	}
	hits = append(hits, probeHit{event.At, rule})
	s.Hits[key] = hits
	if len(hits) >= 3 && (len(sources) > 0 || slices.ContainsFunc(hits, func(h probeHit) bool { return h.Rule != rule })) {
		s.block(ip, now)
	}
}

func (s *probeMonitorState) block(ip netip.Addr, now time.Time) {
	if len(s.Blocks) >= maxProbeBlocks || slices.ContainsFunc(s.Blocks, func(b ProbeBlock) bool { return b.Address == ip.String() }) {
		return
	}
	s.Blocks = append(s.Blocks, ProbeBlock{ip.String(), now.Add(probeBlockTime)})
}
