package server

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gofiber/fiber/v3"

	"meow/internal/panel/api"
	"meow/internal/panel/auth"
	"meow/internal/panel/store"
	"meow/internal/panel/txplan"
)

// newRecords is a siteRecords over a fresh store holding one site per domain;
// a domain in php gets that PHP version, the others are static.
func newRecords(t *testing.T, php map[string]string, domains ...string) (*siteRecords, map[string]int64) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := newSiteRecords(db)
	ids := map[string]int64{}
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, d := range domains {
		st := &Site{Domain: d, Status: "active", PHPVersion: php[d], MonitorPath: "/", Pool: defaultPool, Snippets: []SiteSnippet{}, HTTPPort: 80, HTTPSPort: 443}
		if ids[d], err = r.insert(ctx, tx, st); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return r, ids
}

// actors are the users every read is checked as: no filtering exists yet,
// so the panel itself (nil) and every role see the same records.
var actors = map[string]*auth.User{
	"panel":    nil,
	"admin":    {ID: 1, Role: auth.RoleAdmin},
	"operator": {ID: 2, Role: auth.RoleOperator},
	"viewer":   {ID: 3, Role: auth.RoleViewer},
}

func wantNotFound(t *testing.T, err error) {
	t.Helper()
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Status != fiber.StatusNotFound {
		t.Fatalf("err = %v, want 404", err)
	}
}

func TestSiteRecordsFind(t *testing.T) {
	r, ids := newRecords(t, nil, "a.example", "b.example")
	for name, u := range actors {
		st, err := r.find(u, "2")
		if err != nil || st.ID != ids["b.example"] || st.Domain != "b.example" {
			t.Fatalf("%s: find(2) = %+v, %v", name, st, err)
		}
		st, err = r.findDomain(context.Background(), u, "a.example")
		if err != nil || st.ID != ids["a.example"] {
			t.Fatalf("%s: findDomain = %+v, %v", name, st, err)
		}
		if st.DocRoot != "/meow/a.example/public_html" || st.Snippets == nil {
			t.Fatalf("%s: record not decoded: %+v", name, st)
		}
		_, err = r.find(u, "x")
		wantNotFound(t, err)
		_, err = r.find(u, "99")
		wantNotFound(t, err)
		_, err = r.findDomain(context.Background(), u, "c.example")
		wantNotFound(t, err)
	}
}

func TestSiteRecordsListAndSearch(t *testing.T) {
	r, _ := newRecords(t, map[string]string{"blog.example": "8.3"}, "shop.test", "blog.example", "api.example")
	domains := func(l []*Site) []string {
		out := []string{}
		for _, st := range l {
			out = append(out, st.Domain)
		}
		return out
	}
	for name, u := range actors {
		page, total, err := r.list(u, api.ListQuery{Page: 1, PerPage: 1, Q: "example", Sort: api.Sort{Field: "domain", Desc: true}})
		if err != nil || total != 2 || !reflect.DeepEqual(domains(page), []string{"blog.example"}) {
			t.Fatalf("%s: list = %v, %d, %v", name, domains(page), total, err)
		}
		static, total, err := r.list(u, api.ListQuery{Page: 1, PerPage: 10, Sort: api.Sort{Field: "domain"}, Filter: map[string]string{"php": "none"}})
		if err != nil || total != 2 || !reflect.DeepEqual(domains(static), []string{"api.example", "shop.test"}) {
			t.Fatalf("%s: static = %v, %d, %v", name, domains(static), total, err)
		}
		all, err := r.all(u)
		if err != nil || !reflect.DeepEqual(domains(all), []string{"shop.test", "blog.example", "api.example"}) {
			t.Fatalf("%s: all = %v, %v", name, domains(all), err)
		}
		hits, err := siteHits(r, u, "example", 5)
		want := []SearchResult{
			{Type: "site", ID: 3, Title: "api.example", Subtitle: "active · static", Href: "/sites/3"},
			{Type: "site", ID: 2, Title: "blog.example", Subtitle: "active · PHP 8.3", Href: "/sites/2"},
		}
		if err != nil || !reflect.DeepEqual(hits, want) {
			t.Fatalf("%s: siteHits = %+v, %v", name, hits, err)
		}
	}
	// A LIKE wildcard in the search is matched literally.
	if page, total, err := r.list(nil, api.ListQuery{Page: 1, PerPage: 10, Q: "_", Sort: api.Sort{Field: "domain"}}); err != nil || total != 0 || len(page) != 0 {
		t.Fatalf("list(_) = %v, %d, %v", domains(page), total, err)
	}
}

