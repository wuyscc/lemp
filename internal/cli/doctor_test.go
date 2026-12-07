package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

func TestCompletion(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		code, out, errb := run("completion", sh)
		if code != 0 || errb != "" || len(out) == 0 {
			t.Errorf("completion %s: code=%d len=%d err=%q", sh, code, len(out), errb)
		}
	}
	if code, _, _ := run("completion", "tcsh"); code != 1 {
		t.Errorf("completion tcsh: code=%d, want 1", code)
	}
	if code, _, _ := run("completion"); code != 1 {
		t.Errorf("completion (no arg): code=%d, want 1", code)
	}
}

func withFakeStatfs(t *testing.T, fn func(string) (uint64, error)) {
	t.Helper()
	orig := statfs
	statfs = fn
	t.Cleanup(func() { statfs = orig })
}

func writeOSRelease(t *testing.T, root string) {
	t.Helper()
	p := filepath.Join(root, "etc/os-release")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorPreInstallOKAndPorts(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)
	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "ss":
			return sys.Result{Stdout: []byte("State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	code, out, errb := runWith(h, "doctor")
	if code != 0 || errb != "" {
		t.Fatalf("doctor pre-install: code=%d out=%q err=%q", code, out, errb)
	}
	if !strings.Contains(out, "OS: ubuntu 24.04") || !strings.Contains(out, "Ports 80 and 443 are free") {
		t.Errorf("unexpected output: %q", out)
	}

	// Port 80 busy triggers warning, still exits 0.
	r.fn = func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "ss":
			return sys.Result{Stdout: []byte("State Recv-Q Send-Q Local Address:Port Peer Address:Port Process\nLISTEN 0 511 0.0.0.0:80 0.0.0.0:*\n")}, nil
		}
		return sys.Result{}, nil
	}
	code, _, errb = runWith(h, "doctor")
	if code != 0 || !strings.Contains(errb, "Port 80 is already in use") {
		t.Errorf("busy port 80: code=%d err=%q", code, errb)
	}
}

func TestDoctorDiskAndSystemd(t *testing.T) {
	root := t.TempDir()
	writeOSRelease(t, root)
	if err := os.MkdirAll(filepath.Join(root, "var/www"), 0o755); err != nil {
		t.Fatal(err)
	}

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "ss":
			return sys.Result{}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	// < 1 GB warns, exits 0.
	withFakeStatfs(t, func(string) (uint64, error) { return 500 * 1024 * 1024, nil })
	code, _, errb := runWith(h, "doctor")
	if code != 0 || !strings.Contains(errb, "< 1 GB recommended") {
		t.Errorf("low disk warn: code=%d err=%q", code, errb)
	}

	// < 200 MB fails, exits 1.
	withFakeStatfs(t, func(string) (uint64, error) { return 100 * 1024 * 1024, nil })
	code, _, errb = runWith(h, "doctor")
	if code != 1 || !strings.Contains(errb, "need >= 200 MB") {
		t.Errorf("crit disk fail: code=%d err=%q", code, errb)
	}

	// Missing systemd fails, exits 1.
	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })
	r.fn = func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		if c.Name == "systemctl" && len(c.Args) > 0 && c.Args[0] == "--version" {
			return sys.Result{}, errors.New("no systemd")
		}
		return sys.Result{}, nil
	}
	code, _, errb = runWith(h, "doctor")
	if code != 1 || !strings.Contains(errb, "systemd is required.") {
		t.Errorf("no systemd: code=%d err=%q", code, errb)
	}
}

