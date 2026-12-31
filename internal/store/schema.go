package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
)

// SchemaError is a database with tables, indexes, triggers or views that the migrations of its
// version do not make, or without ones they make.
type SchemaError struct {
	// Parts names them, "trigger x" each.
	Parts []string
}

const maxPartsNamed = 5

func (e *SchemaError) Error() string {
	named := e.Parts
	more := ""
	if len(named) > maxPartsNamed {
		named, more = named[:maxPartsNamed], fmt.Sprintf(" and %d more", len(e.Parts)-maxPartsNamed)
	}
	return "store: the database is not as ServerDock makes it: " + strings.Join(named, ", ") + more
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// objects is every part of a database with the text that made it. The two statistics tables of
// ANALYZE hold numbers only and are left out: those tables, and nothing else that only has
// such a name (a file can hold a trigger called so, and SQLite runs it).
func objects(ctx context.Context, q querier) (map[string]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT type, name, tbl_name, ifnull(sql, '') FROM sqlite_master WHERE NOT (type = 'table' AND name IN ('sqlite_stat1', 'sqlite_stat4'))`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var kind, name, table, text string
		if err := rows.Scan(&kind, &name, &table, &text); err != nil {
			return nil, err
		}
		if len(name) > 64 {
			name = name[:64] + "..."
		}
		// Quoted: the name is whatever the file says.
		out[fmt.Sprintf("%.16s %q", kind, name)] = table + "\x00" + text
	}
	return out, rows.Err()
}

// CheckSchema refuses a database that is not exactly what the migrations up to its version
// make in a new one (plan 0054: a restore takes no trigger or view that a file brings). It
// only reads q.
func CheckSchema(ctx context.Context, q querier) error {
	var version int
	rows, err := q.QueryContext(ctx, `SELECT ifnull(max(version), 0) FROM schema_migrations`)
	if err != nil {
		return err
	}
	for rows.Next() {
		if err := rows.Scan(&version); err != nil {
			_ = rows.Close()
			return err
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if version < 1 || version > len(builtin) {
		return &SchemaError{Parts: []string{fmt.Sprintf("schema version %d", version)}}
	}
	have, err := objects(ctx, q)
	if err != nil {
		return err
	}
	fresh, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return err
	}
	defer func() { _ = fresh.Close() }()
	fresh.SetMaxOpenConns(1) // one connection is one database
	if _, err := fresh.ExecContext(ctx, schemaMigrationsDDL); err != nil {
		return err
	}
	for _, m := range builtin[:version] {
		if _, err := fresh.ExecContext(ctx, m.SQL); err != nil {
			return fmt.Errorf("store: making a new database of version %d: %w", version, err)
		}
	}
	want, err := objects(ctx, fresh)
	if err != nil {
		return err
	}
	var parts []string
	for part, text := range have {
		if want[part] != text {
			parts = append(parts, part)
		}
	}
	for part := range want {
		if _, ok := have[part]; !ok {
			parts = append(parts, part+" (missing)")
		}
	}
	if len(parts) == 0 {
		return nil
	}
	slices.Sort(parts)
	return &SchemaError{Parts: parts}
}
