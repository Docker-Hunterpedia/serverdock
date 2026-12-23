package auth

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
)

// ActorNames turns the kind and id of a record (audit, deploy, change request) into a name, at
// read time (plan 0039): "alice", "bob (removed)", "alice, token ci" or "a deleted token".
// Records keep ids only. "" is an actor that has no name. It memoises, so it is for one request.
func ActorNames(ctx context.Context, q queryer) func(kind, id string) string {
	seen := map[string]string{}
	person := func(id int64) string {
		var name string
		var removed bool
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(removed_name, username), removed_at IS NOT NULL FROM users WHERE id = ?`, id).Scan(&name, &removed); err != nil {
			return ""
		}
		if removed {
			return name + " (removed)"
		}
		return name
	}
	return func(kind, id string) string {
		if name, ok := seen[kind+" "+id]; ok {
			return name
		}
		var name string
		switch n, err := strconv.ParseInt(strings.TrimPrefix(id, "user:"), 10, 64); {
		case err != nil:
		case kind == "user":
			name = person(n)
		case kind == "token" || kind == "mcp":
			var owner int64
			var token string
			err := q.QueryRowContext(ctx, `SELECT user_id, name FROM api_tokens WHERE id = ?`, n).Scan(&owner, &token)
			if errors.Is(err, sql.ErrNoRows) {
				name = "a deleted token"
			} else if err == nil {
				name = person(owner) + ", token " + token
			}
		}
		seen[kind+" "+id] = name
		return name
	}
}
