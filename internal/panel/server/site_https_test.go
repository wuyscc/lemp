package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/panel/certtest"
	"meow/internal/panel/helper/rpc"
)

func TestSiteHTTPSSetupAndRetry(t *testing.T) {
	for _, php := range []string{"", "8.3"} {
		t.Run(map[string]string{"": "static", "8.3": "php"}[php], func(t *testing.T) {
			se := newSiteEnv(t)
			domain := "secure.example.com"
			body := map[string]any{"domain": domain, "php_version": php, "http_port": 8080, "https_port": 10443,
				"lets_encrypt": map[string]string{"email": "admin@example.com"}}
			code, out := se.req(t, "POST", "/api/v1/sites", body)
			if code != 201 {
				t.Fatalf("create: %d %v", code, out)
			}
			id := fmt.Sprint(out["data"].(map[string]any)["id"])
			path := "/api/v1/sites/" + id
			status := func(want string) map[string]any {
				t.Helper()
				code, out := se.req(t, "GET", path+"/https", nil)
				if code != 200 || out["data"].(map[string]any)["state"] != want {
					t.Fatalf("want status %q, got %d %v", want, code, out)
				}
				return out["data"].(map[string]any)
			}
			worker := &httpsSetup{sites: &sites{db: se.db, env: se.env, h: rpc.NewClientWithCaller(se.h)}}
			run := func() {
				t.Helper()
				if err := worker.processJobs(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			status("queued")
			confPath := filepath.Join(se.nginx, domain+".conf")
			initial, _ := os.ReadFile(confPath)
			if !strings.Contains(string(initial), "listen 8080;") || !strings.Contains(string(initial), "location / { return 404; }") {
				t.Fatalf("wrong initial vhost:\n%s", initial)
			}
			se.acme.Err, se.acme.Out = errors.New("certbot failed"), certtest.OutUnauthorized
			run()
			if err := status("failed")["error"]; !strings.Contains(fmt.Sprint(err), "port 80") {
				t.Fatalf("missing guidance: %v", err)
			}
			se.acme.Err, se.acme.Out = nil, ""
			_, _ = se.req(t, "POST", path+"/https", map[string]string{"email": "admin@example.com"})
			se.h.fail[rpc.ActionSiteServing] = &rpc.Error{Code: rpc.CodeNginxTestFailed, Message: "bad config"}
			run()
			if !status("failed")["can_activate"].(bool) {
				t.Fatal("issued certificate should be available to retry")
			}
			if current, _ := os.ReadFile(confPath); string(current) != string(initial) {
				t.Fatal("HTTP vhost changed after failed activation")
			}
			attempts := len(se.acme.Argv)
			delete(se.h.fail, rpc.ActionSiteServing)
			_, _ = se.req(t, "POST", path+"/https", map[string]string{})
			run()
			status("ready")
			if len(se.acme.Argv) != attempts {
				t.Fatal("retry issued another certificate")
			}
			got, _ := os.ReadFile(confPath)
			for _, expected := range []string{"listen 10443 ssl;", "http2 on;", "return 301 https://$host:10443$request_uri;"} {
				if !strings.Contains(string(got), expected) {
					t.Errorf("vhost lacks %s", expected)
				}
			}
			// Older PUT clients omit the ports.
			legacy := map[string]any{"domain": domain, "php_version": php}
			code, out = se.req(t, "PUT", path, legacy)
			if code != 200 {
				t.Fatalf("update: %d %v", code, out)
			}
			data := out["data"].(map[string]any)
			if data["http_port"] != float64(8080) || data["https_port"] != float64(10443) || data["ssl"] != true {
				t.Fatalf("PUT lost the configured ports or HTTPS setting: %v", data)
			}
		})
	}
}

func TestSiteHTTPSKeepsPendingRequestUntilCompletion(t *testing.T) {
	se := newSiteEnv(t)
	const domain = "pending.example.com"
	const email = "original@example.com"
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{
		"domain": domain, "lets_encrypt": map[string]string{"email": email},
	})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	path := "/api/v1/sites/" + id + "/https"
	code, out = se.req(t, "POST", path, map[string]string{"email": "another@example.com"})
	if code != 202 {
		t.Fatalf("requeue: %d %v", code, out)
	}
	code, out = se.req(t, "DELETE", path, nil)
	if code != 409 {
		t.Fatalf("disable while pending: %d %v", code, out)
	}

	worker := &httpsSetup{sites: &sites{db: se.db, env: se.env, h: rpc.NewClientWithCaller(se.h)}}
	if err := worker.processJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(se.acme.Calls) != 1 || se.acme.Calls[0] != domain+" "+email {
		t.Fatalf("pending request changed: %v", se.acme.Calls)
	}
	code, out = se.req(t, "DELETE", path, nil)
	if code != 200 || out["data"].(map[string]any)["state"] != "idle" {
		t.Fatalf("disable after completion: %d %v", code, out)
	}
}

func TestSiteHTTPSResumesAfterCompletionWriteFails(t *testing.T) {
	se := newSiteEnv(t)
	in := map[string]any{"domain": "resume.example.com", "lets_encrypt": map[string]string{"email": "admin@example.com"}}
	code, out := se.req(t, "POST", "/api/v1/sites", in)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	if _, err := se.db.Exec(`CREATE TRIGGER reject_https_completion BEFORE UPDATE ON site_https_setup
		WHEN NEW.state = 'ready' BEGIN SELECT RAISE(ABORT, 'test completion failure'); END`); err != nil {
		t.Fatal(err)
	}
	runWorker := func() {
		t.Helper()
		worker := &httpsSetup{sites: &sites{db: se.db, env: se.env, h: rpc.NewClientWithCaller(se.h)}}
		if err := worker.processJobs(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	runWorker()
	code, out = se.req(t, "GET", "/api/v1/sites/"+id, nil)
	if code != 200 || out["data"].(map[string]any)["ssl"] != true {
		t.Fatalf("site should be serving HTTPS: %d %v", code, out)
	}
	code, out = se.req(t, "GET", "/api/v1/sites/"+id+"/https", nil)
	if code != 200 || out["data"].(map[string]any)["state"] != "activating" {
		t.Fatalf("expected pending completion: %d %v", code, out)
	}
	if _, err := se.db.Exec(`DROP TRIGGER reject_https_completion`); err != nil {
		t.Fatal(err)
	}
	se.h.calls = nil
	runWorker()
	if len(se.h.calls) != 0 {
		t.Fatalf("completion replayed finished host work: %v", se.h.calls)
	}
	code, out = se.req(t, "GET", "/api/v1/sites/"+id+"/https", nil)
	if code != 200 || out["data"].(map[string]any)["state"] != "ready" {
		t.Fatalf("expected completed setup: %d %v", code, out)
	}
}

func TestSiteHTTPSStopsWhenSiteIsRecreatedDuringIssuance(t *testing.T) {
	se := newSiteEnv(t)
	in := map[string]any{"domain": "replace.example.com", "lets_encrypt": map[string]string{"email": "admin@example.com"}}
	code, out := se.req(t, "POST", "/api/v1/sites", in)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	path := "/api/v1/sites/" + id
	replaced := false
	se.h.on = func(action string, _ any) (any, bool) {
		if action != rpc.ActionCertIssue {
			return nil, false
		}
		code, out := se.req(t, "DELETE", path, nil)
		if code != 200 {
			t.Fatalf("delete: %d %v", code, out)
		}
		code, out = se.req(t, "POST", "/api/v1/sites", in)
		if code != 201 || fmt.Sprint(out["data"].(map[string]any)["id"]) != id {
			t.Fatalf("expected recreated site to reuse the numeric ID: %d %v", code, out)
		}
		replaced = true
		return rpc.CertInfo{}, true
	}
	worker := &httpsSetup{sites: &sites{db: se.db, env: se.env, h: rpc.NewClientWithCaller(se.h)}}
	if err := worker.processJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !replaced {
		t.Fatal("certificate issuance did not trigger replacement")
	}
	code, out = se.req(t, "GET", path+"/https", nil)
	if code != 200 || out["data"].(map[string]any)["state"] != "queued" {
		t.Fatalf("old request changed replacement's queue state: %d %v", code, out)
	}
	code, out = se.req(t, "GET", path, nil)
	if code != 200 || out["data"].(map[string]any)["ssl"] != false {
		t.Fatalf("old request activated replacement: %d %v", code, out)
	}
}

func TestSiteHTTPSLateCompletionLeavesRetryQueued(t *testing.T) {
	se := newSiteEnv(t)
	in := map[string]any{"domain": "retry.example.com", "lets_encrypt": map[string]string{"email": "admin@example.com"}}
	code, out := se.req(t, "POST", "/api/v1/sites", in)
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	id := fmt.Sprint(out["data"].(map[string]any)["id"])
	path := "/api/v1/sites/" + id + "/https"
	var old httpsJob
	if err := se.db.QueryRow(`SELECT id, generation FROM site_https_setup WHERE site_id = ?`, id).Scan(&old.id, &old.generation); err != nil {
		t.Fatal(err)
	}
	worker := &httpsSetup{sites: &sites{db: se.db, env: se.env, h: rpc.NewClientWithCaller(se.h)}}
	ctx := context.Background()
	se.acme.Err, se.acme.Out = errors.New("certbot failed"), certtest.OutUnauthorized
	if err := worker.processJobs(ctx); err != nil {
		t.Fatal(err)
	}
	code, out = se.req(t, "POST", path, map[string]string{"email": "retry@example.com"})
	if code != 202 {
		t.Fatalf("retry: %d %v", code, out)
	}
	for _, outcome := range []error{nil, errors.New("late failure")} {
		if err := worker.finish(ctx, old, outcome); !errors.Is(err, errHTTPSJobGone) {
			t.Fatalf("stale completion returned %v, want errHTTPSJobGone", err)
		}
	}
	var state, email string
	var retry httpsJob
	if err := se.db.QueryRow(`SELECT state, email, id, generation FROM site_https_setup WHERE id = ?`, old.id).
		Scan(&state, &email, &retry.id, &retry.generation); err != nil {
		t.Fatal(err)
	}
	if state != "queued" || email != "retry@example.com" {
		t.Fatalf("late completion changed the retry: state %q, email %q", state, email)
	}
	code, out = se.req(t, "DELETE", "/api/v1/sites/"+id, nil)
	if code != 200 {
		t.Fatalf("delete: %d %v", code, out)
	}
	if err := worker.finish(ctx, retry, nil); !errors.Is(err, errHTTPSJobGone) {
		t.Fatalf("deleted request completion returned %v, want errHTTPSJobGone", err)
	}
}

func TestApplicationJobQueuesSiteHTTPS(t *testing.T) {
	for tool, appType := range map[string]string{rpc.ToolWPInstall: "wordpress", rpc.ToolLaravelNew: "laravel"} {
		t.Run(appType, func(t *testing.T) {
			se := newSiteEnv(t)
			domain, jobID := appType+".example.com", "0123456789abcdef"
			var state = rpc.ToolRunning
			var forgotJob bool
			se.h.on = func(action string, args any) (any, bool) {
				switch action {
				case rpc.ActionToolsRun:
					return rpc.ToolRunResult{Job: jobID}, true
				case rpc.ActionToolsList:
					if forgotJob {
						return rpc.ToolListResult{}, true
					}
					return rpc.ToolListResult{Jobs: []rpc.ToolJob{{ID: jobID, Domain: domain, Tool: tool, State: state}}}, true
				case rpc.ActionSiteServing:
					a := args.(rpc.SiteServingArgs)
					if a.Vhost.AppType != appType || !a.Vhost.SSL || !a.Adopt {
						t.Errorf("wrong app activation: %+v", a)
					}
					return struct{}{}, true
				default:
					return nil, false
				}
			}
			code, out := se.req(t, "POST", "/api/v1/tools/"+tool+"/run", map[string]any{
				"domain": domain, "php": "8.3", "lets_encrypt": map[string]string{"email": "admin@example.com"},
			})
			if code != 202 {
				t.Fatalf("start: %d %v", code, out)
			}
			statusPath := "/api/v1/tools/jobs/" + jobID + "/https"
			worker := &httpsSetup{sites: &sites{db: se.db, env: se.env, h: rpc.NewClientWithCaller(se.h)}}
			if err := worker.processJobs(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, out = se.req(t, "GET", statusPath, nil)
			if out["data"].(map[string]any)["state"] != "waiting_for_app" {
				t.Fatalf("job started HTTPS before install finished: %v", out)
			}
			state = rpc.ToolOK
			// Exercise the installer-vhost fallback when helper history has been lost.
			forgotJob = tool == rpc.ToolLaravelNew
			root := filepath.Dir(se.www)
			p, _ := isolation.PathsFor(root, domain)
			if err := os.MkdirAll(filepath.Join(p.Code, "public"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := isolation.RegistryAt(root).Put(isolation.Entry{Domain: domain, ID: "00112233", User: isolation.DefaultUser(domain),
				UID: os.Getuid(), GID: os.Getgid(), State: isolation.StateActive}); err != nil {
				t.Fatal(err)
			}
			conf := installerVhost(se, domain, appType, "8.3", false)
			if err := os.WriteFile(filepath.Join(se.nginx, domain+".conf"), []byte(conf), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := worker.processJobs(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, out = se.req(t, "GET", statusPath, nil)
			data := out["data"].(map[string]any)
			if data["state"] != "ready" || data["site_id"] == nil {
				t.Fatalf("HTTPS was not completed in the background: %v", data)
			}
			if len(se.acme.Argv) != 1 || !strings.Contains(strings.Join(se.acme.Argv[0], " "), "-d www."+domain) {
				t.Fatalf("certificate did not request the installer alias: %v", se.acme.Argv)
			}
		})
	}
}
