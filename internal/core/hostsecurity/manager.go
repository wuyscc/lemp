// Package hostsecurity manages the host settings shared by the CLI and panel.
package hostsecurity

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"meow/internal/core/hostunit"
	"meow/internal/core/sys"
)

const (
	Dir           = "/etc/meow-lemp/security"
	sshFile       = "/etc/ssh/sshd_config.d/00-meow-security.conf"
	sshSocketFile = "/etc/systemd/system/ssh.socket.d/90-meow-security.conf"
	sshJailFile   = "/etc/fail2ban/jail.d/99-meow-ssh-port.local"
	probeFile     = "/etc/fail2ban/jail.d/zz-meow-proxy.local"
	nftJailFile   = "/etc/fail2ban/jail.d/99-meow-nftables.local"
	nftFile       = Dir + "/nftables.nft"
	nftUnit       = "/etc/systemd/system/meow-nftables.service"
	recoverUnit   = "/etc/systemd/system/meow-security-recover.service"
	managed       = "# Managed by meow security\n"
)

type Manager struct {
	Root   string
	Runner sys.Runner
	Bin    string
	Family string
}

type trialManager struct {
	hostOps
}

func (m Manager) trials() trialManager {
	return trialManager{m.ops()}
}

type Pending struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Deadline time.Time `json:"deadline"`
	Ports    []int     `json:"ports,omitempty"`
}

type Outcome struct {
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

func (t trialManager) lastChange(kind string) *Outcome {
	data, err := os.ReadFile(t.path(Dir + "/last-" + kind + ".json"))
	if err != nil {
		return nil
	}
	var outcome Outcome
	if json.Unmarshal(data, &outcome) != nil {
		return nil
	}
	return &outcome
}

func (t trialManager) complete(st *staged, state string) error {
	if err := t.remove(Dir + "/pending.json"); err != nil {
		return err
	}
	data, err := json.Marshal(Outcome{State: state, At: time.Now().UTC()})
	if err == nil {
		// A status write cannot undo the completed host transaction.
		_ = t.write(Dir+"/last-"+st.Kind+".json", data, 0600)
	}
	return nil
}

type staged struct {
	Pending
	Previous map[string]string
	Final    map[string]string
	Socket   bool
	Unit     string
	Label    int
	Fail2ban *fail2banRuntime `json:",omitempty"`
}

func (t trialManager) pending() (*staged, error) {
	b, err := os.ReadFile(t.path(Dir + "/pending.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var st staged
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, err
	}
	if err := st.validate(); err != nil {
		return nil, err
	}
	return &st, nil
}

func (st *staged) validate() error {
	switch st.Kind {
	case "ssh":
		if len(st.Ports) < 1 || len(st.Ports) > 2 || !slices.Contains([]string{"ssh.service", "sshd.service", "ssh.socket", "sshd.socket"}, st.Unit) {
			return errors.New("invalid pending SSH settings")
		}
	case "nftables":
	default:
		return errors.New("unknown pending security operation")
	}
	return nil
}

// stageTrial is called with the Config lock held. Both resources reserve
// recovery before writing live state, and unwind with a fresh time budget.
func (t trialManager) stageTrial(ctx context.Context, st *staged, apply func(context.Context) error) (*Pending, error) {
	if err := st.validate(); err != nil {
		return nil, err
	}
	if err := t.reserve(ctx, st); err != nil {
		return nil, err
	}
	if err := apply(ctx); err != nil {
		return nil, errors.Join(err, t.revert(ctx, st, false))
	}
	return &st.Pending, nil
}

func (m Manager) Pending() (*Pending, error) {
	st, err := m.trials().pending()
	if st == nil || err != nil {
		return nil, err
	}
	return &st.Pending, nil
}

func (t trialManager) reserve(ctx context.Context, st *staged) error {
	if current, err := t.pending(); err != nil {
		return err
	} else if current != nil {
		return conflictError("a change is already awaiting confirmation")
	}
	// Firewall jails remain untouched during the trial. Take their snapshot
	// when confirmation is about to write them.
	prev, err := t.snapshotOwned(st.Final, func(name string) bool {
		return !isNFTFail2banFile(name)
	})
	if err != nil {
		return err
	}
	st.Previous = prev
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	st.ID = hex.EncodeToString(nonce[:])
	st.Deadline = time.Now().UTC().Add(5 * time.Minute)
	bin := t.bin()
	if bin != "/usr/local/bin/meow" && bin != "/usr/bin/meow" {
		return errors.New("security recovery requires Meow at its system install path")
	}
	if _, err := t.owned(recoverUnit); err != nil {
		return err
	}
	body := managed + "[Unit]\nDescription=Revert unconfirmed Meow security changes at boot\nDefaultDependencies=no\nAfter=local-fs.target\nBefore=ssh.service sshd.service ssh.socket sshd.socket nftables.service meow-nftables.service fail2ban.service\nConditionPathExists=" + Dir + "/pending.json\n[Service]\nType=oneshot\nExecStart=" + bin + " security recover boot\n[Install]\nWantedBy=sysinit.target\n"
	if err := t.write(recoverUnit, []byte(body), 0644); err != nil {
		return err
	}
	if _, err := t.run(ctx, "systemctl", "enable", "meow-security-recover.service"); err != nil {
		return err
	}
	if err := t.writePending(st); err != nil {
		return err
	}
	_, err = (hostunit.Runner{Sys: t.Runner}).ScheduleTimer(ctx, hostunit.TimerSpec{
		UnitPrefix: "meow-security-revert-", UnitID: st.ID, OnActive: 5 * time.Minute,
		Command: []string{bin, "security", "recover", st.ID},
	})
	if err != nil {
		return errors.Join(err, t.remove(Dir+"/pending.json"))
	}
	return nil
}

func (t trialManager) writePending(st *staged) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return t.write(Dir+"/pending.json", data, 0600)
}

// snapshotOwned reads the current Meow-owned contents of each path in paths
// in sorted order. When include is non-nil, ownership is still verified for
// every path, but only paths where include(path) is true are recorded.
func (t trialManager) snapshotOwned(paths map[string]string, include func(string) bool) (map[string]string, error) {
	previous := make(map[string]string, len(paths))
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		before, err := t.owned(name)
		if err != nil {
			return nil, err
		}
		if include == nil || include(name) {
			previous[name] = before
		}
	}
	return previous, nil
}

