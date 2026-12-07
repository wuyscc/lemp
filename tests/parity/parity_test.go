package parity_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"meow/internal/cli"
	"meow/internal/core/sys"
)

type parityEnv struct {
	t        *testing.T
	initDir  string
	bashRoot string
	goRoot   string
	bashBin  string
	runner   *sys.Fake
	env      map[string]string
}

func locateInit(t *testing.T) string {
	t.Helper()
	initDir, err := filepath.Abs(filepath.Join("..", "..", "init"))
	if err != nil {
		t.Fatalf("resolve init dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(initDir, "meow")); errors.Is(err, os.ErrNotExist) {
		t.Skip("init/meow not present; skipping differential parity tests")
	}
	return initDir
}

func newParityEnv(t *testing.T) *parityEnv {
	t.Helper()
	initDir := locateInit(t)
	bashRoot := t.TempDir()
	goRoot := t.TempDir()
	bashBin := t.TempDir()

	for _, root := range []string{bashRoot, goRoot} {
		initRootFiles(t, root)
	}
	writeBashStubs(t, bashBin, bashRoot)

	return &parityEnv{
		t:        t,
		initDir:  initDir,
		bashRoot: bashRoot,
		goRoot:   goRoot,
		bashBin:  bashBin,
		runner:   sys.NewFake(),
		env: map[string]string{
			"MEOW_YES":    "1",
			"MEOW_REMOVE": "y",
			"MEOW_FIX":    "y",
			"NO_COLOR":    "1",
		},
	}
}

func initRootFiles(t *testing.T, root string) {
	t.Helper()
	dirs := []string{
		"etc/os-release",
		"etc/meow-lemp/state",
		"etc/lemp/env.json",
		"etc/nginx/conf.d",
		"etc/php/8.3/fpm/conf.d",
		"var/www",
		"usr/share/phpmyadmin/index.php",
		"var/lib/phpmyadmin/tmp",
	}
	for _, p := range dirs {
		full := filepath.Join(root, p)
		if strings.HasSuffix(p, "conf.d") || p == "var/www" || p == "var/lib/phpmyadmin/tmp" {
			must(t, os.MkdirAll(full, 0o755))
		} else {
			must(t, os.MkdirAll(filepath.Dir(full), 0o755))
		}
	}
	must(t, os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(root, "etc/meow-lemp/state"), []byte("installed=1\n"), 0o644))
	envJSON, err := json.Marshal(map[string]any{
		"family":         "debian",
		"os":             "ubuntu 24.04",
		"nginx_conf_dir": filepath.Join(root, "etc/nginx"),
		"sites_root":     filepath.Join(root, "var/www"),
		"web_user":       "nginx",
		"php": []map[string]any{{
			"ver":         "8.3",
			"fpm_service": "php8.3-fpm",
		}},
		"db": map[string]any{
			"engine":  "mariadb",
			"service": "mariadb",
		},
	})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(root, "etc/lemp/env.json"), envJSON, 0o644))
	must(t, os.WriteFile(filepath.Join(root, "usr/share/phpmyadmin/index.php"), []byte("<?php\n"), 0o644))
}

func writeBashStubs(t *testing.T, binDir, bashRoot string) {
	t.Helper()
	cmdLog := filepath.Join(bashRoot, "cmd.log")
	stubs := map[string]string{
		"nginx":       "#!/bin/sh\nexit 0\n",
		"php-fpm":     "#!/bin/sh\nexit 0\n",
		"php-fpm8.3":  "#!/bin/sh\nexit 0\n",
		"systemctl":   "#!/bin/sh\nexit 0\n",
		"chown":       fmt.Sprintf("#!/bin/sh\necho \"chown $*\" >> %q\nexit 0\n", cmdLog),
		"find":        fmt.Sprintf("#!/bin/sh\necho \"find $*\" >> %q\nexit 0\n", cmdLog),
		"chmod":       fmt.Sprintf("#!/bin/sh\necho \"chmod $*\" >> %q\nexit 0\n", cmdLog),
	}
	for name, body := range stubs {
		p := filepath.Join(binDir, name)
		must(t, os.WriteFile(p, []byte(body), 0o755))
	}
}

