package stack

import (
	"context"
	"time"

	"meow/internal/core/packages"
)

func (s *Stack) packageManager() packages.Manager {
	return packages.New(packages.Options{
		Root:           s.opts.Root,
		Runner:         s.opts.Runner,
		Env:            s.Env,
		Arch:           s.Info.Arch,
		AdvisoryClient: s.opts.HTTP,
	})
}

func (s *Stack) seedPackageCache(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	status, err := s.packageManager().Refresh(ctx, false)
	if err != nil {
		s.info("Could not save the package check: %v", err)
	} else if status.Error != "" {
		s.info("Package check: %s", status.Error)
	}
}

func (s *Stack) phpExtensionPackages(version string) (string, packages.PHPExtensions, error) {
	d, err := s.EnsureDistro()
	if err != nil {
		return "", packages.PHPExtensions{}, err
	}
	version, err = s.ResolveInstalledPHP(version)
	if err != nil {
		return "", packages.PHPExtensions{}, err
	}
	return version, s.packageManager().PHPExtensions(version, d.PHPRequiredPackages(version)), nil
}

// PHPExtensionCatalog reports repository candidates and installed packages for
// an installed PHP version.
func (s *Stack) PHPExtensionCatalog(ctx context.Context, version string) (packages.Catalog, error) {
	_, extensions, err := s.phpExtensionPackages(version)
	if err != nil {
		return packages.Catalog{}, err
	}
	return extensions.Catalog(ctx)
}

// ChangePHPPackage uses the explicit repository name selected from the PHP
// catalog. Legacy extension names are handled by AddPHPExt and RemovePHPExt.
func (s *Stack) ChangePHPPackage(ctx context.Context, version, name string, remove bool) error {
	version, extensions, err := s.phpExtensionPackages(version)
	if err != nil {
		return err
	}
	if remove {
		if err := extensions.Remove(ctx, name, s.opts.UI, s.opts.DryRun); err != nil {
			return err
		}
	} else {
		if err := extensions.CheckInstall(ctx, name); err != nil {
			return err
		}
		if err := s.Distro.PkgInstall(ctx, "Installing "+name, name); err != nil {
			return err
		}
	}
	return s.Svc.Restart(ctx, s.Distro.PHPFPMService(version))
}
