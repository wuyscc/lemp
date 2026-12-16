package hostsecurity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

type NFTArgs struct {
	Ports []int `json:"ports" validate:"max=32,dive,min=1,max=65535"`
}

type NFTStatus struct {
	Installed  bool     `json:"installed"`
	Managed    bool     `json:"managed"`
	Blocked    bool     `json:"blocked"`
	Ports      []int    `json:"ports"`
	SSHPorts   []int    `json:"ssh_ports"`
	Rules      string   `json:"rules,omitempty"`
	Pending    *Pending `json:"pending"`
	LastChange *Outcome `json:"last_change"`
}

type nftRules struct {
	own   bool
	input bool
}

func (t trialManager) nftRules(ctx context.Context) (nftRules, error) {
	out, err := t.run(ctx, "nft", "-j", "list", "ruleset")
	if err != nil {
		return nftRules{}, err
	}
	var rules struct {
		Nftables []struct {
			Table *struct{ Family, Name, Comment string }
			Chain *struct{ Family, Table, Hook string }
		}
	}
	if err := json.Unmarshal([]byte(out), &rules); err != nil {
		return nftRules{}, err
	}
	var res nftRules
	for _, obj := range rules.Nftables {
		if tbl := obj.Table; tbl != nil && tbl.Family == "inet" && tbl.Name == "meow_host" {
			if tbl.Comment != "Managed by meow security" && !t.hasNftOwnershipComment(ctx, tbl.Comment) {
				return nftRules{}, conflictError("inet meow_host is managed outside Meow")
			}
			res.own = true
		}
		// The packaged Fail2ban nft action owns this enforcement chain.
		if c := obj.Chain; c != nil && c.Hook == "input" && c.Table != "meow_host" &&
			c.Table != "f2b-table" {
			res.input = true
		}
	}
	return res, nil
}

// Older nft versions report table comments in text output only.
func (t trialManager) hasNftOwnershipComment(ctx context.Context, comment string) bool {
	if comment != "" {
		return false
	}
	out, err := t.run(ctx, "nft", "list", "table", "inet", "meow_host")
	if err != nil {
		return false
	}
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "table inet meow_host {" {
			continue
		}
		return strings.TrimSuffix(line, ";") == `comment "Managed by meow security"`
	}
	return false
}

func renderNft(ssh, extra []int) string {
	ports := append([]int{80, 443}, ssh...)
	ports = append(ports, extra...)
	slices.Sort(ports)
	ports = slices.Compact(ports)
	list := func(values []int) string {
		out := make([]string, 0, len(values))
		for _, p := range values {
			out = append(out, strconv.Itoa(p))
		}
		return strings.Join(out, ", ")
	}
	return managed + "# Extra TCP ports: " + list(extra) + "\n" +
		"table inet meow_host {\n comment \"Managed by meow security\"\n chain input {\n" +
		"  type filter hook input priority filter; policy drop;\n" +
		"  iifname \"lo\" accept\n  ct state established,related accept\n" +
		"  ip protocol 1 accept comment \"ICMPv4\"\n  meta l4proto 58 accept comment \"ICMPv6\"\n" +
		"  ip protocol 17 udp sport 67 udp dport 68 accept\n" +
		"  meta nfproto ipv6 udp sport 547 udp dport 546 accept\n" +
		"  tcp dport { " + list(ports) + " } accept\n }\n}\n"
}

func nftExtra(body string) ([]int, error) {
	if body == "" {
		return nil, nil
	}
	_, after, ok := strings.Cut(body, "# Extra TCP ports: ")
	if !ok {
		return nil, conflictError("missing managed port list")
	}
	line, _, _ := strings.Cut(after, "\n")
	var result []int
	for _, token := range strings.Split(line, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		p, err := strconv.Atoi(token)
		if err != nil || p < 1 || p > 65535 {
			return nil, conflictError("invalid managed port list")
		}
		result = append(result, p)
	}
	return result, nil
}

func (m Manager) NFT(ctx context.Context) (NFTStatus, error) {
	return m.trials().nft(ctx)
}