// A change under the panel site mutex that fails undoes its record write through
// the step plan, and the lock is held for exactly the change.
func TestSiteRecordsMutateRollback(t *testing.T) {
	r, ids := newRecords(t, nil, "a.example")
	id := ids["a.example"]
	boom := errors.New("boom")
	err := r.mutate(func(ctx context.Context) error {
		if r.mu.TryLock() {
			t.Error("the panel site mutex is not held during the change")
		}
		prev, err := r.find(nil, "1")
		if err != nil {
			return err
		}
		plan := txplan.NewPlan(ctx, func(err error) error { return err }, unfinishedNote)
		plan.Do("store snippets", func() error {
			return r.setSnippets(id, []SiteSnippet{{Name: "cache", Vars: map[string]string{}}})
		}, func(context.Context) error { return r.setSnippets(id, prev.Snippets) })
		plan.Do("check stored", func() error {
			st, err := r.find(nil, "1")
			if err != nil || len(st.Snippets) != 1 {
				t.Errorf("forward write not visible: %+v, %v", st, err)
			}
			return nil
		}, nil)
		plan.Call("serve", func(context.Context) error { return boom }, nil)
		return plan.Run()
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	st, err := r.find(nil, "1")
	if err != nil || len(st.Snippets) != 0 {
		t.Fatalf("after rollback = %+v, %v; want no snippets", st, err)
	}
	if !r.mu.TryLock() {
		t.Fatal("the panel site mutex is still held after the change")
	}
	r.mu.Unlock()
}

// update, setHostID and setPurgeID each write their own columns, and remove
// and taken join the caller's transaction.
func TestSiteRecordsWrites(t *testing.T) {
	r, ids := newRecords(t, nil, "a.example")
	ctx := context.Background()
	id := ids["a.example"]
	if err := r.setHostID(ctx, id, "host-1"); err != nil {
		t.Fatal(err)
	}
	st, _ := r.find(nil, "1")
	next := *st
	next.PHPVersion, next.SSL = "8.3", true
	if err := r.update(ctx, id, &next); err != nil {
		t.Fatal(err)
	}
	if err := r.setPurgeID(ctx, id, "host-1"); err != nil {
		t.Fatal(err)
	}
	st, _ = r.find(nil, "1")
	if st.PHPVersion != "8.3" || !st.SSL || st.hostID != "host-1" || st.purgeID != "host-1" {
		t.Fatalf("after writes = %+v", st)
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if taken, err := r.taken(ctx, tx, "a.example"); err != nil || !taken {
		t.Fatalf("taken = %v, %v", taken, err)
	}
	if removed, err := r.remove(ctx, tx, &Site{ID: id, Domain: "other.example"}); err != nil || removed {
		t.Fatalf("remove with another domain = %v, %v; want nothing removed", removed, err)
	}
	if removed, err := r.remove(ctx, tx, st); err != nil || !removed {
		t.Fatalf("remove = %v, %v", removed, err)
	}
	if taken, err := r.taken(ctx, tx, "a.example"); err != nil || taken {
		t.Fatalf("taken after remove = %v, %v", taken, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	_, err = r.find(nil, "1")
	wantNotFound(t, err)
}
