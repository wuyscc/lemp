package helper

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

func TestSiteServingDocRootRollback(t *testing.T) {
	t.Run("failed validation leaves the site ready to retry", func(t *testing.T) {
		f := newSiteFix(t)
		const domain = "example.com"
		paths, err := isolation.PathsFor(f.base, domain)
		if err != nil {
			t.Fatal(err)
		}
		existing := filepath.Join(paths.Code, "public")
		if err := os.Mkdir(existing, 0o750); err != nil {
			t.Fatal(err)
		}
		a := rpc.SiteServingArgs{Domain: domain, Vhost: &rpc.VhostArgs{Domain: domain, Root: "public/web/current"}}
		f.fx.fail["nginx -t"] = errors.New("invalid config")
		wantCode(t, do(f.s, rpc.ActionSiteServing, a), rpc.CodeNginxTestFailed)
		if _, err := os.Stat(filepath.Join(existing, "web")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("new web directory left behind: %v", err)
		}
		if _, err := os.Stat(existing); err != nil {
			t.Fatalf("existing parent removed: %v", err)
		}
		delete(f.fx.fail, "nginx -t")
		wantCode(t, do(f.s, rpc.ActionSiteServing, a), "")
		if info, err := os.Stat(filepath.Join(existing, "web", "current")); err != nil || !info.IsDir() {
			t.Fatalf("doc root not created on retry: %v", err)
		}
	})

	t.Run("content created during validation survives rollback", func(t *testing.T) {
		f := newSiteFix(t)
		const domain = "example.com"
		paths, err := isolation.PathsFor(f.base, domain)
		if err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(paths.Code, "public", "web", "index.html")
		f.fx.on = func(c call) ([]byte, error, bool) {
			if !reflect.DeepEqual(c, call{"nginx", "-t"}) {
				return nil, nil, false
			}
			if err := os.WriteFile(marker, []byte("uploaded"), 0o640); err != nil {
				t.Fatal(err)
			}
			return nil, errors.New("invalid config"), true
		}
		a := rpc.SiteServingArgs{Domain: domain, Vhost: &rpc.VhostArgs{Domain: domain, Root: "public/web"}}
		wantCode(t, do(f.s, rpc.ActionSiteServing, a), rpc.CodeNginxTestFailed)
		if got := readOr(marker, ""); got != "uploaded" {
			t.Fatalf("uploaded content after rollback = %q", got)
		}
	})
}
