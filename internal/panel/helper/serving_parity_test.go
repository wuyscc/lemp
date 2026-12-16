package helper

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/stack/php"
	"meow/internal/core/stack/site"
	"meow/internal/panel/helper/rpc"
)

// TestCLIAndPanelRenderTheSameServingConfiguration creates a site through the
// CLI adapter (site.Manager.Add, as a panel application install runs it) and
// then writes the same site through the panel adapter (the helper's vhost and
// pool actions). Both must produce the same vhost and pool bytes, except for
// the two intentional differences named below.
func TestCLIAndPanelRenderTheSameServingConfiguration(t *testing.T) {
	const domain = "a.example.com"
	for _, c := range []struct {
		typ   string
		panel rpc.VhostArgs
	}{
		{"php", rpc.VhostArgs{Domain: domain, PHP: "8.3"}},
		{"wordpress", rpc.VhostArgs{Domain: domain, PHP: "8.3", AppType: "wordpress"}},
		{"laravel", rpc.VhostArgs{Domain: domain, PHP: "8.3", AppType: "laravel", Root: "public"}},
		{"static", rpc.VhostArgs{Domain: domain}},
	} {
		t.Run(c.typ, func(t *testing.T) {
			f := newIsoFixture(t, true)
			inv, err := f.s.loadPHPInventory()
			if err != nil {
				t.Fatal(err)
			}
			mgr := f.s.siteManager(inv)
			// Both adapters include meow's PHP snippet when it exists.
			mgr.PHPCfg = php.Cfg{Layout: mgr.Layout}
			if err := os.MkdirAll(filepath.Dir(mgr.PHPCfg.Snippet()), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(mgr.PHPCfg.Snippet(), []byte("client_max_body_size 64m;\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			res, err := mgr.Add(context.Background(), site.AddOptions{
				Domain: domain, Type: c.typ, PHP: "8.3", PanelCreationKey: "ABCDEFGHIJKLMNOPQRSTUVWXYZ",
			})
			if err != nil {
				t.Fatal(err)
			}
			pool := filepath.Join(f.poolDir, site.PoolName(domain))
			cliVhost, cliPool := readOptional(t, res.Vhost), readOptional(t, pool)
			if cliVhost == "" || (cliPool == "") != (c.typ == "static") {
				t.Fatalf("the CLI wrote vhost %q and pool %q", cliVhost, cliPool)
			}

			wantCode(t, do(f.s, rpc.ActionNginxWriteVhost, c.panel), "")
			panelVhost := readOptional(t, res.Vhost)
			if c.typ == "static" {
				// The CLI records the PHP version it was given even for a
				// static site; the panel records none.
				cliVhost = strings.Replace(cliVhost, " php=8.3\n", " php=-\n", 1)
			}
			if panelVhost != cliVhost {
				t.Errorf("vhost differs:\n--- cli\n%s\n--- panel\n%s", cliVhost, panelVhost)
			}

			if c.typ == "static" {
				if cliPool != "" {
					t.Errorf("static site has a pool:\n%s", cliPool)
				}
				return
			}
			// The CLI defaults are the panel's ondemand pool with 5 children.
			wantCode(t, do(f.s, rpc.ActionSiteServing, rpc.SiteServingArgs{
				Domain: domain,
				Vhost:  &c.panel,
				Pool:   &rpc.PoolArgs{Domain: domain, PHP: "8.3", PM: "ondemand", MaxChildren: 5},
			}), "")
			panelPool := readOptional(t, pool)
			cliHead, cliBody, _ := strings.Cut(cliPool, "\n")
			panelHead, panelBody, _ := strings.Cut(panelPool, "\n")
			// Only the header says who manages the pool.
			if cliHead != "; Managed by meow-lemp" || panelHead != "; Managed by meow-panel; manual edits are overwritten." {
				t.Errorf("pool headers = %q, %q", cliHead, panelHead)
			}
			if panelBody != cliBody {
				t.Errorf("pool differs:\n--- cli\n%s\n--- panel\n%s", cliBody, panelBody)
			}
		})
	}
}

func readOptional(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}