func TestDoctorInstalled(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	// Add fpm_bin to env.json so doctor exercises FPMBin -t as well.
	envFile := filepath.Join(root, "etc/lemp/env.json")
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
		"php": []map[string]any{{
			"ver":         "8.3",
			"fpm_service": "php8.3-fpm",
			"fpm_bin":     "/usr/sbin/php-fpm8.3",
		}},
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}

	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "ufw":
			return sys.Result{Stdout: []byte("Status: active\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	code, out, errb := runWith(h, "doctor")
	if code != 0 || errb != "" {
		t.Fatalf("installed ok: code=%d out=%q err=%q", code, out, errb)
	}
	for _, want := range []string{
		"nginx service is active",
		"nginx -t passed",
		"mariadb service is active",
		"php8.3-fpm service is active",
		"/usr/sbin/php-fpm8.3 -t passed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}

	// Simulate nginx -t failure and inactive php8.3-fpm.
	r.fn = func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		if c.Name == "nginx" && len(c.Args) > 0 && c.Args[0] == "-t" {
			return sys.Result{}, errors.New("syntax error")
		}
		if c.Name == "systemctl" && len(c.Args) >= 3 && c.Args[2] == "php8.3-fpm" {
			return sys.Result{}, errors.New("inactive")
		}
		return sys.Result{}, nil
	}
	code, _, errb = runWith(h, "doctor")
	if code != 1 {
		t.Fatalf("installed failure: code=%d, want 1", code)
	}
	if !strings.Contains(errb, "nginx -t failed") || !strings.Contains(errb, "php8.3-fpm service is not active") {
		t.Errorf("unexpected err: %q", errb)
	}
}

func TestDoctorSecurityWarnings(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })

	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "ufw":
			return sys.Result{Stdout: []byte("Status: inactive\n")}, nil
		case "systemctl":
			if len(c.Args) >= 3 && c.Args[2] == "fail2ban" {
				return sys.Result{}, errors.New("inactive")
			}
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)

	code, out, errb := runWith(h, "doctor", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("doctor --json: code=%d out=%q err=%q", code, out, errb)
	}
	var doc doctorJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if !doc.OK {
		t.Fatalf("expected ok=true for warnings, got false")
	}
	got := map[string]string{}
	for _, c := range doc.Checks {
		got[c.Name] = c.Status
	}
	if got["fail2ban"] != "warn" || got["firewall"] != "warn" {
		t.Errorf("expected warn for fail2ban and firewall, got %v", got)
	}
}

func TestDoctorSecurityRHELFirewall(t *testing.T) {
	root := t.TempDir()
	setupInstalledRoot(t, root)
	osRel := filepath.Join(root, "etc/os-release")
	if err := os.WriteFile(osRel, []byte("ID=rocky\nVERSION_ID=\"9.4\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(root, "etc/lemp/env.json")
	envJSON, _ := json.Marshal(map[string]any{
		"family":         "rhel",
		"os":             "rocky 9.4",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
	})
	if err := os.WriteFile(envFile, envJSON, 0o644); err != nil {
		t.Fatal(err)
	}
	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })

	// firewalld active
	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		return sys.Result{}, nil
	}}
	h := testHost(root, nil, false, r)
	code, out, errb := runWith(h, "doctor", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("doctor rhel ok: code=%d out=%q err=%q", code, out, errb)
	}
	var doc doctorJSON
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	got := map[string]doctorCheckJSON{}
	for _, c := range doc.Checks {
		got[c.Name] = c
	}
	if got["firewall"].Status != "ok" || got["firewall"].Message != "firewalld is active" {
		t.Errorf("expected ok firewalld, got %+v", got["firewall"])
	}

	// firewalld inactive
	r.fn = func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		}
		if c.Name == "systemctl" && len(c.Args) >= 3 && c.Args[2] == "firewalld" {
			return sys.Result{}, errors.New("inactive")
		}
		return sys.Result{}, nil
	}
	code, out, errb = runWith(h, "doctor", "--json")
	if code != 0 || errb != "" {
		t.Fatalf("doctor rhel warn: code=%d out=%q err=%q", code, out, errb)
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, c := range doc.Checks {
		got[c.Name] = c
	}
	if got["firewall"].Status != "warn" || !strings.Contains(got["firewall"].Message, "firewalld is not active") {
		t.Errorf("expected warn firewalld, got %+v", got["firewall"])
	}
}
