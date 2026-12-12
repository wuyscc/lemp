package cli

import (
	"encoding/json"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"meow/internal/core/isolation"
	"meow/internal/core/stack/db"
)

// setupSiteWithDatabase registers a.example.com, created by the CLI, with
// saved credentials and ledger entries for shop_db/shop_user.
func setupSiteWithDatabase(t *testing.T) (string, *fakeRunner) {
	t.Helper()
	root, r := setupIsolationRoot(t)
	e := isolation.Entry{Domain: "a.example.com", ID: "00112233", User: "s_a_example_com", UID: 2001, GID: 2001, State: isolation.StateActive}
	if err := isolation.RegistryAt(root).Put(e); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(db.Provisioned{Name: "shop_db", User: "shop_user", Pass: "S3cret-Pa55word!"})
	// A CLI site's credentials are saved under its registry entry ID.
	if err := openCredsStore(root).SetPrivate(db.SiteCredentialKey(e.Domain, e.ID), string(raw)); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveOwned(filepath.Join(root, db.OwnedFile), db.Owned{DBs: []string{"shop_db"}, Users: []string{"shop_user@localhost"}}); err != nil {
		t.Fatal(err)
	}
	return root, r
}

func sqlScripts(r *fakeRunner) []string {
	var out []string
	for _, c := range r.calls {
		if c.Stdin != nil {
			b, _ := io.ReadAll(c.Stdin)
			out = append(out, string(b))
		}
	}
	return out
}

func TestSiteRemoveDeleteDBDropsTheSiteDatabase(t *testing.T) {
	root, r := setupSiteWithDatabase(t)
	h := testHost(root, map[string]string{"MEOW_REMOVE": "yes"}, false, r)
	code, out, errs := runWith(h, "site", "remove", "a.example.com", "--delete-db")
	if code != 0 || !strings.Contains(out, "and drop its database?") || !strings.Contains(out, "Dropped database shop_db and user shop_user") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	scripts := sqlScripts(r)
	if !slices.Contains(scripts, "DROP DATABASE IF EXISTS `shop_db`;\n") || !slices.Contains(scripts, "DROP USER IF EXISTS 'shop_user'@'localhost';\n") {
		t.Errorf("scripts = %q", scripts)
	}
	if _, ok, _ := db.ReadSiteCredentials(openCredsStore(root), "a.example.com", "00112233"); ok {
		t.Error("credentials kept")
	}
}

func TestSiteRemoveKeepsTheDatabaseWithoutDeleteDB(t *testing.T) {
	root, r := setupSiteWithDatabase(t)
	h := testHost(root, map[string]string{"MEOW_REMOVE": "yes"}, false, r)
	if code, out, errs := runWith(h, "site", "remove", "a.example.com"); code != 0 || strings.Contains(out, "Dropped") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	for _, s := range sqlScripts(r) {
		if strings.Contains(s, "DROP") {
			t.Errorf("ran %q", s)
		}
	}
	if _, ok, _ := isolation.RegistryAt(root).Get("a.example.com"); ok {
		t.Error("site not removed")
	}
}

func TestSiteRemoveDeleteDBFailureKeepsTheSiteRemoved(t *testing.T) {
	root, r := setupSiteWithDatabase(t)
	if err := db.SaveOwned(filepath.Join(root, db.OwnedFile), db.Owned{}); err != nil {
		t.Fatal(err)
	}
	h := testHost(root, map[string]string{"MEOW_REMOVE": "yes"}, false, r)
	code, out, errs := runWith(h, "site", "remove", "a.example.com", "--delete-db")
	if code == 0 || !strings.Contains(out+errs, "a.example.com is removed, but database shop_db or user shop_user may be only partly dropped") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	if _, ok, _ := isolation.RegistryAt(root).Get("a.example.com"); ok {
		t.Error("a failed drop undid the removal")
	}
}
