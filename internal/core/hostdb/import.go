package hostdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

func identifier(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// ImportPanel copies records into tables built from the trusted migration
// history, then brings the resulting database up to the current schema.
func ImportPanel(ctx context.Context, dst *sql.DB, srcPath string) error {
	src, err := Open(srcPath, true)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := Validate(ctx, src); err != nil {
		return err
	}
	names, err := migrationNames()
	if err != nil {
		return err
	}
	applied, err := stringsFrom(ctx, src, "SELECT name FROM schema_migrations ORDER BY name")
	if err != nil {
		return err
	}
	if len(applied) == 0 || len(applied) > len(names) || !slices.Equal(applied, names[:len(applied)]) {
		return errors.New("unsupported legacy panel migration history")
	}
	if err := migratePanel(ctx, dst, applied); err != nil {
		return err
	}
	tables, err := stringsFrom(ctx, dst, `SELECT name FROM sqlite_schema WHERE type='table' AND name NOT IN ('owned_resources','isolated_sites','schema_migrations','sqlite_sequence') ORDER BY name`)
	if err != nil {
		return err
	}
	counts, err := copyPanelTables(ctx, src, dst, tables)
	if err != nil {
		return err
	}
	if err := MigratePanel(ctx, dst); err != nil {
		return err
	}
	for table, count := range counts {
		if err := checkCount(ctx, dst, table, count); err != nil {
			return err
		}
	}
	return nil
}

type sqlReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func stringsFrom(ctx context.Context, db sqlReader, query string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var values []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, rows.Err()
}

func copyPanelTables(ctx context.Context, src, dst *sql.DB, tables []string) (map[string]int, error) {
	tx, err := dst.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "PRAGMA defer_foreign_keys=ON"); err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(tables))
	for _, table := range tables {
		columns, err := stringsFrom(ctx, tx, "SELECT name FROM pragma_table_info(?) ORDER BY cid", table)
		if err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+identifier(table)); err != nil {
			return nil, err
		}
		n, err := copyPanelRows(ctx, src, tx, table, columns)
		if err != nil {
			return nil, fmt.Errorf("import panel table %s: %w", table, err)
		}
		counts[table] = n
	}
	// Retain AUTOINCREMENT high water marks, including IDs of deleted rows.
	if _, ok := counts["databases"]; ok {
		var hasSequence int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE name='sqlite_sequence'").Scan(&hasSequence); err != nil {
			return nil, err
		}
		if hasSequence != 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM sqlite_sequence"); err != nil {
				return nil, err
			}
			if _, err := copyPanelRows(ctx, src, tx, "sqlite_sequence", []string{"name", "seq"}); err != nil {
				return nil, err
			}
		}
	}
	return counts, tx.Commit()
}

func copyPanelRows(ctx context.Context, src *sql.DB, dst *sql.Tx, table string, columns []string) (int, error) {
	var typ string
	if err := src.QueryRowContext(ctx, "SELECT type FROM pragma_table_list WHERE schema='main' AND name=?", table).Scan(&typ); err != nil {
		return 0, err
	}
	if typ != "table" {
		return 0, errors.New("legacy object is not an ordinary table")
	}
	quoted := make([]string, len(columns))
	for i, col := range columns {
		quoted[i] = "original." + identifier(col)
	}
	name := identifier(table)
	rows, err := src.QueryContext(ctx, "SELECT "+strings.Join(quoted, ",")+" FROM "+name+" AS original")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	for i, col := range columns {
		quoted[i] = identifier(col)
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(columns)), ",")
	statement, err := dst.PrepareContext(ctx, "INSERT INTO "+name+" ("+strings.Join(quoted, ",")+") VALUES ("+marks+")")
	if err != nil {
		return 0, err
	}
	defer statement.Close()
	values, targets := make([]any, len(columns)), make([]any, len(columns))
	for i := range values {
		targets[i] = &values[i]
	}
	count := 0
	for rows.Next() {
		if err := rows.Scan(targets...); err != nil {
			return 0, err
		}
		if _, err := statement.ExecContext(ctx, values...); err != nil {
			return 0, err
		}
		count++
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return count, checkCount(ctx, src, table, count)
}

func checkCount(ctx context.Context, db sqlReader, table string, expected int) error {
	var got int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+identifier(table)).Scan(&got); err != nil {
		return err
	}
	if got != expected {
		return fmt.Errorf("table %s has %d records, expected %d", table, got, expected)
	}
	return nil
}
