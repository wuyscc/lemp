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

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
)

type hostFixture struct {
	cancelOnLoad       context.CancelFunc
	occupiedPort       bool
	manager            Manager
	calls              []string
	ownedTable         bool
	unownedChain       bool
	firewalld          bool
	firewalldEnabled   bool
	firewalldTable     bool
	ufwActive          bool
	ufwEnabled         bool
	failLoad           bool
	daemonReloads      int
	sshMode            string
	portChecks         []string
	dropInPaths        string
	fail2banInactive   bool
	fail2banDisabled   bool
	failFail2banEnable bool
	failFail2banTest   bool
	nftTable           string
}

func newHostFixture(t *testing.T) *hostFixture {
	t.Helper()
	f := &hostFixture{sshMode: "ssh.service"}
	f.manager = Manager{Root: t.TempDir(), Runner: f}
	if err := f.manager.ops().write("/etc/ssh/sshd_config", []byte("Include /etc/ssh/sshd_config.d/*.conf\n"), 0600); err != nil {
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
		settings, _ := f.manager.ops().owned(sshFile)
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
		if f.fail2banInactive {
			return sys.Result{}, errors.New("inactive")
		}
		return ok("active\n")
	case key == "systemctl show -p ActiveState -p UnitFileState fail2ban.service":
		active, enabled := "active", "enabled"
		if f.fail2banInactive {
			active = "inactive"
		}
		if f.fail2banDisabled {
			enabled = "disabled"
		}
		return ok("ActiveState=" + active + "\nUnitFileState=" + enabled + "\n")
	case key == "fail2ban-client -t":
		if f.failFail2banTest {
			return sys.Result{Stderr: []byte("bad config")}, errors.New("exit 1")
		}
	case key == "systemctl restart fail2ban.service":
		f.fail2banInactive = false
	case key == "systemctl stop fail2ban.service":
		f.fail2banInactive = true
	case key == "systemctl enable fail2ban.service":
		f.fail2banDisabled = false
		if f.failFail2banEnable {
			return sys.Result{}, errors.New("Fail2ban enable failed after creating a link")
		}
	case key == "systemctl disable fail2ban.service":
		f.fail2banDisabled = true
	case key == "systemctl is-active firewalld.service":
		if f.firewalld {
			return ok("active\n")
		}
		return sys.Result{}, errors.New("inactive")
	case key == "systemctl is-enabled firewalld.service":
		if f.firewalldEnabled {
			return ok("enabled\n")
		}
		return sys.Result{}, errors.New("disabled")
	case key == "systemctl disable --now firewalld.service":
		f.firewalld = false
		f.firewalldEnabled = false
	case key == "nft list table inet firewalld":
		if f.firewalldTable {
			return ok("table inet firewalld {\n}\n")
		}
		return sys.Result{}, errors.New("No such file or directory")
	case key == "nft delete table inet firewalld":
		f.firewalldTable = false
	case key == "ufw status":
		if f.ufwActive {
			return ok("Status: active\n")
		}
		return ok("Status: inactive\n")
	case key == "ufw disable":
		f.ufwActive = false
	case key == "systemctl is-active ufw.service":
		if f.ufwActive {
			return ok("active\n")
		}
		return sys.Result{}, errors.New("inactive")
	case key == "systemctl is-enabled ufw.service":
		if f.ufwEnabled {
			return ok("enabled\n")
		}
		return sys.Result{}, errors.New("disabled")
	case key == "systemctl disable --now ufw.service":
		f.ufwEnabled = false
	case key == "systemctl is-active nftables.service":
		return sys.Result{}, errors.New("inactive")
	case key == "systemctl is-enabled nftables.service":
		return sys.Result{}, errors.New("disabled")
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
		body, _ := f.manager.ops().owned(sshFile)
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
		f.nftTable = string(data)
		if f.cancelOnLoad != nil {
			f.cancelOnLoad()
			return sys.Result{}, ctx.Err()
		}
	case key == "nft list table inet meow_host":
		if !f.ownedTable {
			return sys.Result{}, errors.New("table not found")
		}
		return ok(f.nftTable)
	case key == "nft delete table inet meow_host":
		f.ownedTable = false
		f.nftTable = ""
	case key == "systemctl daemon-reload":
		f.daemonReloads++
	}
	return ok("")
}

