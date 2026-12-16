package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/panel/helper/rpc"
)

func TestAddSiteWithCustomRootCanRetryAfterFailedNginxCheck(t *testing.T) {
	se := newSiteEnv(t)
	const domain = "example.com"
	args := site(domain)
	args["root"] = "public/web"
	se.acme.Inner = func(name string, args []string) ([]byte, error) {
		if name == "nginx" && len(args) > 0 && args[0] == "-t" {
			return nil, errors.New("test configuration failure")
		}
		return nil, nil
	}
	if code, out := se.req(t, "POST", "/api/v1/sites", args); code != 422 {
		t.Fatalf("create with bad nginx configuration: %d %v", code, out)
	}
	host := filepath.Dir(se.dbPath)
	if entry, ok, err := isolation.RegistryAt(host).Get(domain); err != nil || ok {
		t.Fatalf("registry after failed creation: %+v, %v, %v", entry, ok, err)
	}
	paths, err := isolation.PathsFor(host, domain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(paths.Code, "public")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("custom root left behind: %v", err)
	}
	se.acme.Inner = nil
	if code, out := se.req(t, "POST", "/api/v1/sites", args); code != 201 {
		t.Fatalf("retry create: %d %v", code, out)
	}
}

func TestSiteCreationRecoversAfterLosingTheHostReply(t *testing.T) {
	se := newSiteEnv(t)
	const domain = "recover.example.com"
	se.h.after = func(action string) error {
		if action == rpc.ActionSitePrepareCreation {
			return errors.New("test lost prepare reply")
		}
		return nil
	}
	first := site(domain)
	first["user"] = "recover_site"
	if code, out := se.req(t, "POST", "/api/v1/sites", first); code != 502 {
		t.Fatalf("create with lost reply: %d %v", code, out)
	}
	if slices.Contains(se.h.calls, rpc.ActionSiteRemove) {
		t.Fatalf("attempted cleanup after losing prepare reply: %v", se.h.calls)
	}
	se.h.after = nil
	registry := isolation.RegistryAt(filepath.Dir(se.dbPath))
	before, found, err := registry.Get(domain)
	if err != nil || !found || before.State != isolation.StateActive || before.User != "recover_site" {
		t.Fatalf("prepared registry entry: %+v, %t, %v", before, found, err)
	}
	if _, err := os.Stat(filepath.Join(se.nginx, domain+".conf")); err != nil {
		t.Fatalf("server did not finish host preparation before losing the reply: %v", err)
	}

	se.acme.Inner = func(name string, args []string) ([]byte, error) {
		if name == "nginx" && slices.Contains(args, "-t") {
			return nil, errors.New("test rejected serving")
		}
		return nil, nil
	}
	retry := site(domain)
	retry["root"] = "retry-root"
	if code, out := se.req(t, "POST", "/api/v1/sites", retry); code != 422 {
		t.Fatalf("resume with rejected serving: %d %v", code, out)
	}
	if slices.Contains(se.h.calls, rpc.ActionSiteRemove) {
		t.Fatalf("attempted cleanup of recovered account: %v", se.h.calls)
	}
	se.acme.Inner = nil

	// Retry with only the persisted creation key and the host registry entry.
	if code, out := se.req(t, "POST", "/api/v1/sites", site(domain)); code != 201 {
		t.Fatalf("resume creation: %d %v", code, out)
	}
	after, found, err := registry.Get(domain)
	if err != nil || !found || after.ID != before.ID || after.User != before.User {
		t.Fatalf("retry replaced account: before %+v, after %+v, %t, %v", before, after, found, err)
	}
	var pending int
	if err := se.db.QueryRow(`SELECT COUNT(*) FROM site_creations WHERE domain = ?`, domain).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("pending creation after success: %d, %v", pending, err)
	}
}

