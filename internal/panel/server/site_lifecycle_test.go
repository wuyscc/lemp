package server

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/isolation"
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
