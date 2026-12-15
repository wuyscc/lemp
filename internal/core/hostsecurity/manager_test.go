package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"meow/internal/core/sys"
)

type hostFixture struct {
	cancelOnLoad  context.CancelFunc
	occupiedPort  bool
	manager       Manager
	calls         []string
	ownedTable    bool
	unownedChain  bool
	failLoad      bool
	daemonReloads int
	sshMode       string
	portChecks    []string
	dropInPaths   string
}

func newHostFixture(t *testing.T) *hostFixture {
	t.Helper()
	f := &hostFixture{sshMode: "ssh.service"}
	f.manager = Manager{Root: t.TempDir(), Runner: f}
	if err := f.manager.write("/etc/ssh/sshd_config", []byte("Include /etc/ssh/sshd_config.d/*.conf\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return f
}

var sshPortLine = regexp.MustCompile(`(?m)^Port ([0-9]+)$`)

func (f *hostFixture) Run(ctx context.Context, cmd sys.Cmd) (sys.Result, error) {
	if err := ctx.Err(); err != nil {
		return sys.Result{}, err
	}
	key := cmd.String()
	f.calls = append(f.calls, key)
	ok := func(value string) (sys.Result, error) {
		return sys.Result{Stdout: []byte(value)}, nil
	}
	switch {
	case key == "sshd -T":
		settings, _ := f.manager.owned(sshFile)
		ports := sshPortLine.FindAllStringSubmatch(settings, -1)
		base := "passwordauthentication yes\nkbdinteractiveauthentication no\npermitrootlogin without-password\npubkeyauthentication yes\nmaxauthtries 6\nlogingracetime 120\n"
		if settings != "" {
			base = "pubkeyauthentication yes\n" + strings.ToLower(settings)
		}
		if len(ports) == 0 {
			base = "port 22\n" + base
		}
		return ok(base)
	case key == "systemctl is-active "+f.sshMode:
		return ok("active\n")
	case key == "systemctl is-active fail2ban.service":
		return ok("active\n")
	case strings.HasPrefix(key, "systemctl is-active "):
		return sys.Result{}, errors.New("inactive")
	case key == "systemctl show -p DropInPaths --value "+f.sshMode:
		return ok(f.dropInPaths)
	case key == "systemctl show -p Listen --value "+f.sshMode:
		return ok("[::]:22 (Stream) [::]:2222 (Stream)")
	case key == "ss -H -lnt sport = :2222" && f.occupiedPort:
		return ok("LISTEN 0 4096 *:2222 *:*")
	case strings.HasPrefix(key, "ss -H -lntp sport"):
		candidate := cmd.Args[len(cmd.Args)-1]
		f.portChecks = append(f.portChecks, candidate)
		body, _ := f.manager.owned(sshFile)
		matches := sshPortLine.FindAllStringSubmatch(body, -1)
		present := len(matches) == 0 && candidate == ":22"
		for _, match := range matches {
			present = present || candidate == ":"+match[1]
		}
		if !present {
			return ok("")
		}
		if strings.HasSuffix(f.sshMode, ".socket") {
			return ok("LISTEN users:((\"systemd\",pid=1,fd=2))")
		}
		return ok("LISTEN users:((\"sshd\",pid=55,fd=3))")
	case key == "nft -j list ruleset":
		rules := []string{`{"metainfo":{}}`}
		if f.ownedTable {
			rules = append(rules, `{"table":{"family":"inet","name":"meow_host","comment":"Managed by meow security"}}`)
		}
		if f.unownedChain {
			rules = append(rules, `{"chain":{"family":"inet","table":"external","hook":"input"}}`)
		}
		return ok(`{"nftables":[` + strings.Join(rules, ",") + `]}`)
	case key == "nft -f -":
		if f.failLoad {
			return sys.Result{}, errors.New("nft failed")
		}
		data, _ := io.ReadAll(cmd.Stdin)
		if !strings.Contains(string(data), "table inet meow_host") {
			return sys.Result{}, errors.New("missing managed table")
		}
		f.ownedTable = true
		if f.cancelOnLoad != nil {
			f.cancelOnLoad()
			return sys.Result{}, ctx.Err()
		}
	case key == "nft delete table inet meow_host":
		f.ownedTable = false
	case key == "systemctl daemon-reload":
		f.daemonReloads++
	}
	return ok("")
}

func TestSSHTwoPortsDuringTrialAndOneOnConfirmation(t *testing.T) {
	f := newHostFixture(t)
	f.sshMode = "ssh.socket"
	ctx := context.Background()
	proposal := SSHSettings{Port: 2222, RootLogin: "no", MaxTries: 4, Grace: 45}
	pending, err := f.manager.StageSSH(ctx, proposal)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pending.Ports, []int{22, 2222}) || pending.Deadline.Before(time.Now().Add(4*time.Minute)) {
		t.Fatalf("unexpected trial %+v", pending)
	}
	stage, _ := f.manager.owned(sshSocketFile)
	if !strings.Contains(stage, "ListenStream=22\nListenStream=2222\n") || !slices.Equal(f.portChecks, []string{":22", ":2222"}) {
		t.Fatalf("socket trial %q %v", stage, f.portChecks)
	}
	jail, _ := f.manager.owned(sshJailFile)
	if !strings.Contains(jail, "port = 22,2222") {
		t.Fatalf("jail trial %q", jail)
	}
	if err := f.manager.Finish(ctx, pending.ID, true, false); err != nil {
		t.Fatal(err)
	}
	stage, _ = f.manager.owned(sshSocketFile)
	if strings.Contains(stage, "ListenStream=22\n") || !strings.Contains(stage, "ListenStream=2222\n") {
		t.Fatalf("socket not finalized: %q", stage)
	}
	if p, err := f.manager.Pending(); err != nil || p != nil {
		t.Fatalf("still pending: %+v %v", p, err)
	}
}

func TestSSHBootRecoveryRestoresFilesWithoutReloadingServices(t *testing.T) {
	f := newHostFixture(t)
	ctx := context.Background()
	if err := f.manager.write(sshFile, []byte(sshConfig(SSHSettings{Port: 22, Password: true, RootLogin: "prohibit-password", MaxTries: 6, Grace: 120}, nil)), 0644); err != nil {
		t.Fatal(err)
	}
	before, _ := f.manager.owned(sshFile)
	_, err := f.manager.StageSSH(ctx, SSHSettings{Port: 22, RootLogin: "no", MaxTries: 3, Grace: 60})
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := f.manager.Finish(ctx, "", false, true); err != nil {
		t.Fatal(err)
	}
	after, _ := f.manager.owned(sshFile)
	if after != before || len(f.calls) != 0 {
		t.Fatalf("recovery file %q calls %v", after, f.calls)
	}
}

func TestSSHRejectsCustomMatchAndSocketOverridesBeforeStage(t *testing.T) {
	for _, test := range []struct{ name, config, socket string }{
		{"match", "Match User admin\nPasswordAuthentication yes\n", ""},
		{"socket", "", "/etc/systemd/system/ssh.socket.d/addresses.conf"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newHostFixture(t)
			f.sshMode = "ssh.socket"
			f.dropInPaths = test.socket
			if err := f.manager.write("/etc/ssh/sshd_config.d/50-admin.conf", []byte(test.config), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := f.manager.StageSSH(context.Background(), SSHSettings{Port: 2222, RootLogin: "no", MaxTries: 3, Grace: 60})
			if err == nil {
				t.Fatal("custom SSH config staged")
			}
			if _, err := os.Stat(f.manager.path(Dir + "/pending.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected pending operation: %v", err)
			}
		})
	}
}

func TestSSHPreservesCurrentConfigurationWhenPortIsInUse(t *testing.T) {
	f := newHostFixture(t)
	f.occupiedPort = true
	_, err := f.manager.StageSSH(context.Background(), SSHSettings{
		Port: 2222, RootLogin: "no", MaxTries: 4, Grace: 45,
	})
	if err == nil || !strings.Contains(err.Error(), "already has a listener") {
		t.Fatalf("occupied port result: %v", err)
	}
	if pending, err := f.manager.Pending(); err != nil || pending != nil {
		t.Fatalf("occupied port changed state: %+v %v", pending, err)
	}
}

func TestNativeFirewallTrialConfirmAndRevert(t *testing.T) {
	ctx := context.Background()
	f := newHostFixture(t)
	first, err := f.manager.StageNFT(ctx, []int{8443, 8443})
	if err != nil {
		t.Fatal(err)
	}
	if !f.ownedTable {
		t.Fatal("no kernel trial loaded")
	}
	if present, err := f.manager.ManagesNFT(); err != nil || present {
		t.Fatalf("trial persisted: %v %v", present, err)
	}
	if err := f.manager.Finish(ctx, first.ID, false, false); err != nil || f.ownedTable {
		t.Fatalf("cancel did not remove trial: %v", err)
	}
	second, err := f.manager.StageNFT(ctx, []int{8443})
	if err != nil {
		t.Fatal(err)
	}
	// A timer from the cancelled trial must not touch this one.
	if err := f.manager.Recover(ctx, first.ID); err != nil || !f.ownedTable {
		t.Fatalf("stale timer changed active trial: %v", err)
	}
	if err := f.manager.Finish(ctx, second.ID, true, false); err != nil {
		t.Fatal(err)
	}
	body, _ := f.manager.owned(nftFile)
	if !strings.Contains(body, "tcp dport { 22, 80, 443, 8443 } accept") || strings.Contains(body, "flush ruleset") {
		t.Fatalf("unexpected rule: %s", body)
	}
	if _, err := f.manager.StageNFT(ctx, []int{7443}); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Finish(ctx, "", false, true); err != nil {
		t.Fatal(err)
	}
	restored, _ := f.manager.owned(nftFile)
	if restored != body {
		t.Fatalf("boot did not restore confirmed configuration: %q", restored)
	}
}

func TestCancelledFirewallStageRestoresRuntime(t *testing.T) {
	f := newHostFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.cancelOnLoad = cancel
	if _, err := f.manager.StageNFT(ctx, []int{8443}); !errors.Is(err, context.Canceled) {
		t.Fatalf("staging error = %v", err)
	}
	if f.ownedTable {
		t.Fatal("cancelled stage left trial firewall loaded")
	}
	if pending, err := f.manager.Pending(); pending != nil || err != nil {
		t.Fatalf("cancelled stage left pending state: %+v %v", pending, err)
	}
}

func TestNativeFirewallRefusesAnotherInputChain(t *testing.T) {
	f := newHostFixture(t)
	f.unownedChain = true
	if _, err := f.manager.StageNFT(context.Background(), nil); err == nil {
		t.Fatal("tried to replace an existing host firewall")
	}
	for _, call := range f.calls {
		if strings.HasPrefix(call, "nft -f") {
			t.Fatalf("called a mutating nft operation: %s", call)
		}
	}
}

func TestProxyPolicyExemptsUpstreamsAndUsesEdgeEnforcement(t *testing.T) {
	f := newHostFixture(t)
	ctx := context.Background()
	input := Probes{Mode: "proxy", Trusted: []string{"192.0.2.19/24", "2001:db8::1"}}
	if err := f.manager.SetProbes(ctx, input); err != nil {
		t.Fatal(err)
	}
	body, _ := f.manager.owned(probeFile)
	for _, jail := range []string{"meow-nginx-probe", "meow-nginx-bad-request", "nginx-http-auth", "nginx-botsearch"} {
		if !strings.Contains(body, fmt.Sprintf("[%s]\nenabled = false\n", jail)) {
			t.Fatalf("jail %s not disabled: %s", jail, body)
		}
	}
	loaded, err := f.manager.Probes()
	if err != nil || loaded.Mode != "proxy" || !slices.Equal(loaded.Trusted, []string{"192.0.2.0/24", "2001:db8::1"}) {
		t.Fatalf("proxy status %+v %v", loaded, err)
	}
	if err := f.manager.SetProbes(ctx, Probes{Mode: "direct"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.manager.owned(probeFile); got != "" {
		t.Fatalf("proxy override remained: %s", got)
	}
}
