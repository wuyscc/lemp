package stack

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"meow/internal/core/sys"
)

const fail2banJailRel = "etc/fail2ban/jail.d/99-meow.conf"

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

	s.step("Hardening firewall")
	sshPort := DetectSSHPort(s.opts.Root, ctx, s.opts.Runner)
	if err := d.FirewallHarden(ctx, sshPort); err != nil {
		return err
	}

	return s.configureFail2ban(ctx, sshPort, isDry, true)
}

func (s *Stack) configureFail2ban(ctx context.Context, sshPort int, isDry, firewallActive bool) error {
	d := s.Distro
	s.step("Configuring fail2ban")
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
	conf := renderFail2banJail(banaction, backend, sshPort)
	confPath := sys.NewRoot(s.opts.Root).Path(fail2banJailRel)
	if err := s.writeAndVerifyConfig(ctx, confPath, []byte(conf), isDry, sys.Cmd{Name: "fail2ban-client", Args: []string{"-t"}}); err != nil {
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

// writeAndVerifyConfig writes data to path and runs verify; on verification
// failure it restores the previous file (or removes a newly created one).
func (s *Stack) writeAndVerifyConfig(ctx context.Context, path string, data []byte, isDry bool, verify sys.Cmd) error {
	if isDry {
		if s.opts.UI != nil {
			s.opts.UI.DrySkip(verify.String())
		}
		return nil
	}

	prev, prevErr := os.ReadFile(path)
	if err := s.writeFile(path, data, 0o644); err != nil {
		return err
	}

	if res, err := s.opts.Runner.Run(ctx, verify); err != nil {
		if prevErr == nil {
			_ = sys.WriteFile(path, prev, 0o644)
		} else {
			_ = os.Remove(path)
		}
		if msg := strings.TrimSpace(string(res.Stderr)); msg != "" {
			return fmt.Errorf("%s failed: %w (%s)", verify.String(), err, msg)
		}
		return fmt.Errorf("%s failed: %w", verify.String(), err)
	}
	return nil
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
	b.WriteString("enabled = true\n")
	return b.String()
}
