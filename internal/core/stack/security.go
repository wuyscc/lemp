package stack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/isolation"
	"meow/internal/core/sys"
)

const (
	fail2banJailRel         = "etc/fail2ban/jail.d/99-meow.conf"
	fail2banBadReqFilterRel = "etc/fail2ban/filter.d/meow-nginx-bad-request.conf"
	fail2banProbeFilterRel  = "etc/fail2ban/filter.d/meow-nginx-probe.conf"
)

// DetectSSHPort detects the configured SSH port via `sshd -T` or
// /etc/ssh/sshd_config under root, defaulting to 22.
func DetectSSHPort(root string, ctx context.Context, r sys.Runner) int {
	if r != nil {
		if res, err := r.Run(ctx, sys.Cmd{Name: "sshd", Args: []string{"-T"}}); err == nil {
			for _, line := range strings.Split(string(res.Stdout), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 2 && strings.EqualFold(fields[0], "port") {
					if p, err := strconv.Atoi(fields[1]); err == nil && p >= 1 && p <= 65535 {
						return p
					}
				}
			}
		}
	}

	cfgPath := sys.NewRoot(root).Path("etc/ssh/sshd_config")
	if data, err := os.ReadFile(cfgPath); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if idx := strings.IndexByte(line, '#'); idx >= 0 {
				line = line[:idx]
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 && strings.EqualFold(fields[0], "port") {
				if p, err := strconv.Atoi(fields[1]); err == nil && p >= 1 && p <= 65535 {
					return p
				}
			}
		}
	}

	return 22
}

// HardenSecurity configures the OS firewall for SSH/HTTP/HTTPS and installs
// and configures fail2ban for sshd, nginx-http-auth, and nginx-botsearch.
func (s *Stack) HardenSecurity(ctx context.Context, dry bool) error {
	d, err := s.EnsureDistro()
	if err != nil {
		return err
	}

	isDry := dry || s.opts.DryRun || (s.opts.UI != nil && s.opts.UI.DryRun())

	host := hostsecurity.Manager{Root: s.opts.Root, Runner: s.opts.Runner}
	if pending, err := host.Pending(); err != nil {
		return err
	} else if pending != nil {
		return fmt.Errorf("finish the pending security change first")
	}
	native, err := host.ManagesNFT()
	if err != nil {
		return err
	}
	s.step("Hardening firewall")
	sshPort := DetectSSHPort(s.opts.Root, ctx, s.opts.Runner)
	if !native {
		if err := d.FirewallHarden(ctx, sshPort); err != nil {
			return err
		}
	}

	s.step(fail2banPhaseName)
	if err := s.configureFail2ban(ctx, sshPort, isDry, !native); err != nil {
		return err
	}

	if s.DB == nil {
		if env, err := s.opts.State.LoadEnv(); err == nil && env.DB.Engine != "" {
			if err := s.InitDB(env); err != nil {
				return fmt.Errorf("loading the installed database settings: %w", err)
			}
		}
	}
	return s.restrictDBNetwork(ctx, isDry)
}

// PrepareNativeFirewall installs the dependencies without enabling the distro
// firewall or applying a native host ruleset.
func (s *Stack) PrepareNativeFirewall(ctx context.Context, dry bool) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	return s.configureFail2ban(ctx, DetectSSHPort(s.opts.Root, ctx, s.opts.Runner), dry, false)
}

func (s *Stack) configureFail2ban(ctx context.Context, sshPort int, isDry, firewallActive bool) error {
	d := s.Distro
	if !firewallActive {
		if _, err := s.opts.LookPath("nft"); err != nil {
			if err := d.PkgInstall(ctx, "Installing nftables for Fail2Ban", "nftables"); err != nil {
				return err
			}
		}
	}
	if _, err := s.opts.LookPath("fail2ban-client"); err != nil {
		if err := d.PkgInstall(ctx, "Installing fail2ban", "fail2ban"); err != nil {
			return err
		}
	}

	banaction, backend := d.Fail2banConfig()
	if !firewallActive {
		banaction = "nftables-multiport"
	}
	root := sys.NewRoot(s.opts.Root)
	files := []configFile{
		{path: root.Path(fail2banBadReqFilterRel), data: []byte(renderFail2banBadReqFilter())},
		{path: root.Path(fail2banProbeFilterRel), data: []byte(renderFail2banProbeFilter())},
		{path: root.Path(fail2banJailRel), data: []byte(renderFail2banJail(banaction, backend, sshPort))},
	}
	if err := s.writeAndVerifyConfigs(ctx, files, isDry, sys.Cmd{Name: "fail2ban-client", Args: []string{"-t"}}); err != nil {
		return err
	}

	if err := s.Svc.Enable(ctx, "fail2ban"); err != nil {
		return err
	}
	return s.Svc.Restart(ctx, "fail2ban")
}