func TestSiteCreationKeepsAnAccountPreparedByAnotherCaller(t *testing.T) {
	se := newSiteEnv(t)
	const domain = "existing.example.com"
	client := rpc.NewClientWithCaller(se.h)
	if _, err := client.CreateSite(context.Background(), rpc.SiteCreateArgs{Domain: domain}); err != nil {
		t.Fatal(err)
	}
	registry := isolation.RegistryAt(filepath.Dir(se.dbPath))
	before, found, err := registry.Get(domain)
	if err != nil || !found {
		t.Fatalf("existing account: %+v, %t, %v", before, found, err)
	}
	for _, state := range []string{isolation.StateActive, isolation.StateProvisioning} {
		t.Run(state, func(t *testing.T) {
			expected := before
			expected.State = state
			if err := registry.Put(expected); err != nil {
				t.Fatal(err)
			}
			if code, out := se.req(t, "POST", "/api/v1/sites", site(domain)); code < 400 {
				t.Fatalf("creation accepted an unrelated account: %d %v", code, out)
			}
			after, found, err := registry.Get(domain)
			if err != nil || !found || after != expected {
				t.Fatalf("creation changed an unrelated account: %+v, %t, %v", after, found, err)
			}
			if _, err := os.Stat(filepath.Join(se.nginx, domain+".conf")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("creation wrote a vhost for an unrelated account: %v", err)
			}
		})
	}
}

func TestSiteCreationRecordFailureCanRetryWithServingDisabled(t *testing.T) {
	se := newSiteEnv(t)
	const domain = "recover.example.com"
	if _, err := se.db.Exec(`CREATE TRIGGER reject_site_record BEFORE INSERT ON sites
		BEGIN SELECT RAISE(ABORT, 'test row failure'); END`); err != nil {
		t.Fatal(err)
	}
	args := site(domain)
	if code, out := se.req(t, "POST", "/api/v1/sites", args); code != 500 {
		t.Fatalf("create with failed record: %d %v", code, out)
	} else if reason, _, _ := errOf(out); reason != "site_record_pending" {
		t.Fatalf("create with failed record: %d %v", code, out)
	}
	vhost := filepath.Join(se.nginx, domain+".conf")
	if _, err := os.Stat(vhost); err != nil {
		t.Fatalf("serving after failed record: %v", err)
	}
	if _, err := se.db.Exec(`DROP TRIGGER reject_site_record`); err != nil {
		t.Fatal(err)
	}
	args["status"] = "disabled"
	if code, out := se.req(t, "POST", "/api/v1/sites", args); code != 201 {
		t.Fatalf("retry creation disabled: %d %v", code, out)
	}
	for _, artifact := range []string{vhost, filepath.Join(se.pool83, "meow-"+domain+".conf")} {
		if _, err := os.Stat(artifact); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("serving artifact after disabled retry %s: %v", artifact, err)
		}
	}
}

func TestSiteCreationCanRetryAfterHTTPSQueueWriteFails(t *testing.T) {
	se := newSiteEnv(t)
	const domain = "https-retry.example.com"
	if _, err := se.db.Exec(`CREATE TRIGGER reject_new_site_https BEFORE INSERT ON site_https_setup
		BEGIN SELECT RAISE(ABORT, 'test HTTPS request failure'); END`); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"domain": domain, "lets_encrypt": map[string]string{"email": "admin@example.com"}}
	code, out := se.req(t, "POST", "/api/v1/sites", in)
	if reason, _, _ := errOf(out); code != 500 || reason != "site_record_pending" {
		t.Fatalf("create with failed HTTPS request: %d %v", code, out)
	}
	if code, out := se.req(t, "GET", "/api/v1/sites", nil); code != 200 || len(rowsOf(out)) != 0 {
		t.Fatalf("site insert survived a failed HTTPS request: %d %v", code, out)
	}
	code, out = se.req(t, "POST", "/api/v1/tools/"+rpc.ToolWPInstall+"/run", map[string]string{"domain": domain, "php": "8.3"})
	if reason, _, _ := errOf(out); code != 409 || reason != "site_exists" {
		t.Fatalf("application creation bypassed the direct reservation: %d %v", code, out)
	}
	if _, err := se.db.Exec(`DROP TRIGGER reject_new_site_https`); err != nil {
		t.Fatal(err)
	}
	code, out = se.req(t, "POST", "/api/v1/sites", in)
	if code != 201 {
		t.Fatalf("retry: %d %v", code, out)
	}
	id := out["data"].(map[string]any)["id"]
	code, out = se.req(t, "GET", fmt.Sprintf("/api/v1/sites/%v/https", id), nil)
	if code != 200 || out["data"].(map[string]any)["state"] != "queued" {
		t.Fatalf("HTTPS request was not queued after retry: %d %v", code, out)
	}
}
