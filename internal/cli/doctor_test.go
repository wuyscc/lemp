package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"meow/internal/core/advisories"
	"meow/internal/core/packages"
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
		case "nft":
			return sys.Result{Stdout: []byte("table inet meow_host {\n}\n")}, nil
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
		case "nft":
			return sys.Result{Stdout: []byte("")}, nil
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

	// nftables active
	r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
		switch c.Name {
		case "uname":
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
		case "nft":
			return sys.Result{Stdout: []byte("table inet meow_host {\n}\n")}, nil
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
	if got["firewall"].Status != "ok" || got["firewall"].Message != "nftables firewall is active" {
		t.Errorf("expected ok nftables, got %+v", got["firewall"])
	}

	// nftables inactive
	r.fn = func(c sys.Cmd) (sys.Result, error) {
		if c.Name == "uname" {
			return sys.Result{Stdout: []byte("x86_64\n")}, nil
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
	if got["firewall"].Status != "warn" || !strings.Contains(got["firewall"].Message, "nftables firewall is not active") {
		t.Errorf("expected warn nftables, got %+v", got["firewall"])
	}
}

func writeDoctorPackageCache(t *testing.T, root string, adv *advisories.Report) {
	t.Helper()
	st := packages.Status{
		CheckedAt:  time.Now().UTC(),
		Updates:    []packages.Update{},
		Advisories: adv,
	}
	b, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(root, "var/cache/meow-lemp/packages.json")
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cachePath, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorAdvisories(t *testing.T) {
	withFakeStatfs(t, func(string) (uint64, error) { return 10 * 1024 * 1024 * 1024, nil })

	newHost := func(t *testing.T) (string, Host, *fakeRunner) {
		t.Helper()
		root := t.TempDir()
		setupInstalledRoot(t, root)
		r := &fakeRunner{fn: func(c sys.Cmd) (sys.Result, error) {
			switch c.Name {
			case "uname":
				return sys.Result{Stdout: []byte("x86_64\n")}, nil
			case "nft":
				return sys.Result{Stdout: []byte("table inet meow_host {\n}\n")}, nil
			}
			return sys.Result{}, nil
		}}
		return root, testHost(root, nil, false, r), r
	}

	assertNoPackageCmds := func(t *testing.T, r *fakeRunner) {
		t.Helper()
		for _, c := range r.calls {
			if c.Name == "apt" || c.Name == "apt-get" || c.Name == "dpkg-query" || c.Name == "dnf" || c.Name == "rpm" {
				t.Fatalf("doctor unexpectedly ran package command %s %v", c.Name, c.Args)
			}
		}
	}

	t.Run("no_cached_report_yet", func(t *testing.T) {
		_, h, r := newHost(t)

		code, out, errb := runWith(h, "doctor")
		if code != 0 || errb != "" {
			t.Fatalf("text doctor: code=%d out=%q err=%q", code, out, errb)
		}
		if !strings.Contains(out, "No advisory check cached yet; run 'meow packages list'") {
			t.Errorf("missing uncached advisory message in text output:\n%s", out)
		}

		code, out, errb = runWith(h, "doctor", "--json")
		if code != 0 || errb != "" {
			t.Fatalf("json doctor: code=%d out=%q err=%q", code, out, errb)
		}
		var doc doctorJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !doc.OK {
			t.Fatalf("expected doc.OK=true, got false")
		}
		var found *doctorCheckJSON
		for i := range doc.Checks {
			if doc.Checks[i].Name == "advisories" {
				found = &doc.Checks[i]
				break
			}
		}
		if found == nil || found.Status != "ok" || !strings.Contains(found.Message, "No advisory check cached yet") {
			t.Fatalf("unexpected advisories check: %+v", found)
		}
		assertNoPackageCmds(t, r)
	})

	t.Run("warns_on_critical_high_kev_eol", func(t *testing.T) {
		root, h, r := newHost(t)
		writeDoctorPackageCache(t, root, &advisories.Report{
			CheckedAt: time.Now().UTC(),
			Summary: advisories.Summary{
				Critical: 1,
				High:     2,
				KEV:      1,
				EOL:      1,
			},
		})

		code, out, errb := runWith(h, "doctor")
		if code != 0 {
			t.Fatalf("text doctor: code=%d out=%q err=%q", code, out, errb)
		}
		for _, want := range []string{"1 critical", "2 high", "1 KEV", "1 EOL", "meow packages list"} {
			if !strings.Contains(errb, want) {
				t.Errorf("missing %q in stderr warning:\n%s", want, errb)
			}
		}

		code, out, errb = runWith(h, "doctor", "--json")
		if code != 0 || errb != "" {
			t.Fatalf("json doctor: code=%d out=%q err=%q", code, out, errb)
		}
		var doc doctorJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if !doc.OK {
			t.Fatalf("expected doc.OK=true for advisory warnings, got false")
		}
		var found *doctorCheckJSON
		for i := range doc.Checks {
			if doc.Checks[i].Name == "advisories" {
				found = &doc.Checks[i]
				break
			}
		}
		if found == nil || found.Status != "warn" {
			t.Fatalf("expected warn advisories check, got %+v", found)
		}
		for _, want := range []string{"1 critical", "2 high", "1 KEV", "1 EOL", "meow packages list"} {
			if !strings.Contains(found.Message, want) {
				t.Errorf("missing %q in json message: %q", want, found.Message)
			}
		}
		assertNoPackageCmds(t, r)
	})

	t.Run("ok_when_no_severe_cves_or_eol", func(t *testing.T) {
		root, h, r := newHost(t)
		writeDoctorPackageCache(t, root, &advisories.Report{
			CheckedAt: time.Now().UTC(),
			Summary:   advisories.Summary{Medium: 1},
		})

		code, out, errb := runWith(h, "doctor")
		if code != 0 || errb != "" {
			t.Fatalf("text doctor: code=%d out=%q err=%q", code, out, errb)
		}
		if !strings.Contains(out, "No known CVEs in LEMP core components") {
			t.Errorf("missing ok advisory message in text output:\n%s", out)
		}

		code, out, errb = runWith(h, "doctor", "--json")
		if code != 0 || errb != "" {
			t.Fatalf("json doctor: code=%d out=%q err=%q", code, out, errb)
		}
		var doc doctorJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var found *doctorCheckJSON
		for i := range doc.Checks {
			if doc.Checks[i].Name == "advisories" {
				found = &doc.Checks[i]
				break
			}
		}
		if found == nil || found.Status != "ok" || found.Message != "No known CVEs in LEMP core components" {
			t.Fatalf("unexpected advisories check: %+v", found)
		}
		assertNoPackageCmds(t, r)
	})

	t.Run("warn_when_initial_advisory_sync_failed_without_cache", func(t *testing.T) {
		root, h, r := newHost(t)
		writeDoctorPackageCache(t, root, &advisories.Report{
			CheckedAt: time.Now().UTC(),
			Stale:     true,
			Error:     "feed unreachable",
		})

		code, out, errb := runWith(h, "doctor")
		if code != 0 || out == "" {
			t.Fatalf("text doctor: code=%d out=%q err=%q", code, out, errb)
		}
		if !strings.Contains(errb, "Initial advisory feed sync failed (feed unreachable)") {
			t.Errorf("missing warn advisory message in stderr:\n%s", errb)
		}

		code, out, errb = runWith(h, "doctor", "--json")
		if code != 0 || errb != "" {
			t.Fatalf("json doctor: code=%d out=%q err=%q", code, out, errb)
		}
		var doc doctorJSON
		if err := json.Unmarshal([]byte(out), &doc); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		var found *doctorCheckJSON
		for i := range doc.Checks {
			if doc.Checks[i].Name == "advisories" {
				found = &doc.Checks[i]
				break
			}
		}
		if found == nil || found.Status != "warn" || !strings.Contains(found.Message, "feed unreachable") {
			t.Fatalf("expected warn advisories check, got %+v", found)
		}
		assertNoPackageCmds(t, r)
	})
}