func TestNFTStatusIncludesAppliedRules(t *testing.T) {
	f := newHostFixture(t)
	ctx := context.Background()

	before, err := f.manager.NFT(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if before.Rules != "" {
		t.Fatalf("expected empty Rules before trial, got %q", before.Rules)
	}

	pending, err := f.manager.StageNFT(ctx, []int{8443})
	if err != nil {
		t.Fatal(err)
	}
	during, err := f.manager.NFT(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(during.Rules, "table inet meow_host") || !strings.Contains(during.Rules, "8443") {
		t.Fatalf("expected live Rules during trial, got %q", during.Rules)
	}

	if err := f.manager.Finish(ctx, pending.ID, true, false); err != nil {
		t.Fatal(err)
	}
	after, err := f.manager.NFT(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Managed || !strings.Contains(after.Rules, "table inet meow_host") {
		t.Fatalf("expected Managed=true and live Rules after confirm, got %+v", after)
	}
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
	stage, _ := f.manager.ops().owned(sshSocketFile)
	if !strings.Contains(stage, "ListenStream=22\nListenStream=2222\n") || !slices.Equal(f.portChecks, []string{":22", ":2222"}) {
		t.Fatalf("socket trial %q %v", stage, f.portChecks)
	}
	jail, _ := f.manager.ops().owned(sshJailFile)
	if !strings.Contains(jail, "port = 22,2222") {
		t.Fatalf("jail trial %q", jail)
	}
	if err := f.manager.Finish(ctx, pending.ID, true, false); err != nil {
		t.Fatal(err)
	}
	stage, _ = f.manager.ops().owned(sshSocketFile)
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
	if err := f.manager.ops().write(sshFile, []byte(sshConfig(SSHSettings{Port: 22, Password: true, RootLogin: "prohibit-password", MaxTries: 6, Grace: 120}, nil)), 0644); err != nil {
		t.Fatal(err)
	}
	before, _ := f.manager.ops().owned(sshFile)
	_, err := f.manager.StageSSH(ctx, SSHSettings{Port: 22, RootLogin: "no", MaxTries: 3, Grace: 60})
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := f.manager.Finish(ctx, "", false, true); err != nil {
		t.Fatal(err)
	}
	after, _ := f.manager.ops().owned(sshFile)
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
			if err := f.manager.ops().write("/etc/ssh/sshd_config.d/50-admin.conf", []byte(test.config), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := f.manager.StageSSH(context.Background(), SSHSettings{Port: 2222, RootLogin: "no", MaxTries: 3, Grace: 60})
			if err == nil {
				t.Fatal("custom SSH config staged")
			}
			if _, err := os.Stat(f.manager.ops().path(Dir + "/pending.json")); !errors.Is(err, os.ErrNotExist) {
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
	body, _ := f.manager.ops().owned(nftFile)
	if !strings.Contains(body, "tcp dport { 22, 80, 443, 8443 } accept") || strings.Contains(body, "flush ruleset") {
		t.Fatalf("unexpected rule: %s", body)
	}
	if _, err := f.manager.StageNFT(ctx, []int{7443}); err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Finish(ctx, "", false, true); err != nil {
		t.Fatal(err)
	}
	restored, _ := f.manager.ops().owned(nftFile)
	if restored != body {
		t.Fatalf("boot did not restore confirmed configuration: %q", restored)
	}
}

func TestNativeFirewallDefersManagedFail2banUntilConfirmation(t *testing.T) {
	f := newHostFixture(t)
	ctx := t.Context()
	const original = fail2banManaged + "[DEFAULT]\nbanaction = ufw\n"
	if err := f.manager.ops().write(Fail2banJailFile, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	preparations := 0
	prepare := func(context.Context) (string, error) {
		preparations++
		// Look at the lock from an independent caller during package setup.
		_, release, err := hostlock.Acquire(t.Context(), hostlock.Config(f.manager.Root), hostlock.Options{})
		if err != nil {
			t.Fatalf("package setup could not acquire the Config lock: %v", err)
		}
		release()
		return "systemd", nil
	}
	if _, err := f.manager.StageNFTWithPackages(ctx, []int{0}, prepare); err == nil || preparations != 0 {
		t.Fatalf("invalid ports ran setup %d times, err %v", preparations, err)
	}
	for _, recover := range []func(context.Context, string) error{
		func(ctx context.Context, id string) error { return f.manager.Finish(ctx, id, false, false) },
		f.manager.Recover,
		func(ctx context.Context, _ string) error { return f.manager.Finish(ctx, "", false, true) },
	} {
		change, err := f.manager.StageNFTWithPackages(ctx, []int{8443}, prepare)
		if err != nil {
			t.Fatal(err)
		}
		before := preparations
		if _, err := f.manager.StageNFTWithPackages(ctx, nil, prepare); err == nil || preparations != before {
			t.Fatalf("pending trial ran package setup again, err %v", err)
		}
		if err := recover(ctx, change.ID); err != nil {
			t.Fatal(err)
		}
		body, err := f.manager.ops().owned(Fail2banJailFile)
		if err != nil || body != original {
			t.Fatalf("unconfirmed trial changed the original jail: %q, %v", body, err)
		}
	}
	for _, call := range f.calls {
		if strings.Contains(call, "fail2ban") {
			t.Fatalf("unconfirmed trial changed Fail2ban runtime: %s", call)
		}
	}
	change, err := f.manager.StageNFTWithPackages(ctx, nil, prepare)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Finish(ctx, change.ID, true, false); err != nil {
		t.Fatal(err)
	}
	body, err := f.manager.ops().owned(Fail2banJailFile)
	if err != nil || !strings.Contains(body, "banaction = nftables-multiport") {
		t.Fatalf("confirmed trial did not install the jail: %q, %v", body, err)
	}
	if !slices.Contains(f.calls, "systemctl restart fail2ban.service") {
		t.Fatal("confirmed trial did not start the managed jails")
	}
}

func TestFailedFirewallConfirmationRestoresFail2ban(t *testing.T) {
	f := newHostFixture(t)
	f.fail2banInactive, f.fail2banDisabled, f.failFail2banEnable = true, true, true
	ctx := t.Context()
	const original = fail2banManaged + "[DEFAULT]\nbanaction = ufw\n"
	if err := f.manager.ops().write(Fail2banJailFile, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	change, err := f.manager.StageNFTWithPackages(ctx, []int{8443}, func(context.Context) (string, error) {
		return "systemd", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.manager.Finish(ctx, change.ID, true, false); err == nil || !strings.Contains(err.Error(), "Fail2ban enable failed") {
		t.Fatalf("confirmation error = %v", err)
	}
	body, err := f.manager.ops().owned(Fail2banJailFile)
	if err != nil || body != original || !f.fail2banInactive || !f.fail2banDisabled || f.ownedTable {
		t.Fatalf("confirmation rollback left the jail %q, inactive=%v, disabled=%v, firewall=%v, err=%v",
			body, f.fail2banInactive, f.fail2banDisabled, f.ownedTable, err)
	}
	if _, err := os.Stat(f.manager.ops().path(Fail2banBadReqFilter)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("confirmation rollback left a newly written filter: %v", err)
	}
	if pending, err := f.manager.Pending(); err != nil || pending != nil {
		t.Fatalf("rollback left a pending trial: %+v, %v", pending, err)
	}
}

func TestNativeFirewallRechecksPendingTrialAfterPackages(t *testing.T) {
	f := newHostFixture(t)
	ctx := t.Context()
	var other *Pending
	_, err := f.manager.StageNFTWithPackages(ctx, []int{8443}, func(ctx context.Context) (string, error) {
		var err error
		other, err = f.manager.StageNFT(ctx, []int{7443})
		return "systemd", err
	})
	if err == nil || !strings.Contains(err.Error(), "finish the pending") || other == nil {
		t.Fatalf("concurrent trial = %+v, staging error = %v", other, err)
	}
	pending, err := f.manager.Pending()
	if err != nil || pending == nil || pending.ID != other.ID {
		t.Fatalf("concurrent trial was replaced: %+v, %v", pending, err)
	}
	if err := f.manager.Finish(ctx, other.ID, false, false); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.calls {
		if strings.Contains(call, "fail2ban") {
			t.Fatalf("unconfirmed trial changed Fail2ban runtime: %s", call)
		}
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
	body, _ := f.manager.ops().owned(probeFile)
	for _, jail := range []string{"meow-nginx-probe", "meow-nginx-bad-request", "nginx-http-auth", "nginx-botsearch", ExtendedProbeJail} {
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
	if got, _ := f.manager.ops().owned(probeFile); got != "" {
		t.Fatalf("proxy override remained: %s", got)
	}
}

func TestAdditionalProbeSignaturesRequireOptInAndDirectTraffic(t *testing.T) {
	f := newHostFixture(t)
	m := f.manager
	enable, disable := true, false
	ctx := t.Context()
	if got, err := m.Probes(); err != nil || *got.Extended || got.ExtendedAvailable == nil || *got.ExtendedAvailable {
		t.Fatalf("initial probe policy: %+v, %v", got, err)
	}
	if err := m.SetProbes(ctx, Probes{Mode: "direct", Extended: &enable}); !errors.Is(err, ErrExtendedProbeFilterMissing) {
		t.Fatalf("expected ErrExtendedProbeFilterMissing, got %v", err)
	}
	if err := m.SetProbes(ctx, Probes{Mode: "proxy"}); !errors.Is(err, ErrTrustedProxiesRequired) {
		t.Fatalf("expected ErrTrustedProxiesRequired, got %v", err)
	}
	if err := m.SetProbes(ctx, Probes{Mode: "proxy", Trusted: []string{"not-an-ip"}}); !errors.Is(err, ErrInvalidTrustedProxy) {
		t.Fatalf("expected ErrInvalidTrustedProxy, got %v", err)
	}
	if err := m.ops().write(ExtendedProbeFilter, []byte("# fixture\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got, err := m.Probes(); err != nil || got.ExtendedAvailable == nil || !*got.ExtendedAvailable {
		t.Fatalf("extended_available after filter install: %+v, %v", got, err)
	}
	check := func(cfg Probes, state string, preference bool) {
		t.Helper()
		if err := m.SetProbes(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		got, err := m.Probes()
		if err != nil || *got.Extended != preference || got.Mode != cfg.Mode {
			t.Fatalf("probe policy: %+v, %v", got, err)
		}
		body, err := m.ops().owned(probeFile)
		if err != nil || (state == "" && body != "") ||
			(state != "" && !strings.Contains(body, "["+ExtendedProbeJail+"]\nenabled = "+state+"\n")) {
			t.Fatalf("probe override: %q, %v", body, err)
		}
	}
	check(Probes{Mode: "direct", Extended: &enable}, "true", true)
	check(Probes{Mode: "proxy", Trusted: []string{"192.0.2.19"}}, "false", true)
	check(Probes{Mode: "direct"}, "true", true)
	check(Probes{Mode: "direct", Extended: &disable}, "", false)
}

func TestApplyBaseFail2banRejectsAdminOwnedFile(t *testing.T) {
	f := newHostFixture(t)
	const adminFile = "# Custom administrator jail\n[sshd]\nenabled = false\n"
	if err := f.manager.ops().write(Fail2banJailFile, []byte(adminFile), 0644); err != nil {
		t.Fatal(err)
	}
	err := f.manager.ApplyBaseFail2ban(t.Context(), "nftables-multiport", "systemd", 22)
	if err == nil || !strings.Contains(err.Error(), "managed outside Meow") {
		t.Fatalf("expected ownership error, got %v", err)
	}
	got, readErr := os.ReadFile(f.manager.ops().path(Fail2banJailFile))
	if readErr != nil || string(got) != adminFile {
		t.Fatalf("admin file was modified: %q, %v", got, readErr)
	}
	for _, call := range f.calls {
		if strings.Contains(call, "fail2ban") {
			t.Fatalf("ownership check did not abort before %s", call)
		}
	}
}

func TestApplyBaseFail2banRejectsPendingTrial(t *testing.T) {
	f := newHostFixture(t)
	ctx := t.Context()
	change, err := f.manager.StageNFT(ctx, []int{8443})
	if err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	err = f.manager.ApplyBaseFail2ban(ctx, "nftables-multiport", "systemd", 22)
	if err == nil || !strings.Contains(err.Error(), "finish the pending nftables change first") {
		t.Fatalf("expected pending-trial error, got %v", err)
	}
	var he *Error
	if !errors.As(err, &he) || he.Kind != KindConflict {
		t.Fatalf("expected *hostsecurity.Error with KindConflict, got %T (%v)", err, err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("pending trial ran commands: %v", f.calls)
	}
	if err := f.manager.Finish(ctx, change.ID, false, false); err != nil {
		t.Fatal(err)
	}
}

func TestApplyBaseFail2banRollsBackOnConfigTestFailure(t *testing.T) {
	f := newHostFixture(t)
	f.failFail2banTest = true
	const original = fail2banManaged + "[DEFAULT]\nbanaction = ufw\n"
	if err := f.manager.ops().write(Fail2banJailFile, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	err := f.manager.ApplyBaseFail2ban(t.Context(), "nftables-multiport", "systemd", 2222)
	if err == nil || !strings.Contains(err.Error(), "fail2ban-client") {
		t.Fatalf("expected fail2ban-client -t error, got %v", err)
	}
	got, err := f.manager.ops().owned(Fail2banJailFile)
	if err != nil || got != original {
		t.Fatalf("jail file not restored: %q, %v", got, err)
	}
	if _, err := os.Stat(f.manager.ops().path(Fail2banBadReqFilter)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("newly written filter was not removed: %v", err)
	}
	for _, call := range f.calls {
		if strings.HasPrefix(call, "systemctl restart") || strings.HasPrefix(call, "systemctl enable") {
			t.Fatalf("failed config test should not restart or enable service: %s", call)
		}
	}
}

func TestApplyBaseFail2banRestoresServiceOnEnableFailure(t *testing.T) {
	f := newHostFixture(t)
	f.fail2banInactive, f.fail2banDisabled, f.failFail2banEnable = true, true, true
	const original = fail2banManaged + "[DEFAULT]\nbanaction = ufw\n"
	if err := f.manager.ops().write(Fail2banJailFile, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	err := f.manager.ApplyBaseFail2ban(t.Context(), "nftables-multiport", "systemd", 22)
	if err == nil || !strings.Contains(err.Error(), "Fail2ban enable failed") {
		t.Fatalf("expected enable failure, got %v", err)
	}
	got, err := f.manager.ops().owned(Fail2banJailFile)
	if err != nil || got != original || !f.fail2banInactive || !f.fail2banDisabled {
		t.Fatalf("rollback left jail=%q inactive=%v disabled=%v err=%v", got, f.fail2banInactive, f.fail2banDisabled, err)
	}
	if _, err := os.Stat(f.manager.ops().path(Fail2banBadReqFilter)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("newly written filter was not removed: %v", err)
	}
}

func TestDetectSSHPort(t *testing.T) {
	f := newHostFixture(t)
	if err := f.manager.ops().write(sshFile, []byte(sshConfig(SSHSettings{Port: 2222, RootLogin: "no", MaxTries: 3, Grace: 60}, []int{2222})), 0644); err != nil {
		t.Fatal(err)
	}
	if got := f.manager.DetectSSHPort(t.Context()); got != 2222 {
		t.Fatalf("DetectSSHPort via sshd -T = %d, want 2222", got)
	}
	// Fallback to sshd_config when Runner is nil.
	m := Manager{Root: t.TempDir()}
	if err := m.ops().write("/etc/ssh/sshd_config", []byte("# Port 9999\nPort 2202 # custom\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := m.DetectSSHPort(t.Context()); got != 2202 {
		t.Fatalf("DetectSSHPort via sshd_config = %d, want 2202", got)
	}
	// Default 22 when neither sshd -T nor sshd_config has a port.
	if got := (Manager{Root: t.TempDir()}).DetectSSHPort(t.Context()); got != 22 {
		t.Fatalf("DetectSSHPort default = %d, want 22", got)
	}
}

func TestTypedHostSecurityErrors(t *testing.T) {
	f := newHostFixture(t)
	ctx := context.Background()

	assertTyped := func(t *testing.T, err error, wantKind ErrorKind, wantField string, wantSentinel error) {
		t.Helper()
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		var he *Error
		if !errors.As(err, &he) {
			t.Fatalf("expected *hostsecurity.Error, got %T (%v)", err, err)
		}
		var gotField string
		if len(he.Fields) > 0 {
			gotField = he.Fields[0].Field
		}
		if he.Kind != wantKind || gotField != wantField {
			t.Fatalf("got kind=%v field=%q, want kind=%v field=%q (err=%v)", he.Kind, gotField, wantKind, wantField, err)
		}
		if wantSentinel != nil && !errors.Is(err, wantSentinel) {
			t.Fatalf("expected errors.Is(%v, %v) to be true", err, wantSentinel)
		}
	}

	enable := true
	assertTyped(t, f.manager.SetProbes(ctx, Probes{Mode: "invalid"}), KindValidation, "mode", ErrInvalidProbePolicy)
	assertTyped(t, f.manager.SetProbes(ctx, Probes{Mode: "proxy"}), KindValidation, "trusted_proxies", ErrTrustedProxiesRequired)
	assertTyped(t, f.manager.SetProbes(ctx, Probes{Mode: "proxy", Trusted: []string{"bad"}}), KindValidation, "trusted_proxies", ErrInvalidTrustedProxy)
	assertTyped(t, f.manager.SetProbes(ctx, Probes{Mode: "direct", Extended: &enable}), KindValidation, "extended_signatures", ErrExtendedProbeFilterMissing)

	_, err := f.manager.StageNFT(ctx, []int{70000})
	assertTyped(t, err, KindValidation, "ports", nil)

	_, err = f.manager.StageSSH(ctx, SSHSettings{Port: 0, RootLogin: "no", MaxTries: 3, Grace: 60})
	assertTyped(t, err, KindValidation, "port", nil)

	assertTyped(t, f.manager.ConfigureClamAV(ctx, ClamAVConfig{Hour: 24, Minute: 0}), KindValidation, "hour", nil)
	assertTyped(t, f.manager.Finish(ctx, "0123456789abcdef01234567", true, false), KindConflict, "", nil)

	_, err = f.manager.StageSSHArgs(ctx, SSHArgs{Port: 2222, RootLogin: "no", MaxTries: 3, Grace: 30})
	assertTyped(t, err, KindValidation, "", nil)

	_, err = f.manager.FinishChange(ctx, FinishArgs{ID: "bad", Decision: "confirm"})
	assertTyped(t, err, KindValidation, "", nil)
	_, err = f.manager.FinishChange(ctx, FinishArgs{ID: "0123456789abcdef01234567", Decision: "nope"})
	assertTyped(t, err, KindValidation, "", nil)

	_, err = f.manager.StartClamAVScan(ctx, "not a domain")
	assertTyped(t, err, KindValidation, "", nil)

	_, err = f.manager.ClamAVConsoleJob(ctx, "bad", 0)
	assertTyped(t, err, KindValidation, "", nil)
	_, err = f.manager.ClamAVConsoleJob(ctx, "0123456789abcdef", -1)
	assertTyped(t, err, KindValidation, "", nil)
	_, err = f.manager.ClamAVConsoleJob(ctx, "0123456789abcdef", 0)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing job error = %v, want os.ErrNotExist", err)
	}

	_, err = f.manager.ClamAVReportFindings("bad", 0)
	assertTyped(t, err, KindValidation, "", nil)
	_, err = f.manager.ClamAVReportFindings(strings.Repeat("a", 64), -1)
	assertTyped(t, err, KindValidation, "", nil)
	_, err = f.manager.ClamAVReportFindings(strings.Repeat("a", 64), 0)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing report error = %v, want os.ErrNotExist", err)
	}
}

func TestApplyFreshNFT(t *testing.T) {
	ctx := context.Background()

	t.Run("fresh Debian-like host enables native nftables and fail2ban", func(t *testing.T) {
		f := newHostFixture(t)
		f.fail2banInactive, f.fail2banDisabled = true, true
		if err := f.manager.ApplyFreshNFT(ctx, "systemd", 22); err != nil {
			t.Fatalf("ApplyFreshNFT: %v", err)
		}
		if f.fail2banInactive || f.fail2banDisabled {
			t.Fatalf("expected fail2ban active and enabled, got inactive=%v disabled=%v", f.fail2banInactive, f.fail2banDisabled)
		}
		status, err := f.manager.NFT(ctx)
		if err != nil || !status.Managed || status.Blocked {
			t.Fatalf("NFT status = %+v, err = %v", status, err)
		}
		if body, err := f.manager.ops().owned(nftJailFile); err != nil || !strings.Contains(body, "banaction = nftables-multiport") {
			t.Fatalf("nftJailFile = %q, err = %v", body, err)
		}
		if !slices.Contains(f.calls, "systemctl enable meow-nftables.service") {
			t.Fatalf("expected meow-nftables.service to be enabled, calls=%v", f.calls)
		}
	})

	t.Run("fresh RHEL-like host disables active firewalld before applying", func(t *testing.T) {
		f := newHostFixture(t)
		f.firewalld = true
		if err := f.manager.ApplyFreshNFT(ctx, "systemd", 2222); err != nil {
			t.Fatalf("ApplyFreshNFT: %v", err)
		}
		if f.firewalld {
			t.Fatal("expected firewalld to be disabled and stopped")
		}
		if !slices.Contains(f.calls, "systemctl disable --now firewalld.service") {
			t.Fatalf("expected firewalld disable --now, calls=%v", f.calls)
		}
		body, err := f.manager.ops().owned(nftFile)
		if err != nil || !strings.Contains(body, "2222") {
			t.Fatalf("expected SSH port 2222 in nftFile, got %q (%v)", body, err)
		}
	})

	t.Run("fresh Debian-like host disables active ufw before applying", func(t *testing.T) {
		f := newHostFixture(t)
		f.ufwActive, f.ufwEnabled = true, true
		if err := f.manager.ApplyFreshNFT(ctx, "systemd", 22); err != nil {
			t.Fatalf("ApplyFreshNFT: %v", err)
		}
		if f.ufwActive || f.ufwEnabled {
			t.Fatalf("expected ufw disabled, got active=%v enabled=%v", f.ufwActive, f.ufwEnabled)
		}
		if !slices.Contains(f.calls, "ufw disable") || !slices.Contains(f.calls, "systemctl disable --now ufw.service") {
			t.Fatalf("expected ufw cleanup calls, got %v", f.calls)
		}
	})

	t.Run("enabled-but-inactive firewalld and leftover table are cleaned", func(t *testing.T) {
		f := newHostFixture(t)
		f.firewalldEnabled, f.firewalldTable = true, true
		if err := f.manager.ApplyFreshNFT(ctx, "systemd", 22); err != nil {
			t.Fatalf("ApplyFreshNFT: %v", err)
		}
		if f.firewalldEnabled || f.firewalldTable {
			t.Fatalf("expected firewalld unit and table cleaned, got enabled=%v table=%v", f.firewalldEnabled, f.firewalldTable)
		}
		if !slices.Contains(f.calls, "nft delete table inet firewalld") {
			t.Fatalf("expected nft delete table inet firewalld, got %v", f.calls)
		}
	})

	t.Run("rolls back all files and nftables on fail2ban-client -t failure", func(t *testing.T) {
		f := newHostFixture(t)
		f.failFail2banTest = true
		err := f.manager.ApplyFreshNFT(ctx, "systemd", 22)
		if err == nil || !strings.Contains(err.Error(), "fail2ban-client") {
			t.Fatalf("expected fail2ban-client error, got %v", err)
		}
		for _, p := range []string{nftFile, nftUnit, nftJailFile, Fail2banJailFile, Fail2banBadReqFilter} {
			if _, statErr := os.Stat(f.manager.ops().path(p)); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("expected %s to be rolled back, statErr=%v", p, statErr)
			}
		}
		if f.ownedTable {
			t.Fatal("expected inet meow_host table to be deleted on rollback")
		}
	})

	t.Run("rejects unmanaged nftables input chain", func(t *testing.T) {
		f := newHostFixture(t)
		f.unownedChain = true
		err := f.manager.ApplyFreshNFT(ctx, "systemd", 22)
		if err == nil || !strings.Contains(err.Error(), "unmanaged nftables input policy") {
			t.Fatalf("expected unmanaged input policy error, got %v", err)
		}
	})
}
