package stack

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"meow/internal/core/hostlock"
	"meow/internal/core/hostsecurity"
	"meow/internal/core/sys"
	"meow/internal/core/txn"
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
	if !isDry {
		lockCtx, unlock, err := hostlock.Acquire(ctx, hostlock.Config(s.opts.Root), hostlock.Options{Wait: txn.DefaultLockWait})
		if err != nil {
			return err
		}
		defer unlock()
		ctx = lockCtx
		host := hostsecurity.Manager{Root: s.opts.Root, Runner: s.opts.Runner}
		if pending, err := host.Pending(); err != nil {
			return err
		} else if pending != nil {
			return fmt.Errorf("finish the pending %s change first", pending.Kind)
		}
	}
	banaction, backend := s.Distro.Fail2banConfig()
	if !firewallActive {
		banaction = "nftables-multiport"
	}
	root := sys.NewRoot(s.opts.Root)
	rendered := hostsecurity.Fail2banFiles(banaction, backend, sshPort)
	files := make([]configFile, 0, len(rendered))
	for _, name := range slices.Sorted(maps.Keys(rendered)) {
		files = append(files, configFile{path: root.Path(name), data: []byte(rendered[name])})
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
