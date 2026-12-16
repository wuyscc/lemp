package db

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"meow/internal/core/hostlock"
	"meow/internal/core/sys"
)

// saveSiteCredentials stores a completed site database record for creation.
func saveSiteCredentials(t *testing.T, s Server, domain, creation string, p Provisioned) {
	t.Helper()
	raw, err := json.Marshal(siteDBRecord{Provisioned: p, Creation: creation})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Creds.SetPrivate(SiteCredentialKey(domain, creation), string(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestDropSiteDropsTheOwnedPairAndForgetsIt(t *testing.T) {
	ctx := context.Background()
	x := newFix(t, false)
	s, path := mgmt(t, x, "mariadb")
	saveSiteCredentials(t, s, "shop.example.com", "c1", Provisioned{Name: "shop_db", User: "app", Pass: testPass})
	// Another managed account and an unmanaged one hold privileges on the
	// database; only the managed one is revoked.
	listing := "G\t'app'@'127.0.0.1'\tshop\\\\_db\tSELECT\nG\t'wp'@'localhost'\tshop\\\\_db\tSELECT\nG\t'app'@'localhost'\tshop\\\\_db\tSELECT\n"
	s.Runner = sys.RunnerFunc(func(ctx context.Context, c sys.Cmd) (sys.Result, error) {
		res, err := x.f.Run(ctx, c)
		if ins := x.f.Stdins(); string(ins[len(ins)-1]) == listSQL {
			return sys.Result{Stdout: []byte(listing)}, nil
		}
		return res, err
	})

	p, ok, err := s.DropSite(ctx, "shop.example.com", "c1")
	if err != nil || !ok || p != (Provisioned{Name: "shop_db", User: "app"}) {
		t.Fatalf("DropSite = %+v, %v, %v", p, ok, err)
	}
	var got []string
	for _, in := range x.f.Stdins() {
		got = append(got, string(in))
	}
	want := []string{
		listSQL,
		"REVOKE ALL PRIVILEGES ON `shop\\_db`.* FROM 'app'@'127.0.0.1';\n",
		"REVOKE GRANT OPTION ON `shop\\_db`.* FROM 'app'@'127.0.0.1';\n",
		"DROP DATABASE IF EXISTS `shop_db`;\n",
		"DROP USER IF EXISTS 'app'@'localhost';\n",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stdin\n got %q\nwant %q", got, want)
	}
	owned, err := LoadOwned(path)
	if err != nil {
		t.Fatal(err)
	}
	if owned.owns("shop_db", "", "") == nil || owned.owns("", "app", "localhost") == nil {
		t.Errorf("ledger still owns the pair: %+v", owned)
	}
	if _, found, err := ReadSiteCredentials(s.Creds, "shop.example.com", "c1"); found || err != nil {
		t.Errorf("credentials kept: %v %v", found, err)
	}
}

func TestDropSiteWithoutADatabaseChangesNothing(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	saveSiteCredentials(t, s, "shop.example.com", "other", Provisioned{Name: "shop_db", User: "app", Pass: testPass})
	if _, ok, err := s.DropSite(context.Background(), "shop.example.com", "c1"); ok || err != nil {
		t.Fatalf("DropSite = %v, %v", ok, err)
	}
	if n := len(x.f.Calls()); n != 0 {
		t.Errorf("ran %d client calls", n)
	}
}

func TestDropSiteRefusesAPairMeowDoesNotOwn(t *testing.T) {
	for _, p := range []Provisioned{
		{Name: "wordpress", User: "app", Pass: testPass}, // database not owned
		{Name: "shop_db", User: "wp", Pass: testPass},    // account not owned
	} {
		x := newFix(t, false)
		s, path := mgmt(t, x, "mariadb")
		saveSiteCredentials(t, s, "shop.example.com", "c1", p)
		got, ok, err := s.DropSite(context.Background(), "shop.example.com", "c1")
		if !ok || !errors.Is(err, ErrNotManaged) || got.Name != p.Name || got.Pass != "" {
			t.Fatalf("%+v: DropSite = %+v, %v, %v", p, got, ok, err)
		}
		if n := len(x.f.Calls()); n != 0 {
			t.Errorf("%+v: ran %d client calls before refusing", p, n)
		}
		if owned, _ := LoadOwned(path); owned.owns("shop_db", "app", "localhost") != nil {
			t.Errorf("%+v: ledger changed: %+v", p, owned)
		}
		if _, found, _ := ReadSiteCredentials(s.Creds, "shop.example.com", "c1"); !found {
			t.Errorf("%+v: credentials forgotten", p)
		}
	}
}

func TestDropSiteKeepsCredentialsWhenADropFails(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	saveSiteCredentials(t, s, "shop.example.com", "c1", Provisioned{Name: "shop_db", User: "app", Pass: testPass})
	sqlFail(x.f, "1045")
	_, ok, err := s.DropSite(context.Background(), "shop.example.com", "c1")
	var ce *ClientError
	if !ok || !errors.As(err, &ce) {
		t.Fatalf("DropSite = %v, %v", ok, err)
	}
	if r, found, err := readSiteDBRecord(s.Creds, SiteCredentialKey("shop.example.com", "c1")); err != nil || !found || r.Phase != droppingSiteDB {
		t.Error("cleanup checkpoint missing after a failed drop")
	}
}

func TestDropSiteResumesAfterSchemaDrop(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	const domain, creation = "shop.example.com", "c1"
	saveSiteCredentials(t, s, domain, creation, Provisioned{Name: "shop_db", User: "app", Pass: testPass})
	var databaseDrops, accountDrops int
	s.Runner = sys.RunnerFunc(func(_ context.Context, c sys.Cmd) (sys.Result, error) {
		data, err := io.ReadAll(c.Stdin)
		if err != nil {
			t.Fatal(err)
		}
		switch sql := string(data); {
		case strings.HasPrefix(sql, "DROP DATABASE"):
			databaseDrops++
		case strings.HasPrefix(sql, "DROP USER"):
			accountDrops++
			if accountDrops == 1 {
				return sys.Result{}, errors.New("database connection lost")
			}
		case strings.Contains(sql, "COUNT(*) FROM information_schema.SCHEMATA"):
			return sys.Result{Stdout: []byte("0")}, nil
		case strings.Contains(sql, "COUNT(*) FROM mysql.user"):
			return sys.Result{Stdout: []byte("1")}, nil
		}
		return sys.Result{}, nil
	})
	if _, _, err := s.DropSite(t.Context(), domain, creation); err == nil {
		t.Fatal("expected interrupted cleanup")
	}
	if _, _, err := s.DropSite(t.Context(), domain, creation); err != nil {
		t.Fatal(err)
	}
	if databaseDrops != 1 || accountDrops != 2 {
		t.Fatalf("schema drops = %d, account drops = %d", databaseDrops, accountDrops)
	}
}

func TestDropSiteWaitsForTheSiteCredentialsLock(t *testing.T) {
	x := newFix(t, false)
	s, _ := mgmt(t, x, "mariadb")
	saveSiteCredentials(t, s, "shop.example.com", "c1", Provisioned{Name: "shop_db", User: "app", Pass: testPass})
	_, unlock, err := LockSiteCredentials(context.Background(), s.Creds.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	s.CredsWait = 100 * time.Millisecond
	_, _, err = s.DropSite(context.Background(), "shop.example.com", "c1")
	if _, busy := errors.AsType[*hostlock.BusyError](err); !busy {
		t.Fatalf("DropSite under a held lock = %v", err)
	}
	if n := len(x.f.Calls()); n != 0 {
		t.Errorf("ran %d client calls without the lock", n)
	}
}

func TestDropSiteDryRunOnlyPreviews(t *testing.T) {
	x := newFix(t, true)
	s, _ := mgmt(t, x, "mariadb")
	s.Ledger = NewDryLedger(s.Ledger.(*Ledger))
	live := Server{Creds: x.creds}
	saveSiteCredentials(t, live, "shop.example.com", "c1", Provisioned{Name: "shop_db", User: "app", Pass: testPass})
	if _, ok, err := s.DropSite(context.Background(), "shop.example.com", "c1"); !ok || err != nil {
		t.Fatalf("DropSite = %v, %v", ok, err)
	}
	if n := len(x.f.Calls()); n != 0 {
		t.Errorf("dry-run ran %d client calls", n)
	}
	if _, found, _ := ReadSiteCredentials(s.Creds, "shop.example.com", "c1"); !found {
		t.Error("dry-run forgot the credentials")
	}
}
