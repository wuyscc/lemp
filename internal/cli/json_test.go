package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"meow/internal/core/sys"
)

func TestStatusJSON(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	envFile := filepath.Join(root, "etc/lemp/env.json")
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
		"php":            []map[string]any{{"ver": "8.3", "fpm_service": "php8.3-fpm"}},
		"db":             map[string]any{"engine": "mariadb", "service": "mariadb"},
	})
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	fr := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "nginx":
			return sys.Result{Stderr: []byte("nginx version: nginx/1.24.0\n")}, nil
		case "mariadb":
			return sys.Result{Stdout: []byte("mariadb  Ver 15.1 Distrib 10.11.6-MariaDB\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, fr)

	code, out, errs := runWith(h, "status", "--json")
	if code != 0 {
		t.Fatalf("status --json: code=%d err=%q", code, errs)
	}
	var got statusJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if got.OS.ID != "ubuntu" || len(got.Services) < 3 {
		t.Fatalf("unexpected status JSON: %+v", got)
	}
}

func TestDoctorJSON(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)
	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	code, out, errs := runWith(h, "doctor", "--json")
	if code != 0 || errs != "" {
		t.Fatalf("doctor --json: code=%d out=%q err=%q", code, out, errs)
	}
	var got doctorJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if !got.OK || len(got.Checks) == 0 {
		t.Fatalf("unexpected doctor JSON: %+v", got)
	}

	// Failure case still emits valid JSON and exits 1.
	withFakeStatfs(t, func(string) (uint64, error) { return 100 * 1024 * 1024, nil })
	code, out, _ = runWith(h, "doctor", "--json")
	if code != 1 {
		t.Fatalf("doctor --json fail: code=%d, want 1", code)
	}
	var failGot doctorJSON
	if err := json.Unmarshal([]byte(out), &failGot); err != nil {
		t.Fatalf("invalid fail JSON: %v\n%s", err, out)
	}
	if failGot.OK {
		t.Fatalf("expected OK=false in %+v", failGot)
	}
}

func TestVersionsJSON(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)
	// Seed fresh version caches so versions --json does not hit the network.
	cacheDir := filepath.Join(root, "var/cache/meow-lemp")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []struct {
		name, body string
	}{
		{"mariadb.txt", "10.11|1|2028-02-16|2023-02-16|1\n"},
		{"mysql.txt", "8.4|1|2032-04-30|2024-04-30|1\n"},
		{"php.txt", "8.3|0|2027-12-31|2023-11-23|1\n"},
	} {
		if err := os.WriteFile(filepath.Join(cacheDir, f.name), []byte(f.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	code, out, errs := runWith(h, "versions", "--json")
	if code != 0 {
		t.Fatalf("versions --json: code=%d err=%q", code, errs)
	}
	var got versionsJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if len(got.MariaDB.Rows) == 0 || len(got.MySQL.Rows) == 0 || len(got.PHP.Rows) == 0 {
		t.Fatalf("unexpected versions JSON: %+v", got)
	}
}

func TestPHPListJSON(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	h := testHost(root, nil, false, &fakeRunner{})

	code, out, errs := runWith(h, "php", "list", "--json")
	if code != 0 {
		t.Fatalf("php list --json: code=%d err=%q", code, errs)
	}
	var got []phpListRowJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if len(got) != 1 || got[0].Version != "8.3" || !got[0].Default || !got[0].Active {
		t.Fatalf("unexpected php list JSON: %+v", got)
	}
}

func TestDBListJSON(t *testing.T) {
	x := withDB(t)
	x.f.On("mariadb --batch --skip-column-names --default-character-set=utf8mb4", sys.Result{Stdout: []byte(
		"D\tshop\tutf8mb4\tutf8mb4_bin\n" +
			"U\t'app'@'localhost'\t\t\n" +
			"G\t'app'@'localhost'\tshop\tSELECT\n")}, nil)

	code, out, errs := x.run("", "list", "--json")
	if code != 0 {
		t.Fatalf("db list --json: code=%d err=%q", code, errs)
	}
	var got dbListJSON
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, out)
	}
	if len(got.Databases) != 1 || got.Databases[0].Name != "shop" || !got.Databases[0].Managed {
		t.Fatalf("unexpected db list JSON: %+v", got)
	}
	if len(got.Users) != 1 || got.Users[0].User != "app" || len(got.Grants) != 1 {
		t.Fatalf("unexpected users/grants JSON: %+v", got)
	}
}
