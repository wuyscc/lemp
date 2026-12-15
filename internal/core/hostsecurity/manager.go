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
	"path/filepath"
	"slices"
	"strings"
	"time"

	"meow/internal/core/hostlock"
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

func (m Manager) path(name string) string { return sys.NewRoot(m.Root).Path(name) }

func (m Manager) run(ctx context.Context, name string, args ...string) (string, error) {
	return m.command(ctx, "", name, args...)
}

func (m Manager) command(ctx context.Context, input, name string, args ...string) (string, error) {
	res, err := m.Runner.Run(ctx, sys.Cmd{Name: name, Args: args, Env: []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}, Stdin: strings.NewReader(input)})
	if err != nil {
		return string(res.Stdout), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(res.Stderr)))
	}
	return string(res.Stdout), nil
}

func (m Manager) active(ctx context.Context, unit string) bool {
	out, err := m.run(ctx, "systemctl", "is-active", unit)
	return err == nil && strings.TrimSpace(out) == "active"
}

func (m Manager) lock(ctx context.Context) (context.Context, func(), error) {
	return hostlock.Acquire(ctx, hostlock.Config(m.Root), hostlock.Options{Wait: 5 * time.Second})
}

func (m Manager) bin() string {
	if m.Bin == "" {
		return "/usr/local/bin/meow"
	}
	return m.Bin
}

func (m Manager) write(name string, b []byte, mode os.FileMode) error {
	p := m.path(name)
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	return sys.WriteFileWith(p, b, mode, sys.WriteOptions{SyncDir: true})
}

