package rpc

import "meow/internal/core/fail2ban"

const (
	MaxJails        = fail2ban.MaxJails
	MaxBannedIPs    = fail2ban.MaxBannedIPs
	MaxFirewallList = 100
)

type Jail = fail2ban.Jail
type Fail2banResult = fail2ban.Status

type Fail2banChangeArgs struct {
	Jail string `json:"jail"`
	IP   string `json:"ip"`
	Ban  bool   `json:"ban"`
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