func (t trialManager) nft(ctx context.Context) (NFTStatus, error) {
	ssh, _ := t.sshConfig(ctx)
	status := NFTStatus{SSHPorts: ssh.Ports, LastChange: t.lastChange("nftables")}
	if _, err := t.run(ctx, "nft", "--version"); err != nil {
		return status, nil
	}
	status.Installed = true
	rules, err := t.nftRules(ctx)
	if err != nil {
		status.Blocked = true
		return status, nil
	}
	persisted, err := t.owned(nftFile)
	if err != nil {
		return status, err
	}
	status.Managed = persisted != ""
	status.Blocked = rules.input || t.otherFirewall(ctx)
	if rules.own {
		if out, err := t.run(ctx, "nft", "list", "table", "inet", "meow_host"); err == nil {
			status.Rules = strings.TrimSpace(out)
		}
	}
	status.Ports, err = nftExtra(persisted)
	if err != nil {
		return status, err
	}
	if p, pErr := t.pending(); p != nil && pErr == nil && p.Kind == "nftables" {
		status.Pending = &p.Pending
	}
	return status, err
}

func (t trialManager) otherFirewall(ctx context.Context) bool {
	out, _ := t.run(ctx, "ufw", "status")
	return strings.Contains(out, "Status: active") ||
		t.active(ctx, "firewalld.service") || t.active(ctx, "nftables.service")
}

func (m Manager) ManagesNFT() (bool, error) {
	body, err := m.ops().owned(nftFile)
	return body != "", err
}

func (t trialManager) loadNft(ctx context.Context, body string) error {
	rules, err := t.nftRules(ctx)
	if err != nil {
		return err
	}
	if rules.own {
		body = "delete table inet meow_host\n" + body
	}
	if _, err := t.command(ctx, body, "nft", "-c", "-f", "-"); err != nil {
		return err
	}
	_, err = t.command(ctx, body, "nft", "-f", "-")
	return err
}

func (t trialManager) restoreNft(ctx context.Context, before string) error {
	if before != "" {
		return t.loadNft(ctx, before)
	}
	rules, err := t.nftRules(ctx)
	if err == nil && rules.own {
		_, err = t.run(ctx, "nft", "delete", "table", "inet", "meow_host")
	}
	return err
}

func (m Manager) LoadNft(ctx context.Context) error {
	return m.trials().loadPersistedNft(ctx)
}

func (t trialManager) loadPersistedNft(ctx context.Context) error {
	ctx, unlock, err := t.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	body, err := t.owned(nftFile)
	if err != nil || body == "" {
		return err
	}
	rules, err := t.nftRules(ctx)
	if err != nil {
		return err
	}
	if rules.input || t.otherFirewall(ctx) {
		return conflictError("another firewall manages input traffic")
	}
	return t.loadNft(ctx, body)
}

func (m Manager) StageNFTArgs(ctx context.Context, args NFTArgs) (*Pending, error) {
	return m.StageNFT(ctx, args.Ports)
}

func (m Manager) StageNFT(ctx context.Context, ports []int) (*Pending, error) {
	return m.trials().stageNFT(ctx, ports, nil)
}

// StageNFTWithPackages lets the CLI supply missing dependencies and the
// distribution's Fail2ban backend. The callback runs outside the Config lock.
func (m Manager) StageNFTWithPackages(ctx context.Context, ports []int, prepare func(context.Context) (string, error)) (*Pending, error) {
	return m.trials().stageNFT(ctx, ports, prepare)
}

func (t trialManager) nftUnitBody() string {
	return managed + "[Unit]\nDescription=Meow native nftables firewall\nDefaultDependencies=no\nAfter=local-fs.target meow-security-recover.service\nWants=network-pre.target\nBefore=network-pre.target fail2ban.service\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=" + t.bin() + " security nft-load\n[Install]\nWantedBy=multi-user.target\n"
}

func (t trialManager) enabled(ctx context.Context, unit string) bool {
	out, err := t.run(ctx, "systemctl", "is-enabled", unit)
	if err != nil {
		return false
	}
	state := strings.TrimSpace(out)
	return state == "enabled" || state == "enabled-runtime"
}

