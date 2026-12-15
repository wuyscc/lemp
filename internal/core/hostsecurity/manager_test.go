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
	failLoad           bool
	daemonReloads      int
	sshMode            string
	portChecks         []string
	dropInPaths        string
	fail2banInactive   bool
	fail2banDisabled   bool
	failFail2banEnable bool
	failFail2banTest   bool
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

func TestNativeFirewallDefersManagedFail2banUntilConfirmation(t *testing.T) {
	f := newHostFixture(t)
	ctx := t.Context()
	const original = fail2banManaged + "[DEFAULT]\nbanaction = ufw\n"
	if err := f.manager.write(Fail2banJailFile, []byte(original), 0644); err != nil {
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
		body, err := f.manager.owned(Fail2banJailFile)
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
	body, err := f.manager.owned(Fail2banJailFile)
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
	if err := f.manager.write(Fail2banJailFile, []byte(original), 0644); err != nil {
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
	body, err := f.manager.owned(Fail2banJailFile)
	if err != nil || body != original || !f.fail2banInactive || !f.fail2banDisabled || f.ownedTable {
		t.Fatalf("confirmation rollback left the jail %q, inactive=%v, disabled=%v, firewall=%v, err=%v",
			body, f.fail2banInactive, f.fail2banDisabled, f.ownedTable, err)
	}
	if _, err := os.Stat(f.manager.path(Fail2banBadReqFilter)); !errors.Is(err, os.ErrNotExist) {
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
	body, _ := f.manager.owned(probeFile)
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
	if got, _ := f.manager.owned(probeFile); got != "" {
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
	if err := m.write(ExtendedProbeFilter, []byte("# fixture\n"), 0644); err != nil {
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
		body, err := m.owned(probeFile)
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
	if err := f.manager.write(Fail2banJailFile, []byte(adminFile), 0644); err != nil {
		t.Fatal(err)
	}
	err := f.manager.ApplyBaseFail2ban(t.Context(), "nftables-multiport", "systemd", 22)
	if err == nil || !strings.Contains(err.Error(), "managed outside Meow") {
		t.Fatalf("expected ownership error, got %v", err)
	}
	got, readErr := os.ReadFile(f.manager.path(Fail2banJailFile))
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
	if err := f.manager.write(Fail2banJailFile, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	err := f.manager.ApplyBaseFail2ban(t.Context(), "nftables-multiport", "systemd", 2222)
	if err == nil || !strings.Contains(err.Error(), "fail2ban-client") {
		t.Fatalf("expected fail2ban-client -t error, got %v", err)
	}
	got, err := f.manager.owned(Fail2banJailFile)
	if err != nil || got != original {
		t.Fatalf("jail file not restored: %q, %v", got, err)
	}
	if _, err := os.Stat(f.manager.path(Fail2banBadReqFilter)); !errors.Is(err, os.ErrNotExist) {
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
	if err := f.manager.write(Fail2banJailFile, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	err := f.manager.ApplyBaseFail2ban(t.Context(), "nftables-multiport", "systemd", 22)
	if err == nil || !strings.Contains(err.Error(), "Fail2ban enable failed") {
		t.Fatalf("expected enable failure, got %v", err)
	}
	got, err := f.manager.owned(Fail2banJailFile)
	if err != nil || got != original || !f.fail2banInactive || !f.fail2banDisabled {
		t.Fatalf("rollback left jail=%q inactive=%v disabled=%v err=%v", got, f.fail2banInactive, f.fail2banDisabled, err)
	}
	if _, err := os.Stat(f.manager.path(Fail2banBadReqFilter)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("newly written filter was not removed: %v", err)
	}
}

func TestDetectSSHPort(t *testing.T) {
	f := newHostFixture(t)
	if err := f.manager.write(sshFile, []byte(sshConfig(SSHSettings{Port: 2222, RootLogin: "no", MaxTries: 3, Grace: 60}, []int{2222})), 0644); err != nil {
		t.Fatal(err)
	}
	if got := f.manager.DetectSSHPort(t.Context()); got != 2222 {
		t.Fatalf("DetectSSHPort via sshd -T = %d, want 2222", got)
	}
	// Fallback to sshd_config when Runner is nil.
	m := Manager{Root: t.TempDir()}
	if err := m.write("/etc/ssh/sshd_config", []byte("# Port 9999\nPort 2202 # custom\n"), 0644); err != nil {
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
		if he.Kind != wantKind || he.Field != wantField {
			t.Fatalf("got kind=%v field=%q, want kind=%v field=%q (err=%v)", he.Kind, he.Field, wantKind, wantField, err)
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
}
