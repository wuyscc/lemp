package rpc

// Caps keep a response small however large the host's ban list or ruleset is.
const (
	MaxJails        = 50
	MaxBannedIPs    = 100
	MaxFirewallList = 100
)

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
