package server

import (
	"fmt"
	"testing"

	"meow/internal/panel/store"
)

func searchTitles(t *testing.T, se *siteEnv, q string) (int, []map[string]any) {
	t.Helper()
	code, out := se.req(t, "GET", "/api/v1/search?q="+q, nil)
	data, _ := out["data"].([]any)
	res := []map[string]any{}
	for _, d := range data {
		res = append(res, d.(map[string]any))
	}
	return code, res
}

func TestSearch(t *testing.T) {
	se := newSiteEnv(t)
	db, err := store.Open(se.dbPath) // seed the registry directly: no helper needed
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO sites (id, domain, status, pm, max_children, created_at, updated_at) VALUES (1, 'shop.example.com', 'active', 'dynamic', 5, 0, 0), (2, 'shopping.example.org', 'active', 'dynamic', 5, 0, 0)`,
		`INSERT INTO databases (name, charset, collation, created_at) VALUES ('shop_db', 'utf8mb4', 'utf8mb4_unicode_ci', 0)`,
		`INSERT INTO db_users (name, host, created_at, updated_at) VALUES ('shop_user', 'localhost', 0, 0)`,
		`INSERT INTO backup_jobs (site_id, schedule, keep_last, keep_days, databases, encrypted, secret, enabled, created_at, updated_at) VALUES (1, '0 3 * * *', 3, 0, '[]', 0, '', 1, 0, 0)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}

	code, res := searchTitles(t, se, "shop")
	if code != 200 || len(res) != 5 {
		t.Fatalf("%d %v", code, res)
	}
	types := map[string]int{}
	for _, r := range res {
		types[r["type"].(string)]++
	}
	if types["site"] != 2 || types["database"] != 1 || types["db_user"] != 1 || types["backup_job"] != 1 {
		t.Fatalf("%v", types)
	}
	if res[0]["type"] != "site" || res[0]["href"] != "/sites/"+fmt.Sprint(int(res[0]["id"].(float64))) {
		t.Fatalf("first hit: %v", res[0])
	}

	// LIKE wildcards are literal
	for _, q := range []string{"%25%25", "s_op"} {
		if code, res := searchTitles(t, se, q); code != 200 || len(res) != 0 {
			t.Fatalf("%s: %d %v", q, code, res)
		}
	}
}

func TestSearchCapsAndValidation(t *testing.T) {
	se := newSiteEnv(t)
	for i := 0; i < 7; i++ {
		se.req(t, "POST", "/api/v1/sites", mini("app"+string(rune(0x61+i))+".example.com"))
	}
	if code, res := searchTitles(t, se, "app"); code != 200 || len(res) != 5 {
		t.Fatalf("cap per group: %d %d", code, len(res))
	}
	for _, q := range []string{"", "a", "%20a%20", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		code, out := se.req(t, "GET", "/api/v1/search?q="+q, nil)
		if c, _, f := errOf(out); code != 422 || c != "validation_failed" || f["q"] == "" {
			t.Fatalf("%q: %d %v", q, code, out)
		}
	}
}

func TestSearchRequiresAuth(t *testing.T) {
	se := newSiteEnv(t)
	res, _ := do(t, se.app, "GET", "/api/v1/search?q=ab", "", "", true)
	if res.StatusCode != 401 {
		t.Fatal(res.StatusCode)
	}
}

func mini(domain string) map[string]any {
	return map[string]any{"domain": domain, "php_version": "8.3"}
}
