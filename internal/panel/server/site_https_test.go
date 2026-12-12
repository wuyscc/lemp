package server

import (
	"context"
	"crypto/elliptic"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/panel/certtest"
	"meow/internal/panel/helper/rpc"
)

func TestSiteHTTPSChecksCustomCertificateBeforeAndDuringActivation(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		www, change  bool
	}{
		{name: "expired", reason: "outside its validity period"},
		{name: "missing www alias", reason: "configured www alias", www: true},
		{name: "replaced before activation", reason: "outside its validity period", change: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			se := newSiteEnv(t)
			const domain = "custom.example.com"
			code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain})
			if code != 201 {
				t.Fatalf("create: %d %v", code, out)
			}
			id := fmt.Sprint(out["data"].(map[string]any)["id"])
			vhost := filepath.Join(se.nginx, domain+".conf")
			original, err := os.ReadFile(vhost)
			if err != nil {
				t.Fatal(err)
			}
			if tc.www {
				conf := strings.Replace(string(original), "server_name "+domain+";", "server_name "+domain+" www."+domain+";", 1)
				if conf == string(original) {
					t.Fatal("could not configure the www alias")
				}
				original = []byte(conf)
				if err := os.WriteFile(vhost, original, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			certDir := filepath.Join(filepath.Dir(se.nginx), "certs", domain)
			if err := os.MkdirAll(certDir, 0o700); err != nil {
				t.Fatal(err)
			}
			_, issuer := certtest.NewCA("Custom")
			key := certtest.ECKey(elliptic.P256())
			now := time.Now()
			install := func(until time.Time) {
				t.Helper()
				leaf := issuer.Leaf(key, []string{domain}, now.Add(-2*time.Hour), until)
				pem := certtest.PEM(leaf, issuer.Cert)
				if err := os.WriteFile(filepath.Join(certDir, "fullchain.pem"), []byte(pem), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.www || tc.change {
				install(now.Add(time.Hour))
			} else {
				install(now.Add(-time.Hour))
			}
			path := "/api/v1/sites/" + id + "/https"
			code, out = se.req(t, "GET", path, nil)
			if code != 200 || out["data"].(map[string]any)["can_activate"] != tc.change {
				t.Fatalf("eligibility: %d %v", code, out)
			}
			code, out = se.req(t, "POST", path, map[string]string{"email": "admin@example.com"})
			if code != 202 {
				t.Fatalf("queue: %d %v", code, out)
			}
			attempted := false
			se.h.on = func(action string, _ any) (any, bool) {
				if action == rpc.ActionSiteServing {
					attempted = true
					install(now.Add(-time.Hour))
				}
				return nil, false
			}
			worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
			if err := worker.processJobs(context.Background()); err != nil {
				t.Fatal(err)
			}
			if attempted != tc.change || len(se.acme.Argv) != 0 {
				t.Fatalf("unexpected serving or issuance attempt: serving=%t certbot=%v", attempted, se.acme.Argv)
			}
			code, out = se.req(t, "GET", path, nil)
			if code != 200 {
				t.Fatalf("status: %d %v", code, out)
			}
			status := out["data"].(map[string]any)
			if status["state"] != "failed" || !strings.Contains(fmt.Sprint(status["error"]), tc.reason) {
				t.Fatalf("unexpected certificate failure: %v", status)
			}
			got, err := os.ReadFile(vhost)
			if err != nil || string(got) != string(original) {
				t.Fatalf("failed activation changed the vhost: %v", err)
			}
		})
	}
}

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
			worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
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

	worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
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
		worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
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
	worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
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
	worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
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

func TestSiteHTTPSDropsAWWWAliasWithoutDNS(t *testing.T) {
	se := newSiteEnv(t)
	domain := "nodns.example.com"
	se.dns["www."+domain] = true
	code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain, "www": true,
		"lets_encrypt": map[string]string{"email": "admin@example.com"}})
	if code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	path := "/api/v1/sites/" + fmt.Sprint(out["data"].(map[string]any)["id"])
	confPath := filepath.Join(se.nginx, domain+".conf")
	if conf, _ := os.ReadFile(confPath); !strings.Contains(string(conf), "server_name "+domain+" www."+domain+";") {
		t.Fatalf("new site should serve its resolving www alias:\n%s", conf)
	}
	// The www record is gone by the time the certificate is requested.
	delete(se.dns, "www."+domain)
	worker := &httpsSetup{sites: newSites(se.db, se.env, rpc.NewClientWithCaller(se.h), nil, newSiteRecords(se.db))}
	if err := worker.processJobs(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, out = se.req(t, "GET", path+"/https", nil)
	status := out["data"].(map[string]any)
	if status["state"] != "ready" || status["www_skipped"] != true {
		t.Fatalf("status %v", status)
	}
	if argv := strings.Join(se.acme.Argv[0], " "); strings.Contains(argv, "www.") {
		t.Fatalf("certificate requested the alias: %s", argv)
	}
	conf, _ := os.ReadFile(confPath)
	if !strings.Contains(string(conf), "server_name "+domain+";") || strings.Contains(string(conf), "www."+domain) ||
		!strings.Contains(string(conf), "ssl_certificate ") {
		t.Fatalf("vhost should serve HTTPS without the alias:\n%s", conf)
	}
	// A new request starts without the notice.
	if code, out := se.req(t, "POST", path+"/https", map[string]string{}); code != 202 {
		t.Fatalf("queue %d %v", code, out)
	}
	_, out = se.req(t, "GET", path+"/https", nil)
	if out["data"].(map[string]any)["www_skipped"] != false {
		t.Fatalf("notice kept: %v", out)
	}
}

func TestCertificateIssueReportsASkippedWWWAlias(t *testing.T) {
	se := newSiteEnv(t)
	domain := "issue.example.com"
	se.dns["www."+domain] = true
	if code, out := se.req(t, "POST", "/api/v1/sites", map[string]any{"domain": domain, "www": true}); code != 201 {
		t.Fatalf("create: %d %v", code, out)
	}
	for _, tc := range []struct {
		resolves, skipped bool
	}{{true, false}, {false, true}} {
		se.dns["www."+domain] = tc.resolves
		code, out := se.req(t, "POST", "/api/v1/certificates", map[string]any{"domain": domain, "email": "a@example.com"})
		if code != 201 || out["data"].(map[string]any)["www_skipped"] != tc.skipped {
			t.Fatalf("www resolves=%v: %d %v", tc.resolves, code, out)
		}
	}
}