func (t trialManager) files(values map[string]string) error {
	var failure error
	for path, body := range values {
		switch path {
		case sshFile, sshSocketFile, sshJailFile, nftFile, nftUnit, nftJailFile:
		default:
			if !isManagedFail2banFile(path) {
				return fmt.Errorf("invalid recovery path %q", path)
			}
		}
		if body == "" {
			failure = errors.Join(failure, t.remove(path))
		} else {
			failure = errors.Join(failure, t.write(path, []byte(body), 0644))
		}
	}
	return failure
}

func (t trialManager) revert(ctx context.Context, st *staged, boot bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err := t.files(st.Previous)
	switch st.Kind {
	case "ssh":
		err = errors.Join(err, t.recoverSSH(ctx, st, boot))
	case "nftables":
		err = errors.Join(err, t.recoverNFT(ctx, st, boot))
	}
	if err == nil {
		err = t.complete(st, "reverted")
	}
	return err
}

type FinishArgs struct {
	ID       string `json:"id" validate:"required,len=24,hexadecimal"`
	Decision string `json:"decision" validate:"required,oneof=confirm cancel"`
}

func (m Manager) FinishChange(ctx context.Context, args FinishArgs) (struct{}, error) {
	if _, err := hex.DecodeString(args.ID); err != nil || len(args.ID) != 24 || (args.Decision != "confirm" && args.Decision != "cancel") {
		return struct{}{}, validationError("an operation ID and confirm or cancel are required")
	}
	return struct{}{}, m.Finish(ctx, args.ID, args.Decision == "confirm", false)
}

func (m Manager) Finish(ctx context.Context, id string, confirm, boot bool) error {
	return m.trials().finish(ctx, id, confirm, boot)
}

func (t trialManager) finish(ctx context.Context, id string, confirm, boot bool) error {
	ctx, unlock, err := t.lockWait(ctx, time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := t.pending()
	if err != nil {
		return err
	}
	if st == nil {
		if confirm {
			return conflictError("no change is awaiting confirmation")
		}
		return nil
	}
	if !boot && id != st.ID {
		return conflictError("this security operation is no longer pending")
	}
	if !confirm || boot {
		return t.revert(ctx, st, boot)
	}
	if !time.Now().Before(st.Deadline) {
		return errors.Join(conflictError("the confirmation expired"), t.revert(ctx, st, false))
	}
	if err := t.commit(ctx, st); err != nil {
		return errors.Join(err, t.revert(ctx, st, false))
	}
	return t.complete(st, "applied")
}

// Recover is used by the expiry timer. Ignore a stale timer without touching
// a subsequent operation.
func (m Manager) Recover(ctx context.Context, id string) error {
	return m.trials().recover(ctx, id)
}

func (t trialManager) recover(ctx context.Context, id string) error {
	ctx, unlock, err := t.lockWait(ctx, time.Minute)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := t.pending()
	if st == nil || err != nil || st.ID != id {
		return err
	}
	return t.revert(ctx, st, false)
}

func (t trialManager) commit(ctx context.Context, st *staged) error {
	switch st.Kind {
	case "ssh":
		return t.commitSSH(ctx, st)
	case "nftables":
		return t.commitNFT(ctx, st)
	default:
		return errors.New("unknown pending security operation")
	}
}
