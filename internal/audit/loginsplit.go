package audit

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// LoginSplitKey is the store setting (a meta row) that marks the audit id where the
// password step got its own action, auth.login_password (plan 0016 D21). Rows written
// before it have auth.login for both the password step and the finished sign-in, and
// nothing but args_json (which activity.recent never reads) tells them apart, so an
// auth.login row below this id is only ever shown as an older record.
const LoginSplitKey = "audit.login_split_id"

// EnsureLoginSplit stores the next audit id under LoginSplitKey if no value is stored
// yet. It is written once and never moved: a later start finds it and changes nothing.
// The server calls it before any listener is open, so no new-format row can exist
// before the boundary does. A missing or unreadable value means every auth.login row
// is an older record (the safe reading).
func EnsureLoginSplit(ctx context.Context, st *store.Store) error {
	err := st.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value)
			SELECT ?, CAST(COALESCE(MAX(id), 0) + 1 AS TEXT) FROM audit_log WHERE true
			ON CONFLICT(key) DO NOTHING`, LoginSplitKey)
		return err
	})
	if err != nil {
		return fmt.Errorf("audit: store the login split: %w", err)
	}
	return nil
}