func (e *parityEnv) runBash(cmdCall string) (int, string, string) {
	e.t.Helper()
	script := fmt.Sprintf(`set -uo pipefail
export MEOW_HOME=%q
export MEOW_TEST_ROOT=%q
export MEOW_NGINX_DIR=%q
export MEOW_SITES_ROOT=%q
export MEOW_CREDS=%q
export MEOW_LOG=/dev/null
export NO_COLOR=1
export PATH=%q:"$PATH"
OS_FAMILY=debian
OS_ID=ubuntu
OS_VERSION=24.04
PHP_VERSIONS=(8.3)
DB_ENGINE=mariadb
DB_SERVICE=mariadb
for f in ui prompt pkg txn creds htpasswd render state tune; do . "$MEOW_HOME/lib/$f.sh"; done
. "$MEOW_HOME/distro/debian.sh"
for m in nginx vhost login pma phpini phpcfg site tune; do . "$MEOW_HOME/modules/$m.sh"; done
distro_php_ini_dir() { echo %q"/etc/php/$1/fpm/conf.d"; }
distro_php_fpm_bin() { echo "php-fpm$1"; }
PMA_DIR=%q/usr/share/phpmyadmin
PMA_VAR=%q/var/lib/phpmyadmin
state_load
%s
`,
		e.initDir,
		e.bashRoot,
		filepath.Join(e.bashRoot, "etc/nginx"),
		filepath.Join(e.bashRoot, "var/www"),
		filepath.Join(e.bashRoot, "root/.meow-lemp/credentials"),
		e.bashBin,
		e.bashRoot,
		e.bashRoot,
		e.bashRoot,
		cmdCall,
	)

	cmd := exec.Command("bash", "-c", script)
	env := os.Environ()
	for k, v := range e.env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		} else {
			e.t.Fatalf("exec bash: %v", err)
		}
	}
	return code, out.String(), errb.String()
}

func (e *parityEnv) runGo(args ...string) (int, string, string) {
	e.t.Helper()
	restore := cli.WithTestEnv(cli.TestEnvOptions{
		Root:   e.goRoot,
		Env:    e.env,
		TTY:    false,
		NumCPU: 2,
		Runner: e.runner,
	})
	defer restore()
	var out, errb bytes.Buffer
	code := cli.Run(args, &out, &errb)
	return code, out.String(), errb.String()
}

func (e *parityEnv) runBoth(bashCmd string, goArgs ...string) (bashOut, goOut string) {
	e.t.Helper()
	bCode, bOut, bErr := e.runBash(bashCmd)
	gCode, gOut, gErr := e.runGo(goArgs...)
	if bCode != 0 || gCode != 0 {
		e.t.Fatalf("command failed:\n  bash (%d): %s\n  stderr: %s\n  go (%d): %s\n  stderr: %s",
			bCode, bOut, bErr, gCode, gOut, gErr)
	}
	return bOut, gOut
}

func normalizeRoot(s, root string) string {
	return strings.ReplaceAll(s, root, "ROOT")
}