func (s *Stack) writeFile(path string, data []byte, mode os.FileMode) error {
	if s.opts.UI != nil {
		if err := s.opts.UI.WriteFile(path, data, mode); err != nil {
			return fmt.Errorf("writing %s: %w", path, err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating %s: %w", filepath.Dir(path), err)
	}
	if err := sys.WriteFile(path, data, mode); err != nil {
		return fmt.Errorf("writing %s: %w", path, err)
	}
	return nil
}

type configFile struct {
	path string
	data []byte
}

// writeAndVerifyConfigs writes each file in files and runs verify; on
// verification failure it restores each previous file (or removes newly
// created ones).
func (s *Stack) writeAndVerifyConfigs(ctx context.Context, files []configFile, isDry bool, verify sys.Cmd) error {
	if isDry {
		if s.opts.UI != nil {
			s.opts.UI.DrySkip(verify.String())
		}
		return nil
	}

	type snapshot struct {
		path    string
		prev    []byte
		existed bool
	}
	snaps := make([]snapshot, 0, len(files))
	rollback := func() {
		for i := len(snaps) - 1; i >= 0; i-- {
			sn := snaps[i]
			if sn.existed {
				_ = sys.WriteFile(sn.path, sn.prev, 0o644)
			} else {
				_ = os.Remove(sn.path)
			}
		}
	}

	for _, f := range files {
		prev, prevErr := os.ReadFile(f.path)
		snaps = append(snaps, snapshot{path: f.path, prev: prev, existed: prevErr == nil})
		if err := s.writeFile(f.path, f.data, 0o644); err != nil {
			rollback()
			return err
		}
	}

	if res, err := s.opts.Runner.Run(ctx, verify); err != nil {
		rollback()
		if msg := strings.TrimSpace(string(res.Stderr)); msg != "" {
			return fmt.Errorf("%s failed: %w (%s)", verify.String(), err, msg)
		}
		return fmt.Errorf("%s failed: %w", verify.String(), err)
	}
	return nil
}

// Read the ban address from Nginx's remote_addr field. Forwarding headers
// and user-agent values in the log cannot supply the ban address.
const fail2banJSONString = `(?:[^"\\]|\\.)*`
const fail2banJSONPrefix = `^\{"time":"[^"]*","host":"` + fail2banJSONString +
	`","remote_addr":"<HOST>","x_forwarded_for":"` + fail2banJSONString + `","method":"`

func renderFail2banBadReqFilter() string {
	return `# Managed by meow
[Definition]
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
	const probe = `(?:` + file + `|` + directory + `)(?:\?[^" ]*)?`
	const method = `(?:GET|POST|HEAD)`
	const status = `(?:30[1278]|403|404|444)`
	return `# Managed by meow
[Definition]
failregex = ^<HOST> - \S+ \[[^\]]*\] "` + method + ` ` + probe + ` HTTP/[0-9.]+" ` + status + ` \d+
            ` + fail2banJSONPrefix + method + `","uri":"` + probe + `","status":` + status + `,
ignoreregex =
`
}

func renderFail2banJail(banaction, backend string, sshPort int) string {
	var b strings.Builder
	b.WriteString("# Managed by meow\n")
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
	}{
		{"meow-nginx-bad-request", 5, "1h"},
		{"meow-nginx-probe", 3, "24h"},
	} {
		fmt.Fprintf(&b, "[%s]\nenabled = true\nbackend = auto\nfilter = %s\n", jail.name, jail.name)
		b.WriteString("port = http,https\nusedns = no\n")
		fmt.Fprintf(&b, "logpath = /var/log/nginx/access.log\n          %s/*/logs/nginx/access.log\n", isolation.Home(""))
		fmt.Fprintf(&b, "maxretry = %d\nfindtime = 10m\nbantime = %s\n", jail.maxRetry, jail.banTime)
		b.WriteString("bantime.increment = true\nbantime.maxtime = 7d\n\n")
	}
	return b.String()
}
