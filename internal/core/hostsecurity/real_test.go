package hostsecurity

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
)

// The real test alters the firewall and SSH listener. Run it only in a
// disposable systemd container or VM with Meow installed in /usr/local/bin.
func TestRealSecurityTrials(t *testing.T) {
	if os.Getenv("MEOW_REAL_HOST_SECURITY") != "1" {
		t.Skip("requires a disposable systemd host with OpenSSH and nftables")
	}
	m := Manager{Runner: sys.Exec{}}
	if os.Getenv("MEOW_REAL_HOST_SECURITY_NO_SYSTEMD") == "1" {
		m.Runner = realNoSystemd{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	checkSSH := func(port int) {
		t.Helper()
		conn, err := net.DialTimeout("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 3*time.Second)
		if err != nil {
			t.Fatalf("connect to SSH port %d: %v", port, err)
		}
		defer conn.Close()
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var banner [128]byte
		n, err := conn.Read(banner[:])
		if err != nil || !strings.HasPrefix(string(banner[:n]), "SSH-") {
			t.Fatalf("port %d SSH banner: %q, %v", port, banner[:n], err)
		}
	}

	ssh, err := m.SSH(ctx)
	if err != nil || !ssh.Editable || len(ssh.Ports) != 1 {
		t.Fatalf("SSH status %+v: %v", ssh, err)
	}
	checkSSH(ssh.Port)
	trialConfig := ssh.SSHSettings
	trialConfig.Port = 2222
	trial, err := m.StageSSH(ctx, trialConfig)
	if err != nil {
		t.Fatalf("stage SSH: %v", err)
	}
	checkSSH(ssh.Port)
	checkSSH(2222)
	if !slices.Equal(trial.Ports, []int{ssh.Port, 2222}) {
		t.Fatalf("SSH trial reports unexpected ports: %+v", trial)
	}
	if err := m.Finish(ctx, trial.ID, false, false); err != nil {
		t.Fatalf("cancel trial: %v", err)
	}
	checkSSH(ssh.Port)
	next, err := m.SSH(ctx)
	if err != nil || !slices.Equal(next.Ports, ssh.Ports) || next.LastChange == nil || next.LastChange.State != "reverted" {
		t.Fatalf("SSH after cancellation: %+v, %v", next, err)
	}

	trial, err = m.StageNFT(ctx, []int{8443})
	if err != nil {
		t.Fatalf("stage native firewall: %v", err)
	}
	checkSSH(ssh.Port)
	if live, err := m.trials().nftRules(ctx); err != nil || !live.own {
		t.Fatalf("expected native firewall in kernel: %+v, %v", live, err)
	}
	if err := m.Finish(ctx, trial.ID, true, false); err != nil {
		t.Fatalf("confirm native firewall: %v", err)
	}
	if status, err := m.NFT(ctx); err != nil || !status.Managed || !slices.Equal(status.Ports, []int{8443}) {
		t.Fatalf("native firewall status: %+v, %v", status, err)
	}
	checkSSH(ssh.Port)
}

// realNoSystemd exercises real listener and nftables operations in a private
// container whose PID 1 is not systemd. The systemd unit and timer calls are
// simulated in this mode only.
type realNoSystemd struct{}

func (realNoSystemd) Run(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
	switch cmd.String() {
	case "systemctl is-active ssh.service":
		return sys.Result{Stdout: []byte("active\n")}, nil
	case "systemctl reload ssh.service":
		pid, err := os.ReadFile("/run/sshd.pid")
		if err != nil {
			return sys.Result{}, err
		}
		return (sys.Exec{}).Run(ctx, sys.Cmd{Name: "kill", Args: []string{"-HUP", strings.TrimSpace(string(pid))}})
	}
	if cmd.Name == "systemctl" && len(cmd.Args) > 0 {
		switch cmd.Args[0] {
		case "is-active":
			return sys.Result{}, errors.New("inactive")
		case "enable":
			return sys.Result{}, nil
		}
	}
	if cmd.Name == "systemd-run" {
		return sys.Result{}, nil
	}
	return (sys.Exec{}).Run(ctx, cmd)
}
