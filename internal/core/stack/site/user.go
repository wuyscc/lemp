package site

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"meow/internal/core/isolation"
)

const siteUserPrefix = "site_"

var poolUserRe = regexp.MustCompile(`(?m)^user\s*=\s*(\S+)`)

// SiteUser returns the default system username for domain, at most 32
// characters. Domains that differ only in punctuation share it; newSiteUser
// resolves that.
func SiteUser(domain string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	name := siteUserPrefix + nonAlnumRe.ReplaceAllString(d, "_")
	if len(name) <= 32 {
		return name
	}
	return hashedSiteUser(d)
}

// hashedSiteUser is the name made unique by a 6-hex-digit hash of the domain.
func hashedSiteUser(domain string) string {
	sanitized := nonAlnumRe.ReplaceAllString(domain, "_")
	const prefixLen = 32 - len(siteUserPrefix) - 1 - 6
	sum := sha256.Sum256([]byte(domain))
	return siteUserPrefix + sanitized[:min(len(sanitized), prefixLen)] + "_" + hex.EncodeToString(sum[:3])
}

// ExistingUser returns the per-site user domain already runs as: the one named
// by its installer or panel PHP-FPM pool, else the owner of its base
// directory. It returns "" for a site with no user of its own.
func ExistingUser(poolDirs []string, domain, base string) string {
	for _, dir := range poolDirs {
		for _, spec := range []PoolSpec{DefaultPoolSpec, PanelPoolSpec} {
			b, err := os.ReadFile(filepath.Join(dir, spec.ConfFile(domain)))
			if err != nil {
				continue
			}
			if m := poolUserRe.FindSubmatch(b); m != nil && strings.HasPrefix(string(m[1]), siteUserPrefix) {
				return string(m[1])
			}
		}
	}
	fi, err := os.Lstat(base)
	if err != nil {
		return ""
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	u, err := user.LookupId(strconv.FormatUint(uint64(st.Uid), 10))
	if err != nil || !strings.HasPrefix(u.Username, siteUserPrefix) {
		return ""
	}
	return u.Username
}

func (m *Manager) poolDirs() []string {
	dirs := make([]string, 0, len(m.Env.PHP))
	for _, p := range m.Env.PHP {
		dirs = append(dirs, m.poolDir(p.Ver))
	}
	return dirs
}

// userOf is the user the existing site domain runs as.
func (m *Manager) userOf(domain string) string {
	if e, ok, err := m.isolatedSite(domain); err == nil && ok {
		return e.User
	}
	base, err := m.vhosts().Get(domain, "root")
	if err != nil {
		base = filepath.Join(m.GetRoot(), domain)
	}
	if u := ExistingUser(m.poolDirs(), domain, base); u != "" {
		return u
	}
	return SiteUser(domain)
}

// userTaken reports whether a site other than domain runs as name.
func (m *Manager) userTaken(name, domain string) (bool, error) {
	// An isolated account is taken even while its site has no vhost.
	isolated, err := isolation.RegistryAt(m.State.Root).List()
	if err != nil {
		return false, err
	}
	for _, e := range isolated {
		if e.Domain != domain && e.User == name {
			return true, nil
		}
	}
	others, err := m.vhosts().List()
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, other := range others {
		if other != domain && m.userOf(other) == name {
			return true, nil
		}
	}
	return false, nil
}

// newSiteUser picks a user for domain that no other site runs as.
func (m *Manager) newSiteUser(domain string) (string, error) {
	name := SiteUser(domain)
	taken, err := m.userTaken(name, domain)
	if err != nil || !taken {
		return name, err
	}
	return hashedSiteUser(domain), nil
}
