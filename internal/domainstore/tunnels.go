package domainstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// The Cloudflare tunnels (plan 0041, section E). Database work only. A tunnel's secret is here as
// its ciphertext; only the control plane opens it.

// The states of a tunnel.
const (
	TunnelOn       = "on"
	TunnelRemoving = "removing"
	TunnelLost     = "lost" // its secret is gone: a re-enrolled server, or `admin reset`
)

// Tunnel is one row of tunnels.
type Tunnel struct {
	ID         int64
	Server     string // "": this server
	AccountID  string
	CFTunnelID string
	Name       string
	Secret     []byte // ciphertext; nil when lost
	State      string
}

// TunnelSecretAAD is the AAD a tunnel's secret is sealed under.
func TunnelSecretAAD(id int64) string { return fmt.Sprintf("tunnels/%d/secret", id) }

// Tunnels lists a server's tunnels ("": this server), the one in use first.
func Tunnels(ctx context.Context, q querier, server string) ([]Tunnel, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, coalesce(server_name, ''), cf_account_id, cf_tunnel_id, name, secret, state FROM tunnels
		WHERE ifnull(server_name, '') = ? COLLATE NOCASE ORDER BY state = 'lost', id DESC`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Tunnel
	for rows.Next() {
		var t Tunnel
		if err := rows.Scan(&t.ID, &t.Server, &t.AccountID, &t.CFTunnelID, &t.Name, &t.Secret, &t.State); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TunnelServers lists the servers ("": this one) that have a tunnel in use or being removed.
func TunnelServers(ctx context.Context, q querier) ([]string, error) {
	return texts(ctx, q, `SELECT DISTINCT coalesce(server_name, '') FROM tunnels WHERE state <> 'lost' ORDER BY 1`)
}

// TunnelDomains lists the names of a server's apps that are served through its tunnel.
func TunnelDomains(ctx context.Context, q querier, server string) ([]string, error) {
	return texts(ctx, q, `SELECT d.name FROM domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		WHERE d.via <> 'direct' AND ifnull(p.server_name, '') = ? COLLATE NOCASE ORDER BY d.name`, server)
}

func texts(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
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

// AddTunnelTx stores a tunnel in use. seal is called with the row's AAD.
func AddTunnelTx(ctx context.Context, tx *sql.Tx, t Tunnel, seal func(aad string) ([]byte, error), now time.Time) error {
	var server any
	if t.Server != "" {
		server = t.Server
	}
	ts := fmtT(now)
	// The AAD needs the id, so the row is 'lost' without a secret until the next statement.
	var id int64
	if err := tx.QueryRowContext(ctx, `INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, state, created_at, updated_at) VALUES (?, ?, ?, ?, 'lost', ?, ?) RETURNING id`,
		server, t.AccountID, t.CFTunnelID, t.Name, ts, ts).Scan(&id); err != nil {
		return err
	}
	ct, err := seal(TunnelSecretAAD(id))
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tunnels SET secret = ?, state = 'on' WHERE id = ?`, ct, id)
	return err
}

// DeleteTunnel forgets a tunnel.
func (s *Store) DeleteTunnel(ctx context.Context, id int64) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM tunnels WHERE id = ?`, id)
		return err
	})
}

// SetTunnelState records the state of a tunnel that still has its secret.
func (s *Store) SetTunnelState(ctx context.Context, id int64, state string) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE tunnels SET state = ?, updated_at = ? WHERE id = ? AND secret IS NOT NULL`, state, fmtT(s.Now()), id)
		return err
	})
}
