package helper

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/panel/helper/rpc"
)

const installerPool = "; Managed by meow-lemp\n[example.com]\nuser = site_example_com\ngroup = site_example_com\n"

func TestWritePoolKeepsTheInstallerSiteUser(t *testing.T) {
	f := newSiteFix(t)
	if err := os.WriteFile(filepath.Join(f.pool, "example.com.conf"), []byte(installerPool), 0o644); err != nil {
		t.Fatal(err)
	}
	var owned []string
	f.s.cfg.LookupUser = func(name string) (int, int, error) {
		owned = append(owned, name)
		return os.Getuid(), os.Getgid(), nil
	}
	wantCode(t, do(f.s, rpc.ActionPHPWritePool, rpc.PoolArgs{Domain: "example.com", PHP: "8.3", PM: "ondemand", MaxChildren: 5}), "")
	conf := readOr(filepath.Join(f.pool, "lemp-example.com.conf"), "")
	for _, want := range []string{"[lemp-example.com]\n", "user = site_example_com\n", "group = site_example_com\n",
		"listen.owner = nginx\n", "listen.group = nginx\n"} {
		if !strings.Contains(conf, want) {
			t.Errorf("pool lacks %q:\n%s", want, conf)
		}
	}
	if len(owned) != 1 || owned[0] != "site_example_com" {
		t.Errorf("session dir owner looked up for %v", owned)
	}
}

func TestPanelVhostReplacesTheInstallerPool(t *testing.T) {
	f := newSiteFix(t)
	installer := filepath.Join(f.pool, "example.com.conf")
	if err := os.WriteFile(installer, []byte(installerPool), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "example.com", PHP: "8.3"}), "")
	if _, err := os.Stat(installer); !os.IsNotExist(err) {
		t.Errorf("installer pool left behind: %v", err)
	}

	// A file the installer did not write is not ours to delete.
	own := filepath.Join(f.pool, "other.com.conf")
	if err := os.WriteFile(own, []byte("[mine]\nuser = me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, rpc.VhostArgs{Domain: "other.com", PHP: "8.3"}), "")
	if _, err := os.Stat(own); err != nil {
		t.Errorf("foreign pool deleted: %v", err)
	}
}

func TestSiteUserOwnedTreesStayReadableByTheSiteUser(t *testing.T) {
	f := newSiteFix(t)
	web := f.s.cfg.WebGID
	siteUID := f.s.cfg.WebUID + 1
	if u, g := f.s.newEntryOwner(siteUID, web); u != siteUID || g != web {
		t.Errorf("new entry owner %d:%d", u, g)
	}
	// An archive taken before the site had its own user records other owners.
	if u, g := f.s.restoreOwner(siteUID, &tar.Header{Uid: f.s.cfg.WebUID}); u != siteUID || g != web {
		t.Errorf("restore into a site-user tree gave %d:%d", u, g)
	}
	if u, g := f.s.restoreOwner(0, &tar.Header{Uid: 12345}); u != 0 || g != web {
		t.Errorf("restore into a root tree gave %d:%d", u, g)
	}
}
