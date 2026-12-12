package helper

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/secrets"
	"meow/internal/core/stack/db"
	"meow/internal/core/state"
	"meow/internal/panel/helper/rpc"
)

const dropKey = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// newDropFixture is an isolated site a.example.com created by the panel with
// creation key dropKey, a database server, and saved credentials for
// shop_db/shop_user. owned lists what the ledger holds.
func newDropFixture(t *testing.T, owned db.Owned) (*isoFixture, *secrets.Store, string) {
	t.Helper()
	f := newIsoFixture(t, true)
	base := t.TempDir()
	store := &secrets.Store{Path: filepath.Join(base, "credentials.enc"), Sealer: &secrets.Sealer{Path: filepath.Join(base, "credentials.key")}}
	ownedFile := filepath.Join(base, "state.db")
	if err := db.SaveOwned(ownedFile, owned); err != nil {
		t.Fatal(err)
	}
	ledger, err := db.NewLedger(ownedFile)
	if err != nil {
		t.Fatal(err)
	}
	f.s.cfg.DB = state.DB{Engine: "mariadb", Socket: "/run/mysqld/mysqld.sock", Client: "mariadb"}
	f.s.cfg.CredsStore = store
	f.s.ledger = ledger
	r := do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com", CreationKey: dropKey})
	info := decode[rpc.SiteInfo](t, r)
	raw, _ := json.Marshal(db.Provisioned{Name: "shop_db", User: "shop_user", Pass: "S3cret-Pa55word!"})
	if err := store.SetPrivate(db.SiteCredentialKey("a.example.com", dropKey), string(raw)); err != nil {
		t.Fatal(err)
	}
	return f, store, info.HostID
}

func (f *isoFixture) dbScripts() []string {
	var out []string
	for i, c := range f.runner.calls {
		if c[0] == "mariadb" {
			out = append(out, f.runner.stdin[i])
		}
	}
	return out
}

func TestSiteRemoveDropsTheSiteDatabaseAfterRetiring(t *testing.T) {
	f, store, hostID := newDropFixture(t, db.Owned{DBs: []string{"shop_db"}, Users: []string{"shop_user@localhost"}})
	linked := decode[*rpc.SiteDatabaseRef](t, do(f.s, rpc.ActionSiteLinkedDatabase, rpc.DomainArgs{Domain: "a.example.com"}))
	if linked == nil || *linked != (rpc.SiteDatabaseRef{Name: "shop_db", User: "shop_user"}) {
		t.Fatalf("linked database = %+v", linked)
	}

	res := decode[rpc.SiteRemoveResult](t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{
		Domain: "a.example.com", HostID: hostID, DeleteDatabase: true,
	}))
	if res.Database == nil || *res.Database != *linked || res.DatabaseWarning != "" {
		t.Fatalf("result = %+v", res)
	}
	if _, ok, _ := isolation.RegistryAt(f.root).Get("a.example.com"); ok {
		t.Error("site still registered")
	}
	scripts := f.dbScripts()
	if !slices.Contains(scripts, "DROP DATABASE IF EXISTS `shop_db`;\n") || !slices.Contains(scripts, "DROP USER IF EXISTS 'shop_user'@'localhost';\n") {
		t.Errorf("db scripts = %q", scripts)
	}
	if _, ok, _ := db.ReadSiteCredentials(store, "a.example.com", dropKey); ok {
		t.Error("credentials kept after the drop")
	}
	if owned, _ := f.s.ledger.Snapshot(); len(owned.DBs)+len(owned.Users) != 0 {
		t.Errorf("ledger still owns %+v", owned)
	}
}

func TestSiteRemoveWithoutTheOptionKeepsTheDatabase(t *testing.T) {
	f, store, hostID := newDropFixture(t, db.Owned{DBs: []string{"shop_db"}, Users: []string{"shop_user@localhost"}})
	res := decode[rpc.SiteRemoveResult](t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{Domain: "a.example.com", HostID: hostID}))
	if res != (rpc.SiteRemoveResult{}) || len(f.dbScripts()) != 0 {
		t.Fatalf("result = %+v, scripts %q", res, f.dbScripts())
	}
	if _, ok, _ := db.ReadSiteCredentials(store, "a.example.com", dropKey); !ok {
		t.Error("credentials forgotten")
	}
}

