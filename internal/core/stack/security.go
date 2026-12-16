package stack

import (
	"context"
	"fmt"

	"meow/internal/core/hostsecurity"
	"meow/internal/core/sys"
)

// DetectSSHPort detects the configured SSH port via `sshd -T` or
// /etc/ssh/sshd_config under root, defaulting to 22.
func DetectSSHPort(root string, ctx context.Context, r sys.Runner) int {
	return (hostsecurity.Manager{Root: root, Runner: r}).DetectSSHPort(ctx)
}

// HardenSecurity configures Meow's native nftables firewall for SSH/HTTP/HTTPS
// and installs and configures fail2ban for sshd, nginx-http-auth, and nginx-botsearch.
func (s *Stack) HardenSecurity(ctx context.Context, dry bool) error {
	if _, err := s.EnsureDistro(); err != nil {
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
	sshPort := DetectSSHPort(s.opts.Root, ctx, s.opts.Runner)
	if !native {
		s.step("Hardening firewall")
		if err := s.configureFreshFirewallAndFail2ban(ctx, sshPort, isDry); err != nil {
			return err
		}
	} else {
		s.step(fail2banPhaseName)
		if err := s.configureFail2ban(ctx, sshPort, isDry, false); err != nil {
			return err
		}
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

// StageNativeFirewall lets the CLI supply missing packages before the trial
// takes the Config lock.
func (s *Stack) StageNativeFirewall(ctx context.Context, ports []int) (*hostsecurity.Pending, error) {
	host := hostsecurity.Manager{Root: s.opts.Root, Runner: s.opts.Runner}
	return host.StageNFTWithPackages(ctx, ports, func(ctx context.Context) (string, error) {
		d, err := s.EnsureDistro()
		if err != nil {
			return "", err
		}
		if err := s.installFail2banPackages(ctx, true); err != nil {
			return "", err
		}
		_, backend := d.Fail2banConfig()
		return backend, nil
	})
}

func (s *Stack) installFail2banPackages(ctx context.Context, needNFT bool) error {
	d := s.Distro
	if needNFT {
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
	return nil
}

func (s *Stack) configureFail2ban(ctx context.Context, sshPort int, isDry, firewallActive bool) error {
	if err := s.installFail2banPackages(ctx, !firewallActive); err != nil {
		return err
	}
	if isDry {
		if s.opts.UI != nil {
			s.opts.UI.DrySkip("fail2ban-client -t")
		}
		if err := s.Svc.Enable(ctx, "fail2ban"); err != nil {
			return err
		}
		return s.Svc.Restart(ctx, "fail2ban")
	}
	banaction, backend := s.Distro.Fail2banConfig()
	if !firewallActive {
		banaction = "nftables-multiport"
	}
	host := hostsecurity.Manager{Root: s.opts.Root, Runner: s.opts.Runner}
	return host.ApplyBaseFail2ban(ctx, banaction, backend, sshPort)
}

func (s *Stack) configureFreshFirewallAndFail2ban(ctx context.Context, sshPort int, isDry bool) error {
	if err := s.installFail2banPackages(ctx, true); err != nil {
		return err
	}
	if isDry {
		if s.opts.UI != nil {
			s.opts.UI.DrySkip("configure native nftables firewall and fail2ban")
		}
		if err := s.Svc.Enable(ctx, "fail2ban"); err != nil {
			return err
		}
		return s.Svc.Restart(ctx, "fail2ban")
	}
	_, backend := s.Distro.Fail2banConfig()
	host := hostsecurity.Manager{Root: s.opts.Root, Runner: s.opts.Runner}
	return host.ApplyFreshNFT(ctx, backend, sshPort)
}
