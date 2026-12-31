package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A database that was upgraded step by step passes; one with anything of its own, or without
// something of ServerDock's, is refused and the part is named.
func TestCheckSchema(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	for _, n := range []int{1, 10, 27, len(builtin)} {
		st, err := OpenWith(ctx, dir, Options{Migrations: builtin[:n], SkipPreMigrateBackup: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckSchema(ctx, st.R); err != nil {
			t.Fatalf("version %d: %v", n, err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for name, sql := range map[string]string{
		`trigger "t_x"`:    `CREATE TRIGGER t_x AFTER INSERT ON audit_log BEGIN SELECT 1; END`,
		`view "v_x"`:       `CREATE VIEW v_x AS SELECT 1`,
		`table "extra"`:    `CREATE TABLE extra (x)`,
		`index "i_x"`:      `CREATE INDEX i_x ON users(username)`,
		`table "projects"`: `ALTER TABLE projects ADD COLUMN extra TEXT`,
		`(missing)`:        `DROP INDEX app_moves_open`,
	} {
		st, err := Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.W.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
		var e *SchemaError
		if err := CheckSchema(ctx, st.R); !errors.As(err, &e) || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
		_ = st.Close()
	}
}

// A file can name anything "sqlite_..." by writing its own schema, and SQLite runs such a
// trigger. Only the two statistics tables are left out of the comparison.
func TestCheckSchemaLeavesOutOnlyTheStatisticsTables(t *testing.T) {
	ctx := context.Background()
	named := func(kind, name, make string) []string {
		return []string{make, `UPDATE sqlite_master SET name = 'sqlite_stat_x', ` + "tbl_name = CASE WHEN type = 'table' OR type = 'view' THEN 'sqlite_stat_x' ELSE tbl_name END, " +
			`sql = replace(sql, '` + name + `', 'sqlite_stat_x') WHERE type = '` + kind + `' AND name = '` + name + `'`}
	}
	for kind, stmts := range map[string][]string{
		"trigger": named("trigger", "t_x", `CREATE TRIGGER t_x AFTER INSERT ON audit_log WHEN NEW.action = 'auth.login' BEGIN SELECT 1; END`),
		"view":    named("view", "v_x", `CREATE VIEW v_x AS SELECT 1`),
		"table":   named("table", "tbl_x", `CREATE TABLE tbl_x (x)`),
		"index":   named("index", "i_x", `CREATE INDEX i_x ON users(username)`),
	} {
		st, err := Open(ctx, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		c, err := st.W.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, q := range append(append([]string{stmts[0], `PRAGMA writable_schema = ON`}, stmts[1:]...), `PRAGMA writable_schema = RESET`) {
			if _, err := c.ExecContext(ctx, q); err != nil {
				t.Fatal(kind, q, err)
			}
		}
		_ = c.Close()
		var e *SchemaError
		if err := CheckSchema(ctx, st.R); !errors.As(err, &e) || !strings.Contains(err.Error(), kind+` "sqlite_stat_x"`) {
			t.Errorf("%s: %v", kind, err)
		}
		_ = st.Close()
	}
	// The real statistics table passes.
	st, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.W.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	if err := CheckSchema(ctx, st.R); err != nil {
		t.Error(err)
	}
}
