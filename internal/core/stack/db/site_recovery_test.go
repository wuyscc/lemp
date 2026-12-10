package db

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"meow/internal/core/sys"
)

func TestSiteDatabaseCreateWithLostReply(t *testing.T) {
	for _, tc := range []struct {
		name    string
		applied bool
	}{
		{"server never created the schema", false},
		{"server created the schema", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newFix(t, false)
			s := x.server("mysql")
			var commands []string
			s.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
				query, err := io.ReadAll(cmd.Stdin)
				if err != nil {
					t.Fatal(err)
				}
				commands = append(commands, strings.Fields(string(query))[0])
				switch {
				case len(commands) == 1:
					return sys.Result{}, io.ErrUnexpectedEOF
				case len(commands) == 2 && tc.applied:
					return sys.Result{Stderr: []byte("ERROR 1007 (HY000): database exists")}, errors.New("duplicate")
				default:
					return sys.Result{}, nil
				}
			})
			ctx := context.Background()
			const domain = "app.example.com"
			opts := SiteOptions{Creation: "first-creation"}
			if _, err := s.Provision(ctx, domain, opts); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("expected a lost reply: %v", err)
			}
			if _, ok, err := ReadSiteCredentials(x.creds, domain, opts.Creation); err != nil || ok {
				t.Fatal("published an incomplete allocation")
			}
			got, err := s.Provision(ctx, domain, opts)
			if tc.applied {
				var field *SiteFieldFailure
				if !errors.As(err, &field) || field.Field != "db_name" || got != (Provisioned{}) ||
					!strings.Contains(err.Error(), "could not confirm ownership") {
					t.Fatalf("expected an unconfirmed database error, got %v", err)
				}
				if !reflect.DeepEqual(commands, []string{"CREATE", "CREATE"}) {
					t.Fatalf("mutated an unconfirmed database: %v", commands)
				}
			} else if err != nil || got.Name != siteDBName(domain, 0) {
				t.Fatalf("did not recover its original candidate: %v", err)
			}
		})
	}
}

func TestSiteDatabaseDoesNotReplayUnconfirmedGrant(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mysql")
	var commands []string
	s.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		query, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		command := strings.Fields(string(query))[0]
		commands = append(commands, command)
		if command == "SELECT" {
			return sys.Result{Stdout: []byte("1\n")}, nil
		}
		if command == "GRANT" {
			return sys.Result{}, io.ErrUnexpectedEOF
		}
		return sys.Result{}, nil
	})
	ctx := context.Background()
	const domain = "app.example.com"
	opts := SiteOptions{Creation: "first-creation"}
	if _, err := s.Provision(ctx, domain, opts); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected a lost grant reply: %v", err)
	}
	var field *SiteFieldFailure
	if _, err := s.Provision(ctx, domain, opts); !errors.As(err, &field) ||
		field.Field != "db_name" || !strings.Contains(err.Error(), "could not confirm ownership") {
		t.Fatalf("expected an uncertain database error: %v", err)
	}
	want := []string{"CREATE", "CREATE", "GRANT", "SELECT", "SELECT"}
	if !reflect.DeepEqual(commands, want) {
		t.Fatalf("replayed a mutation against names with unconfirmed ownership: %v", commands)
	}
}

func TestSiteDatabasePublishesAfterLedgerWriteWithLostReply(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mysql")
	ledger, err := NewLedger(filepath.Join(t.TempDir(), "owned.db"))
	if err != nil {
		t.Fatal(err)
	}
	ledgerFault := &siteDBLedgerFault{Ownership: ledger}
	s.Ledger = ledgerFault
	var commands []string
	s.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		query, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		command := strings.Fields(string(query))[0]
		commands = append(commands, command)
		if command == "SELECT" {
			return sys.Result{Stdout: []byte("1\n")}, nil
		}
		return sys.Result{}, nil
	})
	ctx := context.Background()
	const domain = "app.example.com"
	opts := SiteOptions{Creation: "first-creation"}
	if _, err := s.Provision(ctx, domain, opts); KindOf(err) != KindOwnedWrite {
		t.Fatalf("expected a ledger error: %v", err)
	}
	p, err := s.Provision(ctx, domain, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := ledger.Owns(p.Name, p.User, "localhost"); err != nil {
		t.Fatal(err)
	}
	want := []string{"CREATE", "CREATE", "GRANT", "SELECT", "SELECT"}
	if !reflect.DeepEqual(commands, want) || ledgerFault.writes != 1 {
		t.Fatalf("replayed a completed operation: %v, ledger writes = %d", commands, ledgerFault.writes)
	}
	if _, ok, err := readSiteDBRecord(x.creds, pendingSiteDBKey(domain)); err != nil || ok {
		t.Fatal("a completed allocation retained its pending record")
	}
}

type siteDBLedgerFault struct {
	Ownership
	writes int
}

func (l *siteDBLedgerFault) Update(change func(*Owned)) error {
	l.writes++
	if err := l.Ownership.Update(change); err != nil {
		return err
	}
	return io.ErrUnexpectedEOF
}

func TestSiteDatabaseNewCreationDoesNotAdoptUnfinishedPair(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mysql")
	var commands []string
	s.Runner = sys.RunnerFunc(func(_ context.Context, cmd sys.Cmd) (sys.Result, error) {
		query, err := io.ReadAll(cmd.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		commands = append(commands, strings.Fields(string(query))[0])
		switch len(commands) {
		case 2:
			return sys.Result{}, io.ErrUnexpectedEOF
		case 3, 4:
			return sys.Result{Stdout: []byte("1\n")}, nil
		default:
			return sys.Result{}, nil
		}
	})
	ctx := context.Background()
	const domain = "app.example.com"
	if _, err := s.Provision(ctx, domain, SiteOptions{Creation: "first-creation"}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("expected a lost login reply: %v", err)
	}
	var field *SiteFieldFailure
	if _, err := s.Provision(ctx, domain, SiteOptions{Creation: "second-creation"}); !errors.As(err, &field) ||
		field.Field != "db_name" || !strings.Contains(err.Error(), "earlier site creation") {
		t.Fatalf("expected a prior creation conflict: %v", err)
	}
	if !reflect.DeepEqual(commands, []string{"CREATE", "CREATE", "SELECT", "SELECT"}) {
		t.Fatalf("a distinct creation mutated the previous attempt: %v", commands)
	}
}

func TestSiteDatabaseReadsCompletedLegacyRecord(t *testing.T) {
	x := newFix(t, false)
	s := x.server("mysql")
	const domain = "app.example.com"
	opts := SiteOptions{Creation: "old-creation"}
	raw := `{"name":"old_site_db","user":"old_site_user","password":"old-test-password"}`
	if err := x.creds.SetPrivate(SiteCredentialKey(domain, opts.Creation), raw); err != nil {
		t.Fatal(err)
	}
	p, err := s.Provision(context.Background(), domain, opts)
	if err != nil || p.Name != "old_site_db" || p.User != "old_site_user" || len(x.f.Calls()) != 0 {
		t.Fatalf("legacy credentials did not resume without SQL: %v", err)
	}
}