func (t trialManager) disableStockFirewalls(ctx context.Context) error {
	if t.active(ctx, "firewalld.service") || t.enabled(ctx, "firewalld.service") {
		if _, err := t.run(ctx, "systemctl", "disable", "--now", "firewalld.service"); err != nil {
			return err
		}
		if _, err := t.run(ctx, "nft", "list", "table", "inet", "firewalld"); err == nil {
			if _, err := t.run(ctx, "nft", "delete", "table", "inet", "firewalld"); err != nil {
				return err
			}
		}
	}
	out, _ := t.run(ctx, "ufw", "status")
	ufwActive := strings.Contains(out, "Status: active")
	svcActive := t.active(ctx, "ufw.service")
	svcEnabled := t.enabled(ctx, "ufw.service")
	if ufwActive {
		if _, err := t.run(ctx, "ufw", "disable"); err != nil {
			return err
		}
	}
	if ufwActive || svcActive || svcEnabled {
		if _, err := t.run(ctx, "systemctl", "disable", "--now", "ufw.service"); err != nil && (svcActive || svcEnabled) {
			return err
		}
	}
	if t.active(ctx, "nftables.service") || t.enabled(ctx, "nftables.service") {
		if _, err := t.run(ctx, "systemctl", "disable", "--now", "nftables.service"); err != nil {
			return err
		}
	}
	return nil
}

func (t trialManager) nftManagedFiles(sshPorts, extra []int, backend string) map[string]string {
	files := map[string]string{
		nftFile:     renderNft(sshPorts, extra),
		nftJailFile: managed + "[DEFAULT]\nbanaction = nftables-multiport\n",
		nftUnit:     t.nftUnitBody(),
	}
	if backend != "" {
		maps.Copy(files, Fail2banFiles("nftables-multiport", backend, sshPorts[0]))
	}
	return files
}

// ApplyFreshNFT configures Meow's native nftables firewall and base Fail2ban
// jails during a fresh installation, disabling any pre-enabled stock firewall.
func (m Manager) ApplyFreshNFT(ctx context.Context, backend string, sshPort int) error {
	return m.trials().applyFreshNFT(ctx, backend, sshPort)
}

func (t trialManager) applyFreshNFT(ctx context.Context, backend string, sshPort int) error {
	return t.applyManagedFail2banTransaction(
		ctx,
		func(ctx context.Context) error {
			if err := t.disableStockFirewalls(ctx); err != nil {
				return err
			}
			rules, err := t.nftRules(ctx)
			if err != nil {
				return err
			}
			if rules.input {
				return conflictError("an unmanaged nftables input policy is active")
			}
			return nil
		},
		func(ctx context.Context) map[string]string {
			if sshPort <= 0 {
				sshPort = 22
			}
			sshPorts := []int{sshPort}
			if ssh, err := t.sshConfig(ctx); err == nil && len(ssh.Ports) > 0 {
				sshPorts = append(sshPorts, ssh.Ports...)
			}
			slices.Sort(sshPorts)
			sshPorts = slices.Compact(sshPorts)
			return t.nftManagedFiles(sshPorts, nil, backend)
		},
		func(ctx context.Context, final, previous map[string]string) error {
			if err := t.loadNft(ctx, final[nftFile]); err != nil {
				return err
			}
			if _, err := t.run(ctx, "systemctl", "enable", "meow-nftables.service"); err != nil {
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer cancel()
				return errors.Join(err, t.restoreNft(rctx, previous[nftFile]))
			}
			return nil
		},
		func(rctx context.Context, previous map[string]string) error {
			var rerr error
			if previous[nftUnit] == "" {
				_, dErr := t.run(rctx, "systemctl", "disable", "meow-nftables.service")
				rerr = errors.Join(rerr, dErr)
			}
			return errors.Join(rerr, t.restoreNft(rctx, previous[nftFile]))
		},
	)
}

