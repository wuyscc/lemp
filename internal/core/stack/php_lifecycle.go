package stack

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"meow/internal/core/stack/php"
	"meow/internal/core/state"
)

// PHPStatus describes an installed PHP version and its FPM service state.
type PHPStatus struct {
	state.PHP
	Active  bool
	Default bool
}

func (s *Stack) phpEntry(ver string) state.PHP {
	d := s.Distro
	return state.PHP{
		Ver:        ver,
		FPMService: d.PHPFPMService(ver),
		FPMBin:     d.PHPFPMBin(ver),
		PoolDir:    filepath.Dir(d.PHPPoolFile(ver)),
		IniDir:     d.PHPIniDir(ver),
		SockDir:    filepath.Dir(d.PHPSock(ver)),
	}
}

// ResolveInstalledPHP returns ver if installed, falling back to DefaultPHP when ver is empty.
func (s *Stack) ResolveInstalledPHP(ver string) (string, error) {
	if ver == "" {
		ver = s.DefaultPHP()
	}
	if ver == "" {
		return "", fmt.Errorf("no PHP version installed")
	}
	if !s.HasPHP(ver) {
		return "", fmt.Errorf("PHP %s is not installed", ver)
	}
	return ver, nil
}

// ListPHP returns all installed PHP versions with their active and default status.
func (s *Stack) ListPHP(ctx context.Context) ([]PHPStatus, error) {
	if s.Env == nil {
		return nil, nil
	}
	def := s.DefaultPHP()
	out := make([]PHPStatus, 0, len(s.Env.PHP))
	for _, p := range s.Env.PHP {
		out = append(out, PHPStatus{
			PHP:     p,
			Active:  s.Svc.Active(ctx, p.FPMService),
			Default: p.Ver == def,
		})
	}
	return out, nil
}

// updatePHPList applies edit to the PHP list freshly read from env.json under
// the state lock and refreshes s.Env, so a stale s.Env never overwrites a
// change made by another process.
func (s *Stack) updatePHPList(edit func([]state.PHP) ([]state.PHP, error)) error {
	env, err := s.opts.State.UpdatePHPList(edit)
	if err != nil {
		return err
	}
	s.Env = env
	return nil
}

// recordPHPInstalled appends ver to env.json unless it is already listed.
func (s *Stack) recordPHPInstalled(ver string) error {
	entry := s.phpEntry(ver)
	return s.updatePHPList(func(phps []state.PHP) ([]state.PHP, error) {
		for _, p := range phps {
			if p.Ver == ver {
				return phps, nil
			}
		}
		return append(phps, entry), nil
	})
}

// recordPHPRemoved drops ver from env.json, refusing when the fresh list
// would be left empty.
func (s *Stack) recordPHPRemoved(ver string) error {
	return s.updatePHPList(func(phps []state.PHP) ([]state.PHP, error) {
		remaining := make([]state.PHP, 0, len(phps))
		for _, p := range phps {
			if p.Ver != ver {
				remaining = append(remaining, p)
			}
		}
		if len(remaining) == len(phps) {
			return phps, nil
		}
		if len(remaining) == 0 {
			return nil, onlyPHPError(ver)
		}
		return remaining, nil
	})
}

func onlyPHPError(ver string) error {
	return fmt.Errorf("cannot remove PHP %s: it is the only installed PHP version", ver)
}

// PHPInstallOptions configures installation of an additional PHP version.
type PHPInstallOptions struct {
	TuneRole string
	DryRun   bool
	AllowEOL bool
}

// InstallPHP installs an additional PHP version, updates env.json, and re-tunes PHP-FPM.
func (s *Stack) InstallPHP(ctx context.Context, ver string, opts PHPInstallOptions) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	if !php.ValidVersion(ver) {
		return fmt.Errorf("bad PHP version: %s (expected like 8.3)", ver)
	}
	if s.Env == nil {
		return fmt.Errorf("environment not loaded")
	}
	if s.HasPHP(ver) {
		return fmt.Errorf("PHP %s is already installed", ver)
	}
	if err := s.VersionsFinder(false).ValidatePHPInstall(ctx, ver, opts.AllowEOL); err != nil {
		return err
	}
	if err := s.PHPInstaller().Install(ctx, ver); err != nil {
		return err
	}
	if opts.DryRun {
		return nil
	}
	if err := s.recordPHPInstalled(ver); err != nil {
		return err
	}
	if opts.TuneRole == "" {
		opts.TuneRole = "shared"
	}
	if err := s.TunePHP(ctx, TuneOptions{Role: opts.TuneRole}); err != nil {
		return err
	}
	s.seedPackageCache(ctx)
	return nil
}