func TestSiteRemoveRefusesToDropADatabaseMeowDoesNotOwn(t *testing.T) {
	f, _, hostID := newDropFixture(t, db.Owned{Users: []string{"shop_user@localhost"}})
	if linked := decode[*rpc.SiteDatabaseRef](t, do(f.s, rpc.ActionSiteLinkedDatabase, rpc.DomainArgs{Domain: "a.example.com"})); linked != nil {
		t.Errorf("linked database not owned = %+v", linked)
	}
	res := decode[rpc.SiteRemoveResult](t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{
		Domain: "a.example.com", HostID: hostID, DeleteDatabase: true,
	}))
	want := "Database shop_db or user shop_user may be only partly dropped: object not managed by the panel. The Databases page may list a database that no longer exists until you select Refresh."
	if res.Database != nil || res.DatabaseWarning != want {
		t.Fatalf("result = %+v", res)
	}
	if _, ok, _ := isolation.RegistryAt(f.root).Get("a.example.com"); ok {
		t.Error("a refused drop undid the site removal")
	}
	if scripts := f.dbScripts(); len(scripts) != 0 {
		t.Errorf("ran db scripts: %q", scripts)
	}
}

func TestSiteRemoveReportsAFailedDropAsAWarning(t *testing.T) {
	f, store, hostID := newDropFixture(t, db.Owned{DBs: []string{"shop_db"}, Users: []string{"shop_user@localhost"}})
	f.runner.on = func(c call) ([]byte, error, bool) {
		if c[0] == "mariadb" {
			return []byte("ERROR 1045 (28000) at line 1: denied"), errors.New("exit status 1"), true
		}
		return nil, nil, false
	}
	res := decode[rpc.SiteRemoveResult](t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{
		Domain: "a.example.com", HostID: hostID, DeleteDatabase: true,
	}))
	if res.Database != nil || !strings.HasPrefix(res.DatabaseWarning, "Database shop_db or user shop_user may be only partly dropped: ") {
		t.Fatalf("result = %+v", res)
	}
	if _, ok, _ := isolation.RegistryAt(f.root).Get("a.example.com"); ok {
		t.Error("a failed drop undid the site removal")
	}
	if _, ok, _ := db.ReadSiteCredentials(store, "a.example.com", dropKey); !ok {
		t.Error("credentials forgotten after a failed drop")
	}
}

func TestSiteRemoveDatabaseNeedsASiteIdentity(t *testing.T) {
	f, _, _ := newDropFixture(t, db.Owned{})
	wantCode(t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{Domain: "a.example.com", User: "x", DeleteDatabase: true}), rpc.CodeInvalidArgs)
	wantCode(t, do(f.s, rpc.ActionSiteRemove, rpc.SiteRemoveArgs{Domain: "a.example.com", CreationKey: dropKey, DeleteDatabase: true}), rpc.CodeInvalidArgs)
	if _, ok, _ := isolation.RegistryAt(f.root).Get("a.example.com"); !ok {
		t.Error("a refused request removed the site")
	}
}

func TestSiteLinkedDatabaseIsNullWithoutOne(t *testing.T) {
	f := newIsoFixture(t, true)
	wantCode(t, do(f.s, rpc.ActionSiteCreate, rpc.SiteCreateArgs{Domain: "a.example.com"}), "")
	// No database server configured.
	if r := do(f.s, rpc.ActionSiteLinkedDatabase, rpc.DomainArgs{Domain: "a.example.com"}); string(r.Data) != "null" {
		t.Errorf("no database server: %s %+v", r.Data, r.Error)
	}
	g, _, _ := newDropFixture(t, db.Owned{DBs: []string{"shop_db"}})
	if r := do(g.s, rpc.ActionSiteLinkedDatabase, rpc.DomainArgs{Domain: "unknown.example.com"}); string(r.Data) != "null" {
		t.Errorf("unknown site: %s %+v", r.Data, r.Error)
	}
}
