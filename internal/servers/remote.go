package servers

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// What the hub records about a remote server (plan 0031 D5). Every write copies the name as
// stored in the servers row (its canonical spelling), never the caller's, so the NOCASE
// indexes of migration 0019 never see two spellings of one server.

// MaxInfoJSON bounds the stored server_info (the op's own result cap).
const MaxInfoJSON = agent.MaxServerInfoResult

// RecordInfo stores the agent's last server_info text, with the time it was seen. The text is
// bounded and must be valid UTF-8; the caller has already decoded it strictly.
func (r *Registry) RecordInfo(ctx context.Context, name, infoJSON string) error {
	if len(infoJSON) > MaxInfoJSON || !utf8.ValidString(infoJSON) {
		return errors.New("servers: the server_info text is too large or not text")
	}
	return r.update(ctx, `UPDATE servers SET info_json = ?, last_seen_at = ? WHERE name = ? AND state = 'enrolled'`, infoJSON, stamp(r.now()), name)
}

// Seen writes last_seen_at: the end of the last session or sync.
func (r *Registry) Seen(ctx context.Context, name string) error {
	return r.update(ctx, `UPDATE servers SET last_seen_at = ? WHERE name = ? AND state = 'enrolled'`, stamp(r.now()), name)
}

func (r *Registry) update(ctx context.Context, q string, args ...any) error {
	// The name is the last argument.
	name := args[len(args)-1].(string)
	return r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var stored string
		if err := tx.QueryRowContext(ctx, `SELECT name FROM servers WHERE name = ?`, name).Scan(&stored); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		args[len(args)-1] = stored
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}

// RecordInstance records the instance id the agent reported, only when none is recorded yet
// (set at the first server_info after (re-)enrollment, cleared only by re-enrollment). It returns
// the recorded id, which differs from instance when the agent's id changed: the caller then
// refuses every mutation until the server is re-enrolled (D-C).
func (r *Registry) RecordInstance(ctx context.Context, name, instance string) (recorded string, err error) {
	if !agent.ValidInstanceID(instance) {
		return "", errors.New("servers: bad instance id")
	}
	err = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var stored string
		var cur sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT name, instance_id FROM servers WHERE name = ? AND state = 'enrolled'`, name).Scan(&stored, &cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if cur.Valid {
			recorded = cur.String
			return nil
		}
		recorded = instance
		_, err := tx.ExecContext(ctx, `UPDATE servers SET instance_id = ? WHERE name = ? AND instance_id IS NULL`, instance, stored)
		return err
	})
	return recorded, err
}

// RecordSubnet records the app subnet the agent picked, only when none is recorded yet, and
// returns the recorded value (a later report that differs is the caller's to refuse).
func (r *Registry) RecordSubnet(ctx context.Context, name, subnet string) (recorded string, err error) {
	if p, perr := netip.ParsePrefix(subnet); perr != nil || !p.Addr().Is4() || p.Masked() != p || p.String() != subnet {
		return "", errors.New("servers: bad app subnet")
	}
	err = r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var stored string
		var cur sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT name, app_subnet FROM servers WHERE name = ? AND state = 'enrolled'`, name).Scan(&stored, &cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if cur.Valid {
			recorded = cur.String
			return nil
		}
		recorded = subnet
		_, err := tx.ExecContext(ctx, `UPDATE servers SET app_subnet = ? WHERE name = ? AND app_subnet IS NULL`, subnet, stored)
		return err
	})
	return recorded, err
}

// Get returns one server (any case of the name).
func (r *Registry) Get(ctx context.Context, name string) (Server, error) {
	all, err := r.List(ctx)
	if err != nil {
		return Server{}, err
	}
	for _, s := range all {
		if strings.EqualFold(s.Name, name) {
			return s, nil
		}
	}
	return Server{}, ErrNotFound
}

// InfoJSON returns the last recorded server_info text ("" when none).
func (r *Registry) InfoJSON(ctx context.Context, name string) (string, error) {
	var v sql.NullString
	err := r.DB.R.QueryRowContext(ctx, `SELECT info_json FROM servers WHERE name = ?`, name).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return v.String, err
}

// ---- registry credentials per server (D5) ----

// ErrNoRegistry: no registry row for the host.
var ErrNoRegistry = errors.New("servers: no such registry")

// SetRegistryServers replaces the list of servers a registry's credentials may be sent to. This
// server always may and is never listed. Names are stored in the registry's canonical spelling;
// an unknown or not-enrolled name is refused whole, and the list is bounded.
func (r *Registry) SetRegistryServers(ctx context.Context, host string, names []string) ([]string, error) {
	if len(names) > 16 {
		return nil, errors.New("servers: at most 16 servers")
	}
	var out []string
	err := r.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM registries WHERE host = ?`, host).Scan(&id); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNoRegistry
			}
			return err
		}
		seen := map[string]bool{}
		var canon []string
		for _, n := range names {
			var stored, state string
			if err := tx.QueryRowContext(ctx, `SELECT name, state FROM servers WHERE name = ?`, n).Scan(&stored, &state); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrNotFound
				}
				return err
			}
			if state != StateEnrolled {
				return errors.New("servers: " + stored + " is not enrolled")
			}
			if !seen[strings.ToLower(stored)] {
				seen[strings.ToLower(stored)] = true
				canon = append(canon, stored)
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM registry_servers WHERE registry_id = ?`, id); err != nil {
			return err
		}
		for _, n := range canon {
			if _, err := tx.ExecContext(ctx, `INSERT INTO registry_servers(registry_id, server_name) VALUES (?, ?)`, id, n); err != nil {
				return err
			}
		}
		sort.Strings(canon)
		out = canon
		return nil
	})
	return out, err
}

// RegistryServers lists the servers a registry's credentials may be sent to.
func RegistryServers(ctx context.Context, db *sql.DB, host string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.server_name FROM registry_servers s JOIN registries r ON r.id = s.registry_id WHERE r.host = ? ORDER BY s.server_name`, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// RegistryAllowedOn reports whether a registry's credentials may be sent to server. An empty
// server is this server, which always may. With no row the credentials go to this server only.
func RegistryAllowedOn(ctx context.Context, db *sql.DB, host, server string) (bool, error) {
	if server == "" {
		return true, nil
	}
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM registry_servers s JOIN registries r ON r.id = s.registry_id WHERE r.host = ? AND s.server_name = ?`, host, server).Scan(&n)
	return n > 0, err
}
