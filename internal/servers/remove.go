package servers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
)

// Plan 0047 F2: taking a revoked server out of the list. The checks and the delete are one
// transaction, so something that starts to use the server meanwhile refuses one of the two.
// History keeps the name: deploys, their instances, builds and finished moves name it without
// a foreign key.

// ErrNotRevoked is a server that still holds a certificate or an unused token.
var ErrNotRevoked = errors.New("revoke the server first")

// maxNamed is how many of one kind of thing in the way a refusal names.
const maxNamed = 10

// InUseError is a removal that is refused: each entry names one kind of thing that still points
// to the server and what to do with it.
type InUseError struct {
	Server string
	In     []string
}

func (e *InUseError) Error() string {
	return e.Server + " cannot be removed yet. " + strings.Join(e.In, ". ") + "."
}

// inTheWay is every kind of thing that must be gone first. Each query selects the names of what
// points to the server (?1).
var inTheWay = []struct{ what, do, query string }{
	{"Projects", "move or delete their apps; an app on a revoked server cannot be moved, only deleted. A project or environment with no apps is deleted in its settings",
		`SELECT name FROM projects WHERE server_name = ?1 ORDER BY name`},
	{"DNS records", "delete them first: a name may point to an address that a stranger gets next",
		// Not the TXT records of a certificate check: nobody can delete one by hand, and the
		// daily run removes it whether its server is still listed or not.
		`SELECT type || ' ' || name FROM dns_records WHERE server_name = ?1 COLLATE NOCASE AND kind <> 'challenge' ORDER BY name, type`},
	{"A Cloudflare tunnel", "remove the tunnel",
		`SELECT name FROM tunnels WHERE server_name = ?1 AND state <> 'lost' ORDER BY name`},
	{"Preview settings", "choose another server for previews",
		`SELECT p.name FROM preview_settings s JOIN projects p ON p.id = s.project_id WHERE s.server_name = ?1 ORDER BY p.name`},
	{"Open moves", "finish or cancel them",
		`SELECT from_ref || ' to ' || to_ref FROM app_moves WHERE state IN ('preparing', 'running', 'returning')
			AND (from_server = ?1 COLLATE NOCASE OR to_server = ?1 COLLATE NOCASE) ORDER BY id`},
	{"Default builder", "choose another builder",
		`SELECT substr(key, length('build.server.') + 1) FROM meta WHERE key IN ('build.server.amd64', 'build.server.arm64') AND value = ?1 COLLATE NOCASE ORDER BY key`},
}

// Removed is what a removal took with it.
type Removed struct {
	Name string
	// LostTunnels may still exist at Cloudflare: "name (tunnel id)".
	LostTunnels []string
}

// Remove deletes a revoked server's row. Its address, its registry permissions and its site
// certificates go with it by cascade.
func (r *Registry) Remove(ctx context.Context, name string) (Removed, error) {
	var out Removed
	if !ValidName(name) {
		return out, ErrBadName
	}
	err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		out = Removed{}
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT name, state FROM servers WHERE name = ?`, name).Scan(&out.Name, &state); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if state != StateRevoked {
			return ErrNotRevoked
		}
		var in []string
		for _, c := range inTheWay {
			names, err := namesIn(ctx, tx, c.query, out.Name)
			if err != nil {
				return err
			}
			if len(names) == 0 {
				continue
			}
			if n := len(names); n > maxNamed {
				names = append(names[:maxNamed], fmt.Sprintf("%d more", n-maxNamed))
			}
			in = append(in, c.what+": "+strings.Join(names, ", ")+" ("+c.do+")")
		}
		if len(in) > 0 {
			return &InUseError{Server: out.Name, In: in}
		}
		var err error
		if out.LostTunnels, err = namesIn(ctx, tx, `SELECT name || ' (' || cf_tunnel_id || ')' FROM tunnels WHERE server_name = ?1 AND state = 'lost' ORDER BY name`, out.Name); err != nil {
			return err
		}
		for _, q := range []string{
			`DELETE FROM tunnels WHERE server_name = ?1 AND state = 'lost'`,
			// What only a sync with this server would ever have cleared.
			`DELETE FROM meta WHERE CASE WHEN substr(key, 1, 11) = 'built_gone:' THEN json_extract(value, '$.server') END = ?1 COLLATE NOCASE`,
			// Plan 0046 G: what an admin confirmed for the internal CA was this server.
			`DELETE FROM meta WHERE key = 'internal_ca_confirmed:' || lower(?1)`,
			`DELETE FROM servers WHERE name = ?1`,
		} {
			if _, err := tx.ExecContext(ctx, q, out.Name); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		r.auditLostTunnels(ctx, out)
	}
	return out, err
}

// auditLostTunnels keeps the lost tunnels on record: their rows are deleted, and the answer
// is shown once. The removal has happened, so a row that cannot be written is only logged.
func (r *Registry) auditLostTunnels(ctx context.Context, out Removed) {
	if r.Audit == nil || len(out.LostTunnels) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	args, _ := json.Marshal(map[string][]string{"lost_tunnels": out.LostTunnels})
	e := audit.Entry{ActorKind: "system", ActorID: "servers", Action: "servers.remove.lost_tunnels", Target: out.Name,
		Risk: "mutate", Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(args)}
	id, err := r.Audit.Append(ctx, e)
	if err == nil {
		e.Phase, e.Result, e.IntentID, e.ArgsJSON = audit.PhaseOutcome, audit.ResultOK, id, ""
		_, err = r.Audit.Append(ctx, e)
	}
	if err != nil {
		log := r.Log
		if log == nil {
			log = slog.Default()
		}
		log.Error("the lost tunnels of a removed server could not be written to the audit log", "server", out.Name, "tunnels", out.LostTunnels, "error", err)
	}
}

func namesIn(ctx context.Context, tx *sql.Tx, query, server string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, query, server)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
