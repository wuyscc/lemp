package server

import (
	"context"
	"crypto/elliptic"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"meow/internal/core/isolation"
	coresite "meow/internal/core/stack/site"
	"meow/internal/panel/certtest"
	"meow/internal/panel/helper/rpc"
)

func TestApplicationCreationRecoversAndRegistersManagedSite(t *testing.T) {
	for _, tc := range []struct {
		tool, appType    string
		https, lostReply bool
	}{
		{tool: rpc.ToolWPInstall, appType: "wordpress", https: true},
		{tool: rpc.ToolLaravelNew, appType: "laravel", lostReply: true},
	} {
		t.Run(tc.appType, func(t *testing.T) {
			ctx := context.Background()
			se := newSiteEnv(t)
			domain := tc.appType + ".example.com"
			se.dns["www."+domain] = true
			var args rpc.ToolRunArgs
			var jobID string
			var running = true
			if tc.lostReply {
				se.h.fail[rpc.ActionToolsRun] = io.EOF
				// Exercise the lost reply independent of the fake helper's execution.
			}
			se.h.on = func(action string, in any) (any, bool) {
				switch action {
				case rpc.ActionToolsRun:
					args = in.(rpc.ToolRunArgs)
					jobID = rpc.AppJobID(args.CreationKey)
					var persisted int
					if err := se.db.QueryRow(`SELECT count(*) FROM app_site_creations WHERE job_id = ?`, jobID).
						Scan(&persisted); err != nil || persisted != 1 {
						t.Fatalf("creation was not recorded before dispatch: %d %v", persisted, err)
					}
					return rpc.ToolRunResult{Job: jobID}, true
				case rpc.ActionToolsList:
					if !running {
						return rpc.ToolListResult{}, true // helper restarted
					}
					return rpc.ToolListResult{Jobs: []rpc.ToolJob{{ID: jobID, Domain: domain, Tool: tc.tool, State: rpc.ToolRunning}}}, true
				case rpc.ActionSiteServing:
					a := in.(rpc.SiteServingArgs)
					if !tc.https || a.Vhost == nil || a.Vhost.AppType != tc.appType || !a.Vhost.SSL || a.Adopt {
						t.Errorf("wrong app activation: %+v", a)
					}
					return struct{}{}, true
				default:
					return nil, false
				}
			}

			body := map[string]any{"domain": domain, "php": "8.3"}
			if tc.https {
				body["lets_encrypt"] = map[string]string{"email": "admin@example.com"}
			}
			code, out := se.req(t, "POST", "/api/v1/tools/"+tc.tool+"/run", body)
			if code != 202 {
				t.Fatalf("start: %d %v", code, out)
			}
			jobID = out["data"].(map[string]any)["job"].(string)
			if tc.lostReply {
				if err := se.db.QueryRow(`SELECT creation_key FROM app_site_creations WHERE job_id = ?`, jobID).Scan(&args.CreationKey); err != nil {
					t.Fatal(err)
				}
			}
			statusPath := "/api/v1/tools/jobs/" + jobID + "/site"
			s := newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))
			worker := siteCreations{sites: s}
			if err := worker.processAppJobs(ctx); err != nil {
				t.Fatal(err)
			}
			_, out = se.req(t, "GET", statusPath, nil)
			if out["data"].(map[string]any)["state"] != "pending" {
				t.Fatalf("site was registered before the install finished: %v", out)
			}
			code, out = se.req(t, "POST", "/api/v1/sites", site(domain))
			if reason, _, _ := errOf(out); code != 409 || reason != "conflict" {
				t.Fatalf("direct creation bypassed the application reservation: %d %v", code, out)
			}
			httpsPath := "/api/v1/tools/jobs/" + jobID + "/https"
			if tc.https {
				_, out = se.req(t, "GET", httpsPath, nil)
				if out["data"].(map[string]any)["state"] != "waiting_for_app" {
					t.Fatalf("HTTPS began before site registration: %v", out)
				}
			}

			running = false
			root := filepath.Dir(se.www)
			p, _ := isolation.PathsFor(root, domain)
			if err := os.MkdirAll(filepath.Join(p.Code, "public"), 0o755); err != nil {
				t.Fatal(err)
			}
			reg := isolation.RegistryAt(root)
			entry := isolation.Entry{Domain: domain, ID: "00112233", User: isolation.DefaultUser(domain),
				UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive}
			conf := coresite.Header(tc.appType, "8.3", p.Code) +
				"server {\n listen 80;\n server_name " + domain + " www." + domain + ";\n root " + p.Code + "/public;\n}\n"
			if err := os.WriteFile(filepath.Join(se.nginx, domain+".conf"), []byte(conf), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := reg.Put(entry); err != nil {
				t.Fatal(err)
			}
			if err := worker.processAppJobs(ctx); err != nil {
				t.Fatal(err)
			}
			_, out = se.req(t, "GET", statusPath, nil)
			if out["data"].(map[string]any)["state"] != "pending" {
				t.Fatalf("registered a site with a different creation identity: %v", out)
			}
			entry.CreationKey = args.CreationKey
			if err := reg.Put(entry); err != nil {
				t.Fatal(err)
			}
			if _, err := se.db.Exec(`CREATE TRIGGER abort_app_create BEFORE UPDATE ON app_site_creations
				WHEN NEW.state = 'ready'
				BEGIN SELECT RAISE(ABORT, 'retry creation'); END`); err != nil {
				t.Fatal(err)
			}
			if err := worker.processAppJobs(ctx); err != nil {
				t.Fatal(err)
			}
			_, out = se.req(t, "GET", statusPath, nil)
			if out["data"].(map[string]any)["state"] != "pending" {
				t.Fatalf("registration failed without preserving the request: %v", out)
			}
			if code, out := se.req(t, "GET", "/api/v1/sites", nil); code != 200 || len(rowsOf(out)) != 0 {
				t.Fatalf("site insert survived a failed registration: %d %v", code, out)
			}
			if tc.https {
				code, out := se.req(t, "GET", httpsPath, nil)
				if code != 200 || out["data"].(map[string]any)["state"] != "waiting_for_app" {
					t.Fatalf("HTTPS request changed after a failed registration: %d %v", code, out)
				}
			}
			if _, err := se.db.Exec(`DROP TRIGGER abort_app_create`); err != nil {
				t.Fatal(err)
			}
			worker = siteCreations{sites: s} // panel restarted too
			for range 2 {
				if err := worker.processAppJobs(ctx); err != nil {
					t.Fatal(err)
				}
			}
			_, out = se.req(t, "GET", statusPath, nil)
			status := out["data"].(map[string]any)
			if status["state"] != "ready" || status["site_id"] == nil {
				t.Fatalf("site registration did not finish: %v", status)
			}
			siteID := strconv.FormatInt(int64(status["site_id"].(float64)), 10)
			_, out = se.req(t, "GET", "/api/v1/sites/"+siteID, nil)
			if out["data"].(map[string]any)["imported"] == true {
				t.Fatalf("new dashboard site is marked imported: %v", out)
			}
			if !tc.https {
				_, out = se.req(t, "GET", httpsPath, nil)
				if out["data"] != nil {
					t.Fatalf("unexpected HTTPS request: %v", out)
				}
				return
			}
			if err := (&httpsSetup{sites: s}).processJobs(ctx); err != nil {
				t.Fatal(err)
			}
			_, out = se.req(t, "GET", httpsPath, nil)
			if status := out["data"].(map[string]any); status["state"] != "ready" || status["site_id"] == nil {
				t.Fatalf("HTTPS did not finish: %v", status)
			}
			if len(se.acme.Argv) != 1 || !strings.Contains(strings.Join(se.acme.Argv[0], " "), "-d www."+domain) {
				t.Fatalf("certificate did not request the alias: %v", se.acme.Argv)
			}
		})
	}
}