// PHPInUseError reports the sites that reference a PHP version.
type PHPInUseError struct {
	Version string
	Sites   []string
}

func (e *PHPInUseError) Error() string {
	return fmt.Sprintf("PHP %s is in use by site(s): %s (use --force to remove anyway)", e.Version, strings.Join(e.Sites, ", "))
}

// RemovePHP removes an installed PHP version unless it is the only version or in use by sites without force.
func (s *Stack) RemovePHP(ctx context.Context, ver string, force, dry bool) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	if !s.HasPHP(ver) {
		return fmt.Errorf("PHP %s is not installed", ver)
	}
	if len(s.Env.PHP) <= 1 {
		return onlyPHPError(ver)
	}
	if !force {
		sites, err := s.Site().List()
		if err != nil {
			return err
		}
		var usedBy []string
		for _, st := range sites {
			if st.PHP == ver {
				usedBy = append(usedBy, st.Domain)
			}
		}
		if len(usedBy) > 0 {
			return &PHPInUseError{Version: ver, Sites: usedBy}
		}
	}
	if err := s.PHPInstaller().Remove(ctx, ver); err != nil {
		return err
	}
	if dry {
		return nil
	}
	return s.recordPHPRemoved(ver)
}

// SetDefaultPHP promotes ver to index 0 in env.json. It fails when ver is no
// longer in the fresh list, even if a stale s.Env still has it.
func (s *Stack) SetDefaultPHP(ver string) error {
	if !s.HasPHP(ver) {
		return fmt.Errorf("PHP %s is not installed", ver)
	}
	return s.updatePHPList(func(phps []state.PHP) ([]state.PHP, error) {
		reordered := make([]state.PHP, 0, len(phps))
		for _, p := range phps {
			if p.Ver == ver {
				reordered = append(reordered, p)
			}
		}
		if len(reordered) == 0 {
			return nil, fmt.Errorf("PHP %s is not installed", ver)
		}
		for _, p := range phps {
			if p.Ver != ver {
				reordered = append(reordered, p)
			}
		}
		return reordered, nil
	})
}

// SetPHPConfig updates PHP settings for ver (or the default PHP version if ver is empty).
func (s *Stack) SetPHPConfig(ctx context.Context, ver string, kv map[string]string) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	ver, err := s.ResolveInstalledPHP(ver)
	if err != nil {
		return err
	}
	return s.PHPCfg().Set(ctx, ver, kv)
}

// ListPHPExt returns loaded PHP modules for ver (or the default PHP version if ver is empty).
func (s *Stack) ListPHPExt(ctx context.Context, ver string) ([]string, error) {
	if _, err := s.EnsureDistro(); err != nil {
		return nil, err
	}
	ver, err := s.ResolveInstalledPHP(ver)
	if err != nil {
		return nil, err
	}
	return s.PHPInstaller().ListExt(ctx, ver)
}

// AddPHPExt installs PHP extensions for ver (or the default PHP version if ver is empty).
func (s *Stack) AddPHPExt(ctx context.Context, ver string, exts []string) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	ver, err := s.ResolveInstalledPHP(ver)
	if err != nil {
		return err
	}
	return s.PHPInstaller().AddExt(ctx, ver, exts)
}

// RemovePHPExt removes PHP extensions for ver (or the default PHP version if ver is empty).
func (s *Stack) RemovePHPExt(ctx context.Context, ver string, exts []string) error {
	if _, err := s.EnsureDistro(); err != nil {
		return err
	}
	ver, err := s.ResolveInstalledPHP(ver)
	if err != nil {
		return err
	}
	return s.PHPInstaller().RemoveExt(ctx, ver, exts)
}
