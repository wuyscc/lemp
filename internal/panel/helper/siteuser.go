package helper

import (
	"bytes"
	"context"
	"io/fs"
	"log"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"strconv"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/site"
	"meow/internal/core/txn"
)

// installerPoolMark opens every pool file the installer writes.
var installerPoolMark = []byte(site.DefaultPoolSpec.Header + "\n")

func lookupUser(name string) (uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		return 0, 0, err
	}
	if uid, err = strconv.Atoi(u.Uid); err != nil {
		return 0, 0, err
	}
	gid, err = strconv.Atoi(u.Gid)
	return uid, gid, err
}

// siteUser returns the per-site user domain already runs as and its ids. A
// site without one runs as the web user.
func (s *Server) siteUser(domain string) (name string, uid, gid int, err error) {
	inventory, err := s.loadPHPInventory()
	if err != nil {
		return "", 0, 0, err
	}
	var dirs []string
	for _, p := range inventory.versions {
		dirs = append(dirs, p.PoolDir)
	}
	if name = site.ExistingUser(dirs, domain, path.Join(s.cfg.SitesRoot, domain)); name != "" {
		if uid, gid, err = s.cfg.LookupUser(name); err == nil {
			return name, uid, gid, nil
		}
	}
	return s.cfg.WebUser, s.cfg.WebUID, s.cfg.WebGID, nil
}

// dropInstallerPools removes the pools the installer wrote for domain, once its
// vhost no longer points at them. Failures are logged, not returned: the vhost
// change already happened, and undoing the panel pool would break the site.
func (s *Server) dropInstallerPools(ctx context.Context, domain string) {
	// meow-<d>.conf is also the pool of the isolated site <d>, with the same
	// header. When in doubt it stays.
	if holder, isolated, err := isolation.RegistryAt(s.cfg.Root).PoolHolder(domain); err != nil || isolated {
		log.Printf("helper: installer pool domain=%s: kept, isolated site %q holds the name (err %v)", domain, holder, err)
		return
	}
	inventory, err := s.loadPHPInventory()
	if err != nil {
		log.Printf("helper: installer pool domain=%s: %v", domain, err)
		return
	}
	name := site.DefaultPoolSpec.ConfFile(domain)
	for _, p := range inventory.versions {
		b, err := os.ReadFile(filepath.Join(p.PoolDir, name))
		if err != nil || !bytes.HasPrefix(b, installerPoolMark) {
			continue
		}
		if err := (helperTxn{s: s, php: &p}).transact(ctx, []txn.Step{s.remove(p.PoolDir, name)}, "php-fpm:"+p.Ver); err != nil {
			log.Printf("helper: installer pool domain=%s php=%s: %v", domain, p.Ver, err)
		}
	}
}

// chownSessions hands a session dir and the session files in it to uid, so
// logins survive a site getting its own user.
func chownSessions(r *os.Root, domain string, uid, gid int) error {
	files, err := fs.ReadDir(r.FS(), domain)
	if err != nil {
		return err
	}
	for _, f := range files {
		if err := r.Lchown(path.Join(domain, f.Name()), uid, gid); err != nil {
			return err
		}
	}
	return r.Lchown(domain, uid, gid)
}
