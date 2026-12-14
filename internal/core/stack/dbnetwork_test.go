package stack

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/core/sys"
	"meow/internal/core/ui"
)

type mysqlNetFake struct {
	*sys.Fake
}

func (m mysqlNetFake) Run(ctx context.Context, c sys.Cmd) (sys.Result, error) {
	if c.Name == "mysql" && c.Stdin != nil {
		b, _ := io.ReadAll(c.Stdin)
		c.Stdin = strings.NewReader(string(b))
		if strings.Contains(string(b), "PLUGINS") {
			return sys.Result{Stdout: []byte("NONE\n")}, nil
		}
	}
	return m.Fake.Run(ctx, c)
}

// netQuery is the db client run that reads the server's listening address.
const netQuery = "mariadb --batch --skip-column-names --default-character-set=utf8mb4"

func dbNetworkStack(t *testing.T, dry bool) (*Stack, *sys.Fake, string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte("ID=ubuntu\nVERSION_ID=\"24.04\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := sys.NewFake()
	f.On(netQuery, sys.Result{Stdout: []byte("127.0.0.1\t3306\t0\n")}, nil)
	u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: f, DryRun: dry})
	s := New(Options{Root: root, Runner: f, UI: u, DryRun: dry, State: state.Store{Root: root}})
	if _, err := s.EnsureDistro(); err != nil {
		t.Fatal(err)
	}
	s.DB = &db.Server{Engine: "mariadb", Service: "mariadb", Runner: f, UI: u}
	return s, f, filepath.Join(root, db.NetworkFile("debian", "mariadb"))
}

func TestInstallRestrictsANewDatabaseToLocalConnections(t *testing.T) {
	s, f, path := dbNetworkStack(t, false)
	if err := s.restrictDBNetwork(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.ReadNetwork(path); got != db.NetworkLocal {
		t.Fatalf("file = %v", got)
	}
	if !strings.Contains(strings.Join(f.Lines(), "\n"), "systemctl restart mariadb") {
		t.Fatalf("no restart: %v", f.Lines())
	}
}

func TestInstallKeepsAnExistingNetworkFile(t *testing.T) {
	s, f, path := dbNetworkStack(t, false)
	remote, _ := db.RenderNetwork("mariadb", true)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(remote), 0o644); err != nil {
		t.Fatal(err)
	}
	before := len(f.Lines())
	if err := s.restrictDBNetwork(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != remote {
		t.Fatalf("existing remote access setting changed:\n%s", b)
	}
	if len(f.Lines()) != before {
		t.Fatalf("ran %v", f.Lines()[before:])
	}
}

func TestInstallDryRunWritesNoNetworkFile(t *testing.T) {
	s, f, path := dbNetworkStack(t, true)
	before := len(f.Lines())
	if err := s.restrictDBNetwork(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("dry run wrote %s", path)
	}
	if len(f.Lines()) != before {
		t.Fatalf("ran %v", f.Lines()[before:])
	}
}

func TestInstallRestrictsNewMySQLToLocalConnections(t *testing.T) {
	for _, tc := range []struct {
		name, osRelease, family, service string
	}{
		{"debian", "ID=ubuntu\nVERSION_ID=\"24.04\"\n", "debian", "mysql"},
		{"rhel", "ID=rocky\nVERSION_ID=\"9.4\"\n", "rhel", "mysqld"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "etc/os-release"), []byte(tc.osRelease), 0o644); err != nil {
				t.Fatal(err)
			}
			f := sys.NewFake()
			const mysqlQuery = "mysql --batch --skip-column-names --default-character-set=utf8mb4"
			f.On(mysqlQuery, sys.Result{Stdout: []byte("127.0.0.1\t3306\t0\n")}, nil)
			r := mysqlNetFake{Fake: f}

			u := ui.New(ui.Options{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Runner: r})
			s := New(Options{Root: root, Runner: r, UI: u, State: state.Store{Root: root}})
			if _, err := s.EnsureDistro(); err != nil {
				t.Fatal(err)
			}
			s.DB = &db.Server{Engine: "mysql", Service: tc.service, Runner: r, UI: u}

			if err := s.restrictDBNetwork(context.Background(), false); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, db.NetworkFile(tc.family, "mysql"))
			if got, _ := db.ReadNetwork(path); got != db.NetworkLocal {
				t.Fatalf("file = %v", got)
			}
			b, _ := os.ReadFile(path)
			if !strings.Contains(string(b), "bind-address = 127.0.0.1") || !strings.Contains(string(b), "mysqlx = OFF") {
				t.Fatalf("unexpected MySQL network file:\n%s", string(b))
			}
			if !strings.Contains(strings.Join(f.Lines(), "\n"), "systemctl restart "+tc.service) {
				t.Fatalf("no restart: %v", f.Lines())
			}
		})
	}
}
