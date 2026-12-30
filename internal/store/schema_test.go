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
