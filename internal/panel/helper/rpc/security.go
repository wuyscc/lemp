package rpc

import (
	"meow/internal/core/fail2ban"
	"meow/internal/core/hostsecurity"
)

const (
	MaxJails        = fail2ban.MaxJails
	MaxBannedIPs    = fail2ban.MaxBannedIPs
	MaxFirewallList = hostsecurity.MaxFirewallList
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
type FirewallBackend = hostsecurity.FirewallBackend

type FirewallResult = hostsecurity.FirewallStatus
