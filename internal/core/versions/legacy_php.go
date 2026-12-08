package versions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
)

type legacyPHPDistro interface {
	PHPRequiredPackages(version string) []string
}

type remiPHPIndex interface {
	PHPRemiIndexURL() string
}

// loadLegacyPHP accepts only a fresh cache or a full package check.
func (f *Finder) loadLegacyPHP(ctx context.Context, fetch func(context.Context, string) ([]byte, error), st *probeState) ([]Row, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d, ok := f.Distro.(legacyPHPDistro)
	if !ok {
		return nil, errors.New("legacy PHP package discovery is unavailable for this distro")
	}
	info := f.Distro.Info()
	// This cache records a full package check for the exact distro/arch.
	product := "php-legacy-" + info.Arch + "-" + info.Codename
	cache := f.cacheFile(product)
	if st, err := os.Stat(cache); err == nil && !f.Refresh && f.now().Sub(st.ModTime()) < f.ttl() {
		rows := readCache(cache)
		verified := make([]Row, 0, len(rows))
		for _, row := range rows {
			if row.Verified && phpCycle.MatchString(row.Version) && phpLifecycle(row, f.now()) == PHPEndOfLife {
				verified = append(verified, row)
			}
		}
		return verified, nil
	}

	data, err := fetch(ctx, "php")
	if err != nil {
		return nil, fmt.Errorf("could not verify legacy PHP lifecycle metadata: %w", err)
	}
	rows, err := parse("php", data)
	if err != nil {
		return nil, fmt.Errorf("could not read legacy PHP lifecycle metadata: %w", err)
	}
	var packages map[string]bool
	if idx := f.Distro.PHPIndexURL(); idx != "" {
		packages = f.phpIndex(ctx, st, idx)
		if st.transient || len(packages) == 0 {
			return nil, errors.New("could not verify legacy PHP packages in the Debian-family repository")
		}
	} else if repo, ok := f.Distro.(remiPHPIndex); ok {
		packages, err = f.fetchRemiPackages(ctx, repo.PHPRemiIndexURL())
		if err != nil {
			return nil, fmt.Errorf("could not verify legacy PHP packages in Remi: %w", err)
		}
	} else {
		return nil, errors.New("legacy PHP package index is unavailable for this distro")
	}

	legacy := make([]Row, 0)
	for _, row := range rows {
		if phpLifecycle(row, f.now()) != PHPEndOfLife {
			continue
		}
		required := d.PHPRequiredPackages(row.Version)
		if len(required) == 0 {
			continue
		}
		missing := false
		for _, name := range required {
			if !packages[name] {
				missing = true
				break
			}
		}
		if !missing {
			row.Verified = true
			legacy = append(legacy, row)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(legacy, func(i, j int) bool { return cmpVersion(legacy[i].Version, legacy[j].Version) > 0 })
	if err := writeCache(f.cacheDir(), cache, legacy); err != nil && f.UI != nil {
		f.UI.Warn("Cannot write legacy PHP version cache: %v", err)
	}
	return legacy, nil
}