func (t trialManager) stageNFT(ctx context.Context, ports []int, prepare func(context.Context) (string, error)) (*Pending, error) {
	if len(ports) > 32 {
		return nil, validationFieldError("ports", "at most 32 extra TCP ports are supported")
	}
	ports = slices.Clone(ports)
	slices.Sort(ports)
	ports = slices.Compact(ports)
	for _, port := range ports {
		if port < 1 || port > 65535 {
			return nil, validationFieldError("ports", "TCP ports must be between 1 and 65535")
		}
	}
	var backend string
	if prepare != nil {
		if _, err := t.nftTrialSSH(ctx, false); err != nil {
			return nil, err
		}
		for _, name := range []string{
			nftFile, nftUnit, nftJailFile, recoverUnit,
			Fail2banJailFile, Fail2banBadReqFilter, Fail2banProbeFilter, ExtendedProbeFilter,
		} {
			if _, err := t.owned(name); err != nil {
				return nil, err
			}
		}
		var err error
		if backend, err = prepare(ctx); err != nil {
			return nil, err
		}
	}
	ctx, unlock, err := t.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	ssh, err := t.nftTrialSSH(ctx, true)
	if err != nil {
		return nil, err
	}
	st := &staged{
		Pending: Pending{Kind: "nftables", Ports: ports},
		Final:   t.nftManagedFiles(ssh.Ports, ports, backend),
	}
	return t.stageTrial(ctx, st, func(ctx context.Context) error {
		return t.loadNft(ctx, st.Final[nftFile])
	})
}

func (t trialManager) nftTrialSSH(ctx context.Context, requireNFT bool) (SSHStatus, error) {
	if pending, err := t.pending(); err != nil {
		return SSHStatus{}, err
	} else if pending != nil {
		return SSHStatus{}, conflictError(fmt.Sprintf("finish the pending %s change first", pending.Kind))
	}
	status, err := t.nft(ctx)
	if err != nil {
		return SSHStatus{}, err
	}
	if status.Blocked || (!status.Installed && (requireNFT || t.otherFirewall(ctx))) {
		return SSHStatus{}, conflictError("nftables must be installed and available as the only host firewall")
	}
	ssh, err := t.ssh(ctx)
	if err != nil || ssh.Service == "" || len(ssh.Ports) == 0 {
		return SSHStatus{}, conflictError("could not identify active SSH ports")
	}
	if err := t.verifySSHPorts(ctx, ssh.Ports, ssh.Service); err != nil {
		return SSHStatus{}, err
	}
	return ssh, nil
}

func (t trialManager) commitNFT(ctx context.Context, st *staged) error {
	rules, err := t.nftRules(ctx)
	if err != nil {
		return err
	}
	if rules.input || t.otherFirewall(ctx) {
		return conflictError("another firewall started managing input traffic during the trial")
	}
	if err := t.snapshotFail2ban(ctx, st); err != nil {
		return err
	}
	if err := t.files(st.Final); err != nil {
		return err
	}
	if err := t.loadNft(ctx, st.Final[nftFile]); err != nil {
		return err
	}
	if _, err := t.run(ctx, "systemctl", "enable", "meow-nftables.service"); err != nil {
		return err
	}
	if st.Fail2ban != nil {
		return t.applyFail2ban(ctx, st.Fail2ban)
	}
	return t.reloadJails(ctx)
}

func (t trialManager) recoverNFT(ctx context.Context, st *staged, boot bool) error {
	var err error
	if !boot {
		err = t.restoreNft(ctx, st.Previous[nftFile])
		if _, jailChanged := st.Previous[nftJailFile]; jailChanged && st.Fail2ban == nil {
			err = errors.Join(err, t.reloadJails(ctx))
		}
	}
	if st.Fail2ban != nil {
		err = errors.Join(err, t.restoreFail2ban(ctx, st.Fail2ban, boot))
	}
	if st.Previous[nftFile] == "" && st.Previous[nftUnit] == "" {
		// A failed enable can leave the link after restoring the previous files.
		err = errors.Join(err, t.remove("/etc/systemd/system/multi-user.target.wants/meow-nftables.service"))
	}
	return err
}

const (
	ExtendedProbeJail   = "meow-nginx-config-probe"
	ExtendedProbeFilter = "/etc/fail2ban/filter.d/" + ExtendedProbeJail + ".conf"
	extendedProbeMarker = "# Additional probe signatures enabled\n"
)

var (
	ErrExtendedProbeFilterMissing = errors.New("install the additional probe filter with sudo meow security harden")
	ErrInvalidProbePolicy         = errors.New("invalid probe mode or proxy list")
	ErrTrustedProxiesRequired     = errors.New("enter the addresses or CIDRs of the trusted proxies")
	ErrInvalidTrustedProxy        = errors.New("trusted proxies must be IP addresses or non-default CIDRs")
)
