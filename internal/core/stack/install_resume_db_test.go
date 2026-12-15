package stack

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

func TestResumeInstallUsesPersistedDatabaseWithoutProvisioning(t *testing.T) {
	root := t.TempDir()
	store := state.Store{Root: root}
	for name, body := range map[string]string{
		"etc/os-release":                         "ID=ubuntu\nVERSION_ID=\"24.04\"\n",
		"etc/nginx/nginx.conf":                   "user nginx;\nworker_processes auto;\nevents { worker_connections 768; }\nhttp {}\n",
		"etc/mysql/mariadb.conf.d/50-server.cnf": "[mysqld]\n",
		"proc/meminfo":                           "MemTotal:        2097152 kB\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	plan := InstallPlan{DBEngine: "mariadb", DBVersion: "11.8", TuneRole: "shared"}
	record, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	env := state.EnvInput{
		Family: "debian", OSID: "ubuntu", OSVersion: "24.04",
		NginxDir: filepath.Join(root, "etc/nginx"), WebUser: "nginx",
		DBEngine: "mariadb", DBService: "mariadb",
	}
	if err := store.WriteInstallEnv(env, record); err != nil {
		t.Fatal(err)
	}
	runner := sys.NewFake()
	runner.On("nft -j list ruleset", sys.Result{Stdout: []byte(`{"nftables":[]}`)}, nil)
	runner.On("mariadb -N -e SELECT @@innodb_buffer_pool_size/1048576", sys.Result{Stdout: []byte("704.0000\n")}, nil)
	runner.On(netQuery, sys.Result{Stdout: []byte("127.0.0.1\t3306\t0\n")}, nil)
	stk := New(Options{
		Root: root, State: store, Runner: runner, NumCPU: func() int { return 2 },
		UI: ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: runner}),
	})
	result, err := stk.ResumeInstall(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stk.DB == nil || result.DBEngine != "mariadb" || result.DBVersion != "11.8" || result.DBService != "mariadb" {
		t.Fatalf("resume lost the database selection: %+v, DB=%+v", result, stk.DB)
	}
	for _, line := range runner.Lines() {
		if (strings.Contains(line, "apt-get -o DPkg::Lock::Timeout=300 install") && !strings.HasSuffix(line, " nftables") && !strings.HasSuffix(line, " fail2ban")) || strings.Contains(line, "ALTER USER") ||
			strings.Contains(line, "mysql_secure_installation") || strings.Contains(line, "mariadb-install-db") {
			t.Errorf("resuming tried to provision packages or database: %s", line)
		}
	}
}
