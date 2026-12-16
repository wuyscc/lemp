package hostsecurity

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"meow/internal/core/isolation"
)

const (
	Fail2banJailFile     = "/etc/fail2ban/jail.d/99-meow.conf"
	Fail2banBadReqFilter = "/etc/fail2ban/filter.d/meow-nginx-bad-request.conf"
	Fail2banProbeFilter  = "/etc/fail2ban/filter.d/meow-nginx-probe.conf"
	fail2banManaged      = "# Managed by meow\n"
)

func isManagedFail2banFile(path string) bool {
	switch path {
	case Fail2banJailFile, Fail2banBadReqFilter, Fail2banProbeFilter, ExtendedProbeFilter:
		return true
	default:
		return false
	}
}

func isNFTFail2banFile(path string) bool {
	return path == nftJailFile || isManagedFail2banFile(path)
}

// Fail2banFiles renders the managed base jails and their filters.
func Fail2banFiles(banaction, backend string, sshPort int) map[string]string {
	return map[string]string{
		Fail2banJailFile:     renderFail2banJail(banaction, backend, sshPort),
		Fail2banBadReqFilter: renderFail2banBadReqFilter(),
		Fail2banProbeFilter:  renderFail2banProbeFilter(),
		ExtendedProbeFilter:  renderFail2banExtendedProbeFilter(),
	}
}

const fail2banUnit = "fail2ban.service"

type fail2banRuntime struct {
	Active   bool
	Disabled bool
}

func (t trialManager) snapshotFail2ban(ctx context.Context, st *staged) error {
	snapshot := *st
	snapshot.Previous = maps.Clone(st.Previous)
	for name := range st.Final {
		if !isNFTFail2banFile(name) {
			continue
		}
		body, err := t.owned(name)
		if err != nil {
			return err
		}
		snapshot.Previous[name] = body
	}
	if st.Final[Fail2banJailFile] != "" {
		var err error
		snapshot.Fail2ban, err = t.fail2banRuntime(ctx)
		if err != nil {
			return err
		}
	}
	if err := t.writePending(&snapshot); err != nil {
		return err
	}
	*st = snapshot
	return nil
}

func (t trialManager) fail2banRuntime(ctx context.Context) (*fail2banRuntime, error) {
	out, err := t.run(ctx, "systemctl", "show", "-p", "ActiveState", "-p", "UnitFileState", fail2banUnit)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(out) == "" {
		// An unconfigured test fake returns empty stdout; treat as inactive and disabled.
		return &fail2banRuntime{Disabled: true}, nil
	}
	props := make(map[string]string)
	for line := range strings.SplitSeq(out, "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			props[key] = value
		}
	}
	switch props["ActiveState"] {
	case "active", "inactive", "failed":
	default:
		return nil, fmt.Errorf("cannot change Fail2ban while its activity is %q", props["ActiveState"])
	}
	switch props["UnitFileState"] {
	case "enabled", "enabled-runtime", "disabled", "static":
	default:
		return nil, fmt.Errorf("cannot change Fail2ban while its unit is %q", props["UnitFileState"])
	}
	return &fail2banRuntime{
		Active:   props["ActiveState"] == "active",
		Disabled: props["UnitFileState"] == "disabled",
	}, nil
}

func (t trialManager) applyFail2ban(ctx context.Context, previous *fail2banRuntime) error {
	if _, err := t.run(ctx, "fail2ban-client", "-t"); err != nil {
		return err
	}
	return t.activateFail2ban(ctx, previous)
}

func (t trialManager) activateFail2ban(ctx context.Context, previous *fail2banRuntime) error {
	if _, err := t.run(ctx, "systemctl", "restart", fail2banUnit); err != nil {
		return err
	}
	if previous.Disabled {
		_, err := t.run(ctx, "systemctl", "enable", fail2banUnit)
		return err
	}
	return nil
}

func (t trialManager) applyManagedFail2banTransaction(
	ctx context.Context,
	prepare func(context.Context) error,
	buildFiles func(context.Context) map[string]string,
	beforeFail2ban func(ctx context.Context, final, previous map[string]string) error,
	rollbackBefore func(rctx context.Context, previous map[string]string) error,
) error {
	ctx, unlock, err := t.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if pending, err := t.pending(); err != nil {
		return err
	} else if pending != nil {
		return conflictError(fmt.Sprintf("finish the pending %s change first", pending.Kind))
	}
	if prepare != nil {
		if err := prepare(ctx); err != nil {
			return err
		}
	}
	final := buildFiles(ctx)
	previous := make(map[string]string, len(final))
	for _, name := range slices.Sorted(maps.Keys(final)) {
		before, err := t.owned(name)
		if err != nil {
			return err
		}
		previous[name] = before
	}
	prevFail2ban, err := t.fail2banRuntime(ctx)
	if err != nil {
		return err
	}
	if err := t.files(final); err != nil {
		return errors.Join(err, t.files(previous))
	}
	if beforeFail2ban != nil {
		if err := beforeFail2ban(ctx, final, previous); err != nil {
			return errors.Join(err, t.files(previous))
		}
	}
	if _, err := t.run(ctx, "fail2ban-client", "-t"); err != nil {
		var rerr error
		if rollbackBefore != nil {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			rerr = rollbackBefore(rctx, previous)
		}
		return errors.Join(err, t.files(previous), rerr)
	}
	if err := t.activateFail2ban(ctx, prevFail2ban); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		var rerr error
		if rollbackBefore != nil {
			rerr = rollbackBefore(rctx, previous)
		}
		return errors.Join(err, t.files(previous), t.restoreFail2ban(rctx, prevFail2ban, false), rerr)
	}
	return nil
}

