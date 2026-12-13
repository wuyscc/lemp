package dbsocket

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"meow/internal/core/hostdb"

	"modernc.org/sqlite"
)

// hostOnlyTables are tables the panel must never reach through the socket.
// Every table in the schema must be here or in panelTables; classifying a new
// table is a deliberate, reviewed choice.
var hostOnlyTables = map[string]bool{
	"isolated_sites":    true,
	"owned_resources":   true,
	"schema_migrations": true,
}

func TestEverySchemaTableIsClassified(t *testing.T) {
	ctx := context.Background()
	db, err := hostdb.Create(filepath.Join(t.TempDir(), "host.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := hostdb.MigratePanel(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		seen[name] = true
		inPanel, hostOnly := panelTables[name], hostOnlyTables[name]
		switch {
		case inPanel && hostOnly:
			t.Errorf("table %q is in both panelTables and hostOnlyTables; keep it in exactly one", name)
		case !inPanel && !hostOnly:
			t.Errorf("table %q is not classified: add it to panelTables in server.go (panel may access it) or to hostOnlyTables in this test (host only)", name)
		}
		if hostOnly {
			// schema "" is the table-level read SQLite reports without a
			// schema (COUNT(*)), which the authorizer also admits for panel tables.
			for _, schema := range []string{"main", ""} {
				for _, action := range []sqlite.AuthorizerActionCode{sqlite.AuthRead, sqlite.AuthInsert, sqlite.AuthUpdate, sqlite.AuthDelete} {
					if got := authorize(true, action, name, "", schema, ""); got != sqlite.AuthorizerDeny {
						t.Errorf("authorizer allowed action %d on host-only table %q with schema %q", action, name, schema)
					}
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	var stale []string
	for name := range hostOnlyTables {
		if !seen[name] {
			stale = append(stale, name)
		}
	}
	for name := range panelTables {
		if !seen[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Errorf("classified tables missing from the schema (renamed or dropped?): %s", strings.Join(stale, ", "))
	}
}