func assertFilesIdentical(t *testing.T, bashRoot, goRoot, relPath string) {
	t.Helper()
	bBytes, err := os.ReadFile(filepath.Join(bashRoot, relPath))
	if err != nil {
		t.Fatalf("read bash %s: %v", relPath, err)
	}
	gBytes, err := os.ReadFile(filepath.Join(goRoot, relPath))
	if err != nil {
		t.Fatalf("read go %s: %v", relPath, err)
	}
	bNorm := normalizeRoot(string(bBytes), bashRoot)
	gNorm := normalizeRoot(string(gBytes), goRoot)
	if bNorm != gNorm {
		t.Fatalf("file %s differs:\n--- bash ---\n%s\n--- go ---\n%s", relPath, bNorm, gNorm)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// assertVhostMatchesBashWithIsolatedPool verifies Go's per-vhost PHP-FPM pool
// isolation (an intentional improvement over bash's shared pool) and checks that
// the rest of the rendered nginx vhost matches bash verbatim.
func assertVhostMatchesBashWithIsolatedPool(t *testing.T, bashRoot, goRoot, domain string) {
	t.Helper()
	relPath := filepath.Join("etc/nginx/conf.d", domain+".conf")
	bBytes, err := os.ReadFile(filepath.Join(bashRoot, relPath))
	if err != nil {
		t.Fatalf("read bash %s: %v", relPath, err)
	}
	gBytes, err := os.ReadFile(filepath.Join(goRoot, relPath))
	if err != nil {
		t.Fatalf("read go %s: %v", relPath, err)
	}
	wantSock := "unix:/run/php/php8.3-fpm-" + domain + ".sock"
	gStr := string(gBytes)
	if !strings.Contains(gStr, wantSock) {
		t.Fatalf("go vhost %s missing isolated socket %q:\n%s", relPath, wantSock, gStr)
	}
	poolPath := filepath.Join(goRoot, "etc/php/8.3/fpm/pool.d", domain+".conf")
	if _, err := os.Stat(poolPath); err != nil {
		t.Fatalf("go missing isolated PHP-FPM pool %s: %v", poolPath, err)
	}

	bNorm := normalizeRoot(string(bBytes), bashRoot)
	gNorm := normalizeRoot(strings.ReplaceAll(gStr, wantSock, "unix:/run/php/php8.3-fpm.sock"), goRoot)
	if bNorm != gNorm {
		t.Fatalf("file %s differs beyond isolated socket:\n--- bash ---\n%s\n--- go ---\n%s", relPath, bNorm, gNorm)
	}
}

func TestParitySiteAddTypes(t *testing.T) {
	e := newParityEnv(t)
	cases := []struct {
		domain string
		typ    string
	}{
		{"php.example.com", "php"},
		{"static.example.com", "static"},
		{"wp.example.com", "wordpress"},
		{"laravel.example.com", "laravel"},
	}
	for _, tc := range cases {
		e.runBoth(
			fmt.Sprintf("site_add %s --type %s", tc.domain, tc.typ),
			"site", "add", tc.domain, "--type", tc.typ,
		)
		if tc.typ == "static" {
			assertFilesIdentical(t, e.bashRoot, e.goRoot, filepath.Join("etc/nginx/conf.d", tc.domain+".conf"))
		} else {
			assertVhostMatchesBashWithIsolatedPool(t, e.bashRoot, e.goRoot, tc.domain)
		}
	}
	assertFilesIdentical(t, e.bashRoot, e.goRoot, "etc/nginx/conf.d/snippets/meow-php.conf")
}

func TestParityPHPSet(t *testing.T) {
	e := newParityEnv(t)
	// Seed a pre-snippet PHP vhost in both roots to verify upgrade parity.
	preSnippet := "# meow-lemp: type=php php=8.3\nserver {\n    server_name old.example.com;\n    error_log /x;\n    client_max_body_size 64m;\n    location ~ \\.php$ {\n        fastcgi_read_timeout 60s;\n    }\n}\n"
	for _, root := range []string{e.bashRoot, e.goRoot} {
		must(t, os.WriteFile(filepath.Join(root, "etc/nginx/conf.d/old.example.com.conf"), []byte(preSnippet), 0o644))
	}

	e.runBoth(
		"phpcfg_cmd set post_max_size=128M max_execution_time=120",
		"php", "set", "post_max_size=128M", "max_execution_time=120",
	)

	assertFilesIdentical(t, e.bashRoot, e.goRoot, "etc/php/8.3/fpm/conf.d/99-meow-user.ini")
	assertFilesIdentical(t, e.bashRoot, e.goRoot, "etc/nginx/conf.d/snippets/meow-php.conf")
	assertFilesIdentical(t, e.bashRoot, e.goRoot, "etc/nginx/conf.d/old.example.com.conf")
}

func TestParityPMAAttach(t *testing.T) {
	e := newParityEnv(t)
	e.runBoth("site_add pma.example.com --type php", "site", "add", "pma.example.com", "--type", "php")
	e.runBoth("pma_attach pma.example.com", "pma", "attach", "pma.example.com")

	assertVhostMatchesBashWithIsolatedPool(t, e.bashRoot, e.goRoot, "pma.example.com")
	assertFilesIdentical(t, e.bashRoot, e.goRoot, "etc/nginx/conf.d/snippets/pma.conf")
}

func TestParitySiteFix(t *testing.T) {
	e := newParityEnv(t)
	e.runBoth("site_add fix.example.com --type laravel", "site", "add", "fix.example.com", "--type", "laravel")

	// Clear recorded commands before running site fix.
	cmdLog := filepath.Join(e.bashRoot, "cmd.log")
	must(t, os.WriteFile(cmdLog, nil, 0o644))
	e.runner = sys.NewFake()

	bCode, bOut, bErr := e.runBash("site_fix fix.example.com")
	gCode, gOut, gErr := e.runGo("site", "fix", "fix.example.com")
	if bCode != gCode {
		t.Fatalf("exit code mismatch: bash=%d (%s %s), go=%d (%s %s)", bCode, bOut, bErr, gCode, gOut, gErr)
	}
	if bCode != 0 {
		t.Fatalf("site fix failed: bash=%d go=%d", bCode, gCode)
	}

	bLogBytes, err := os.ReadFile(cmdLog)
	must(t, err)
	var bCmds []string
	for _, line := range strings.Split(strings.TrimSpace(string(bLogBytes)), "\n") {
		if line != "" {
			bCmds = append(bCmds, normalizeRoot(line, e.bashRoot))
		}
	}

	var gCmds []string
	for _, line := range e.runner.Lines() {
		if strings.HasPrefix(line, "chown ") || strings.HasPrefix(line, "find ") || strings.HasPrefix(line, "chmod ") {
			gCmds = append(gCmds, normalizeRoot(line, e.goRoot))
		}
	}

	if strings.Join(bCmds, "\n") != strings.Join(gCmds, "\n") {
		t.Fatalf("permission/ownership commands differ:\n--- bash ---\n%s\n--- go ---\n%s",
			strings.Join(bCmds, "\n"), strings.Join(gCmds, "\n"))
	}
}

func TestParityTuneShow(t *testing.T) {
	e := newParityEnv(t)
	e.env["MEOW_RAM_MB"] = "4096"
	e.env["MEOW_CPUS"] = "2"
	e.env["MEOW_ROLE"] = "shared"
	e.env["MEOW_AVG_MB"] = "64"
	e.env["MEOW_SHOW_ONLY"] = "1"

	bOut, gOut := e.runBoth("tune_choose; tune_all", "tune", "--show")

	// Strip any non-report prompt lines (e.g. "? What will this server mainly do? shared")
	// and compare the 4-line sizing report verbatim.
	reportLines := func(s string) string {
		var out []string
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(line, "  ") && !strings.HasPrefix(line, "  ?") {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}
	bReport := reportLines(bOut)
	gReport := reportLines(gOut)
	if bReport == "" || bReport != gReport {
		t.Fatalf("tune --show report differs:\n--- bash ---\n%s\n--- go ---\n%s", bReport, gReport)
	}

	// Verify the key computed parameters are present and identical in both outputs:
	// innodb_buffer_pool_size ("buffer pool N MB"), pm.max_children ("max_children N"),
	// and worker_connections / worker_processes ("worker_connections N").
	for _, reStr := range []string{
		`buffer pool (\d+) MB`,
		`max_children (\d+)`,
		`worker_connections (\d+)`,
	} {
		re := regexp.MustCompile(reStr)
		bm := re.FindStringSubmatch(bOut)
		gm := re.FindStringSubmatch(gOut)
		if len(bm) < 2 || len(gm) < 2 || bm[1] != gm[1] {
			t.Fatalf("computed parameter %q mismatch: bash=%v go=%v", reStr, bm, gm)
		}
	}
}

func TestParityDryRun(t *testing.T) {
	e := newParityEnv(t)

	// 1) MEOW_DRY_RUN=1 site add writes nothing in either root.
	e.env["MEOW_DRY_RUN"] = "1"
	e.runBoth("site_add dry.example.com", "site", "add", "dry.example.com")
	for _, root := range []string{e.bashRoot, e.goRoot} {
		for _, p := range []string{
			"etc/nginx/conf.d/dry.example.com.conf",
			"var/www/dry.example.com",
		} {
			if _, err := os.Stat(filepath.Join(root, p)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("dry-run site add wrote %s under %s", p, root)
			}
		}
	}

	// 2) Create a real site, then MEOW_DRY_RUN=1 site remove must not remove it.
	delete(e.env, "MEOW_DRY_RUN")
	e.runBoth("site_add keep.example.com", "site", "add", "keep.example.com")

	e.env["MEOW_DRY_RUN"] = "1"
	e.runBoth("site_remove keep.example.com", "site", "remove", "keep.example.com")
	for _, root := range []string{e.bashRoot, e.goRoot} {
		if _, err := os.Stat(filepath.Join(root, "etc/nginx/conf.d/keep.example.com.conf")); err != nil {
			t.Fatalf("dry-run site remove deleted vhost under %s: %v", root, err)
		}
	}
}