func TestLegacyApplicationHTTPSRequestStillRegistersInstallerSite(t *testing.T) {
	ctx := context.Background()
	se, _ := importFixture(t)
	s := newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))
	jobID, domain := "0123456789abcdef", "wp.example.com"
	if err := enqueueHTTPS(ctx, s.db, nil, &jobID, domain, "admin@example.com", false); err != nil {
		t.Fatal(err)
	}
	if err := (siteCreations{sites: s}).processAppJobs(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := (httpsRequests{db: s.db}).toolStatus(ctx, jobID)
	if err != nil || status == nil || status.SiteID == 0 || status.State != httpsQueued {
		t.Fatalf("legacy HTTPS request was not linked: %+v, %v", status, err)
	}
	st, err := s.records.find(nil, strconv.FormatInt(status.SiteID, 10))
	if err != nil || !st.Imported {
		t.Fatalf("expected an imported installer site: %+v, %v", st, err)
	}
}

func TestApplicationCreationWithExistingSSL(t *testing.T) {
	ctx := context.Background()
	se := newSiteEnv(t)
	const domain = "wp-ssl.example.com"
	certDir := filepath.Join(filepath.Dir(se.nginx), "certs", domain)
	if err := os.MkdirAll(certDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, issuer := certtest.NewCA("Existing")
	key := certtest.ECKey(elliptic.P256())
	now := time.Now()
	leaf := issuer.Leaf(key, []string{domain, "www." + domain}, now.Add(-time.Hour), now.Add(24*time.Hour))
	if err := os.WriteFile(filepath.Join(certDir, "fullchain.pem"), []byte(certtest.PEM(leaf, issuer.Cert)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(certDir, "privkey.pem"), []byte("key"), 0o600); err != nil {
		t.Fatal(err)
	}

	var args rpc.ToolRunArgs
	var jobID string
	running := true
	se.h.on = func(action string, in any) (any, bool) {
		switch action {
		case rpc.ActionToolsRun:
			args = in.(rpc.ToolRunArgs)
			jobID = rpc.AppJobID(args.CreationKey)
			return rpc.ToolRunResult{Job: jobID}, true
		case rpc.ActionToolsList:
			if !running {
				return rpc.ToolListResult{Jobs: []rpc.ToolJob{{ID: jobID, Domain: domain, Tool: rpc.ToolWPInstall, State: rpc.ToolOK}}}, true
			}
			return rpc.ToolListResult{Jobs: []rpc.ToolJob{{ID: jobID, Domain: domain, Tool: rpc.ToolWPInstall, State: rpc.ToolRunning}}}, true
		case rpc.ActionSiteServing:
			a := in.(rpc.SiteServingArgs)
			if a.Vhost == nil || !a.Vhost.SSL || a.Adopt {
				t.Errorf("wrong app activation: %+v", a)
			}
			return struct{}{}, true
		default:
			return nil, false
		}
	}

	code, out := se.req(t, "POST", "/api/v1/tools/"+rpc.ToolWPInstall+"/run", map[string]any{
		"domain": domain,
		"php":    "8.3",
		"ssl":    true,
	})
	if code != 202 {
		t.Fatalf("start: %d %v", code, out)
	}
	jobID = out["data"].(map[string]any)["job"].(string)
	httpsPath := "/api/v1/tools/jobs/" + jobID + "/https"
	if code, out = se.req(t, "GET", httpsPath, nil); code != 200 || out["data"].(map[string]any)["state"] != "waiting_for_app" {
		t.Fatalf("HTTPS status while running = %d %v", code, out)
	}

	running = false
	root := filepath.Dir(se.www)
	p, _ := isolation.PathsFor(root, domain)
	if err := os.MkdirAll(filepath.Join(p.Code, "public"), 0o755); err != nil {
		t.Fatal(err)
	}
	reg := isolation.RegistryAt(root)
	entry := isolation.Entry{Domain: domain, ID: "00112244", User: isolation.DefaultUser(domain),
		UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive, CreationKey: args.CreationKey}
	if err := reg.Put(entry); err != nil {
		t.Fatal(err)
	}
	conf := coresite.Header("wordpress", "8.3", p.Code) +
		"server {\n listen 80;\n server_name " + domain + " www." + domain + ";\n root " + p.Code + "/public;\n}\n"
	if err := os.WriteFile(filepath.Join(se.nginx, domain+".conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}

	s := newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))
	if err := (siteCreations{sites: s}).processAppJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if code, out = se.req(t, "GET", httpsPath, nil); code != 200 || out["data"].(map[string]any)["state"] != "queued" {
		t.Fatalf("HTTPS status after registration = %d %v", code, out)
	}
	if err := (&httpsSetup{sites: s}).processJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if code, out = se.req(t, "GET", httpsPath, nil); code != 200 {
		t.Fatalf("GET %s: %d %v", httpsPath, code, out)
	}
	status := out["data"].(map[string]any)
	if status["state"] != "ready" || status["site_id"] == nil {
		t.Fatalf("HTTPS did not activate: %v", status)
	}
	if len(se.acme.Argv) != 0 {
		t.Fatalf("existing certificate should not trigger certbot: %v", se.acme.Argv)
	}
	siteID := strconv.FormatInt(int64(status["site_id"].(float64)), 10)
	if code, out = se.req(t, "GET", "/api/v1/sites/"+siteID, nil); code != 200 || out["data"].(map[string]any)["ssl"] != true {
		t.Fatalf("site SSL was not enabled: %d %v", code, out)
	}
}

func TestApplicationCreationSSLValidation(t *testing.T) {
	se := newSiteEnv(t)
	code, out := se.req(t, "POST", "/api/v1/tools/"+rpc.ToolStatus+"/run", map[string]any{"ssl": true})
	if _, _, fields := errOf(out); code != 422 || fields["ssl"] == "" {
		t.Fatalf("non-app tool with ssl = %d %v", code, out)
	}
	code, out = se.req(t, "POST", "/api/v1/tools/"+rpc.ToolWPInstall+"/run", map[string]any{
		"domain":       "both.example.com",
		"ssl":          true,
		"lets_encrypt": map[string]string{"email": "admin@example.com"},
	})
	if _, _, fields := errOf(out); code != 422 || fields["lets_encrypt"] == "" {
		t.Fatalf("ssl + lets_encrypt = %d %v", code, out)
	}
}