// ApplyBaseFail2ban writes the managed base Fail2ban jails and filters,
// validates them with fail2ban-client -t, and restarts/enables fail2ban.service.
func (m Manager) ApplyBaseFail2ban(ctx context.Context, banaction, backend string, sshPort int) error {
	return m.trials().applyManagedFail2banTransaction(
		ctx,
		nil,
		func(context.Context) map[string]string {
			return Fail2banFiles(banaction, backend, sshPort)
		},
		nil,
		nil,
	)
}

func (t trialManager) restoreFail2ban(ctx context.Context, previous *fail2banRuntime, boot bool) error {
	var err error
	if previous.Disabled {
		_, err = t.run(ctx, "systemctl", "disable", fail2banUnit)
		if boot {
			// Cancel a start already queued from a partially committed enable.
			_, stopErr := t.run(ctx, "systemctl", "--no-block", "stop", fail2banUnit)
			return errors.Join(err, stopErr)
		}
	}
	if boot {
		return nil
	}
	action := "stop"
	if previous.Active {
		action = "restart"
	}
	_, runErr := t.run(ctx, "systemctl", action, fail2banUnit)
	return errors.Join(err, runErr)
}

// Read the ban address from Nginx's remote_addr field. Forwarding headers
// and user-agent values in the log cannot supply the ban address.
const fail2banJSONString = `(?:[^"\\]|\\.)*`
const fail2banJSONPrefix = `^\{"time":"[^"]*","host":"` + fail2banJSONString +
	`","remote_addr":"<HOST>","x_forwarded_for":"` + fail2banJSONString + `","method":"`

func renderFail2banBadReqFilter() string {
	return fail2banManaged + `[Definition]
failregex = ^<HOST> - \S+ \[.*?\] "[^"]*" (?:400|444) \d+
            ` + fail2banJSONPrefix + fail2banJSONString + `","uri":"` + fail2banJSONString + `","status":(?:400|444),
ignoreregex =
`
}

func renderFail2banProbeFilter() string {
	// Match the request method, root-relative path and response status in
	// both log formats. Keep file names exact and directory prefixes bounded.
	const file = `/(?:\.(?:env(?:\.[A-Za-z0-9_.-]+)?|DS_Store|htaccess|htpasswd)|\.vscode/sftp\.json)`
	const directory = `/(?:\.(?:git|hg|svn|aws|ssh)|boaform|vendor/phpunit/phpunit)(?:/[^"? ]*)?`
	return renderFail2banPathFilter(`(?:`+file+`|`+directory+`)`, `(?:GET|POST|HEAD)`)
}

func renderFail2banExtendedProbeFilter() string {
	// Curated static-file exposure paths from the VS Code SFTP and CodeKit
	// templates. The default probe jail already covers /.vscode/sftp.json.
	const paths = `/(?:\.config/sftp\.json|sftp\.json|config\.codekit3?|assets/js/config\.codekit3)`
	return renderFail2banPathFilter(paths, `(?:GET|HEAD)`)
}

func renderFail2banPathFilter(paths, method string) string {
	probe := paths + `(?:\?[^" ]*)?`
	const status = `(?:30[1278]|403|404|444)`
	return fail2banManaged + `[Definition]
failregex = ^<HOST> - \S+ \[[^\]]*\] "` + method + ` ` + probe + ` HTTP/[0-9.]+" ` + status + ` \d+
            ` + fail2banJSONPrefix + method + `","uri":"` + probe + `","status":` + status + `,
ignoreregex =
`
}

func renderFail2banJail(banaction, backend string, sshPort int) string {
	var b strings.Builder
	b.WriteString(fail2banManaged)
	b.WriteString("[DEFAULT]\n")
	fmt.Fprintf(&b, "backend = %s\n", backend)
	fmt.Fprintf(&b, "banaction = %s\n\n", banaction)
	b.WriteString("[sshd]\n")
	b.WriteString("enabled = true\n")
	if sshPort != 22 {
		fmt.Fprintf(&b, "port = %d\n", sshPort)
	}
	b.WriteString("\n[nginx-http-auth]\nbackend = auto\n")
	b.WriteString("enabled = true\n\n")
	b.WriteString("[nginx-botsearch]\nbackend = auto\n")
	b.WriteString("enabled = true\n\n")
	for _, jail := range []struct {
		name     string
		maxRetry int
		banTime  string
		enabled  bool
	}{
		{"meow-nginx-bad-request", 5, "1h", true},
		{"meow-nginx-probe", 3, "24h", true},
		{ExtendedProbeJail, 3, "24h", false},
	} {
		fmt.Fprintf(&b, "[%s]\nenabled = %t\nbackend = auto\nfilter = %s\n", jail.name, jail.enabled, jail.name)
		b.WriteString("port = http,https\nusedns = no\n")
		fmt.Fprintf(&b, "logpath = /var/log/nginx/access.log\n          %s/*/logs/nginx/access.log\n", isolation.Home(""))
		fmt.Fprintf(&b, "maxretry = %d\nfindtime = 10m\nbantime = %s\n", jail.maxRetry, jail.banTime)
		b.WriteString("bantime.increment = true\nbantime.maxtime = 7d\n\n")
	}
	return b.String()
}