func (m Manager) remove(name string) error {
	err := os.Remove(m.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// owned reads only Meow-owned regular files. Moving an administrator's file
// into a managed path must never grant Meow authority to rewrite it.
func (m Manager) owned(name string) (string, error) {
	st, err := os.Lstat(m.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() || st.Size() > 64*1024 {
		return "", conflictError(fmt.Sprintf("%s is not a managed regular file", name))
	}
	b, err := os.ReadFile(m.path(name))
	if err != nil {
		return "", err
	}
	marker := managed
	if isManagedFail2banFile(name) {
		marker = fail2banManaged
	}
	if !strings.HasPrefix(string(b), marker) {
		return "", conflictError(fmt.Sprintf("%s is managed outside Meow", name))
	}
	return string(b), nil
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

func (m Manager) lastChange(kind string) *Outcome {
	data, err := os.ReadFile(m.path(Dir + "/last-" + kind + ".json"))
	if err != nil {
		return nil
	}
	var outcome Outcome
	if json.Unmarshal(data, &outcome) != nil {
		return nil
	}
	return &outcome
}

func (m Manager) complete(st *staged, state string) error {
	if err := m.remove(Dir + "/pending.json"); err != nil {
		return err
	}
	data, err := json.Marshal(Outcome{State: state, At: time.Now().UTC()})
	if err == nil {
		// A status write cannot undo the completed host transaction.
		_ = m.write(Dir+"/last-"+st.Kind+".json", data, 0600)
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

func (m Manager) pending() (*staged, error) {
	b, err := os.ReadFile(m.path(Dir + "/pending.json"))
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
func (m Manager) stageTrial(ctx context.Context, st *staged, apply func(context.Context) error) (*Pending, error) {
	if err := st.validate(); err != nil {
		return nil, err
	}
	if err := m.reserve(ctx, st); err != nil {
		return nil, err
	}
	if err := apply(ctx); err != nil {
		return nil, errors.Join(err, m.revert(ctx, st, false))
	}
	return &st.Pending, nil
}

func (m Manager) Pending() (*Pending, error) {
	st, err := m.pending()
	if st == nil || err != nil {
		return nil, err
	}
	return &st.Pending, nil
}

func (m Manager) reserve(ctx context.Context, st *staged) error {
	if current, err := m.pending(); err != nil {
		return err
	} else if current != nil {
		return conflictError("a change is already awaiting confirmation")
	}
	st.Previous = make(map[string]string, len(st.Final))
	for _, name := range slices.Sorted(maps.Keys(st.Final)) {
		before, err := m.owned(name)
		if err != nil {
			return err
		}
		// Firewall jails remain untouched during the trial. Take their snapshot
		// when confirmation is about to write them.
		if !isNFTFail2banFile(name) {
			st.Previous[name] = before
		}
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	st.ID = hex.EncodeToString(nonce[:])
	st.Deadline = time.Now().UTC().Add(5 * time.Minute)
	bin := m.bin()
	if bin != "/usr/local/bin/meow" && bin != "/usr/bin/meow" {
		return errors.New("security recovery requires Meow at its system install path")
	}
	if _, err := m.owned(recoverUnit); err != nil {
		return err
	}
	body := managed + "[Unit]\nDescription=Revert unconfirmed Meow security changes at boot\nDefaultDependencies=no\nAfter=local-fs.target\nBefore=ssh.service sshd.service ssh.socket sshd.socket nftables.service meow-nftables.service fail2ban.service\nConditionPathExists=" + Dir + "/pending.json\n[Service]\nType=oneshot\nExecStart=" + bin + " security recover boot\n[Install]\nWantedBy=sysinit.target\n"
	if err := m.write(recoverUnit, []byte(body), 0644); err != nil {
		return err
	}
	if _, err := m.run(ctx, "systemctl", "enable", "meow-security-recover.service"); err != nil {
		return err
	}
	if err := m.writePending(st); err != nil {
		return err
	}
	_, err := (hostunit.Runner{Sys: m.Runner}).ScheduleTimer(ctx, hostunit.TimerSpec{
		UnitPrefix: "meow-security-revert-", UnitID: st.ID, OnActive: 5 * time.Minute,
		Command: []string{bin, "security", "recover", st.ID},
	})
	if err != nil {
		return errors.Join(err, m.remove(Dir+"/pending.json"))
	}
	return nil
}

func (m Manager) writePending(st *staged) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return m.write(Dir+"/pending.json", data, 0600)
}

func (m Manager) files(values map[string]string) error {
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
			failure = errors.Join(failure, m.remove(path))
		} else {
			failure = errors.Join(failure, m.write(path, []byte(body), 0644))
		}
	}
	return failure
}

func (m Manager) revert(ctx context.Context, st *staged, boot bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err := m.files(st.Previous)
	switch st.Kind {
	case "ssh":
		err = errors.Join(err, m.recoverSSH(ctx, st, boot))
	case "nftables":
		err = errors.Join(err, m.recoverNFT(ctx, st, boot))
	}
	if err == nil {
		err = m.complete(st, "reverted")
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
	ctx, unlock, err := hostlock.Acquire(ctx, hostlock.Config(m.Root), hostlock.Options{Wait: time.Minute})
	if err != nil {
		return err
	}
	defer unlock()
	st, err := m.pending()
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
		return m.revert(ctx, st, boot)
	}
	if !time.Now().Before(st.Deadline) {
		return errors.Join(conflictError("the confirmation expired"), m.revert(ctx, st, false))
	}
	if err := m.commit(ctx, st); err != nil {
		return errors.Join(err, m.revert(ctx, st, false))
	}
	return m.complete(st, "applied")
}

// Recover is used by the expiry timer. Ignore a stale timer without touching
// a subsequent operation.
func (m Manager) Recover(ctx context.Context, id string) error {
	ctx, unlock, err := hostlock.Acquire(ctx, hostlock.Config(m.Root), hostlock.Options{Wait: time.Minute})
	if err != nil {
		return err
	}
	defer unlock()
	st, err := m.pending()
	if st == nil || err != nil || st.ID != id {
		return err
	}
	return m.revert(ctx, st, false)
}

func (m Manager) commit(ctx context.Context, st *staged) error {
	switch st.Kind {
	case "ssh":
		return m.commitSSH(ctx, st)
	case "nftables":
		return m.commitNFT(ctx, st)
	default:
		return errors.New("unknown pending security operation")
	}
}
