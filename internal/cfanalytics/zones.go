package cfanalytics

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
)

// MaxZones is how many zones can be set up for lookups.
const MaxZones = 8

// TokenNote goes beside the token field. The permission: "Analytics: Read" on
// developers.cloudflare.com/analytics/graphql-api/errors/.
const TokenNote = "Use a token of its own with only Zone, Analytics, Read for this zone. ServerDock cannot see what else a token may do."

// Zone is one zone set up for lookups. Its token is never given out.
type Zone struct {
	ID       int64  `json:"id"`
	Label    string `json:"label"`
	ZoneID   string `json:"zone_id"`
	HasToken bool   `json:"has_token"` // false after `admin reset --forget-app-secrets`
	// Limits is what Cloudflare last said this zone can answer (nil: not read).
	Limits     *Limits   `json:"limits,omitempty"`
	LimitsAt   time.Time `json:"limits_at,omitzero"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	LastError  string    `json:"last_error,omitempty"` // ServerDock's words
}

// ZoneIn sets up a zone, or gives a set up one a new label and token.
type ZoneIn struct {
	Label  string
	ZoneID string // 32 hex characters
	Token  string
}

// Format keeps the token out of every formatted value.
func (z ZoneIn) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "cfanalytics.ZoneIn{"+z.ZoneID+"}")
}

func tokenAAD(id int64) string { return fmt.Sprintf("cf_analytics/%d/token", id) }

func (in ZoneIn) validate() error {
	if n := utf8.RuneCountInString(in.Label); n < 1 || n > 64 || !utf8.ValidString(in.Label) || clean(in.Label, 256) != in.Label || strings.TrimSpace(in.Label) == "" {
		return &InputError{"label", "1 to 64 characters"}
	}
	if len(in.ZoneID) != 32 || strings.Trim(in.ZoneID, "0123456789abcdef") != "" {
		return &InputError{"zone_id", "the zone ID has 32 characters, 0-9 and a-f"}
	}
	if !cloudflare.ValidToken(in.Token) {
		return &InputError{"token", cloudflare.ErrBadToken.Error()}
	}
	return nil
}

type row struct {
	Zone
	token []byte
}

const cols = `SELECT id, label, zone_id, token, limits_json, limits_at, last_used_at, last_error FROM cf_analytics`

func (s *Service) rows(ctx context.Context, where string, args ...any) ([]row, error) {
	rs, err := s.db.R.QueryContext(ctx, cols+where, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		var limits sql.NullString
		var limitsAt, used sql.NullInt64
		if err := rs.Scan(&r.ID, &r.Label, &r.ZoneID, &r.token, &limits, &limitsAt, &used, &r.LastError); err != nil {
			return nil, err
		}
		r.HasToken = r.token != nil
		if limits.Valid && limitsAt.Valid {
			var l Limits
			if json.Unmarshal([]byte(limits.String), &l) == nil {
				r.Limits, r.LimitsAt = &l, time.Unix(limitsAt.Int64, 0).UTC()
			}
		}
		if used.Valid {
			r.LastUsedAt = time.Unix(used.Int64, 0).UTC()
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func (s *Service) row(ctx context.Context, id int64) (row, error) {
	rs, err := s.rows(ctx, ` WHERE id = ?`, id)
	if err != nil {
		return row{}, err
	}
	if len(rs) == 0 {
		return row{}, ErrNoZone
	}
	return rs[0], nil
}

// Zones lists the zones by label.
func (s *Service) Zones(ctx context.Context) ([]Zone, error) {
	rs, err := s.rows(ctx, ` ORDER BY label, id`)
	if err != nil {
		return nil, err
	}
	out := make([]Zone, len(rs))
	for i, r := range rs {
		out[i] = r.Zone
	}
	return out, nil
}

// SetZone checks the token with one real query (the zone's limits) and stores it sealed.
// Nothing is stored when the check fails. It counts as a lookup for the rate limit.
func (s *Service) SetZone(ctx context.Context, in ZoneIn) (Zone, error) {
	if err := in.validate(); err != nil {
		return Zone{}, err
	}
	known, err := s.rows(ctx, ``)
	if err != nil {
		return Zone{}, err
	}
	if len(known) >= MaxZones && !hasZone(known, in.ZoneID) {
		return Zone{}, ErrTooManyZones
	}
	client, err := s.api.Client(in.Token)
	if err != nil {
		return Zone{}, err
	}
	if err := s.admit(); err != nil {
		return Zone{}, err
	}
	limits, err := s.readLimits(ctx, client, in.ZoneID)
	if err != nil {
		return Zone{}, err
	}
	b, err := json.Marshal(limits)
	if err != nil {
		return Zone{}, err
	}
	now := s.clock().Unix()
	var id int64
	err = s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT id FROM cf_analytics WHERE zone_id = ?`, in.ZoneID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM cf_analytics`).Scan(&n); err != nil {
				return err
			}
			if n >= MaxZones {
				return ErrTooManyZones
			}
			// The AAD needs the id, so the row has no token until the next statement.
			err = tx.QueryRowContext(ctx, `INSERT INTO cf_analytics(label, zone_id, created_at, updated_at) VALUES (?, ?, ?, ?) RETURNING id`,
				in.Label, in.ZoneID, now, now).Scan(&id)
		}
		if err != nil {
			return err
		}
		sealed, err := s.box.Seal(tokenAAD(id), []byte(in.Token))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE cf_analytics SET label = ?, token = ?, limits_json = ?, limits_at = ?, last_error = '', updated_at = ? WHERE id = ?`,
			in.Label, sealed, string(b), now, now, id)
		return err
	})
	if err != nil {
		return Zone{}, err
	}
	r, err := s.row(ctx, id)
	return r.Zone, err
}

func hasZone(rs []row, zoneID string) bool {
	for _, r := range rs {
		if r.ZoneID == zoneID {
			return true
		}
	}
	return false
}

// RemoveZone forgets a zone and its token.
func (s *Service) RemoveZone(ctx context.Context, id int64) error {
	return s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM cf_analytics WHERE id = ?`, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errors.Join(err, ErrNoZone)
		}
		return nil
	})
}

// used records how the last lookup with a token went. It changes nothing once the zone has
// another token or is gone.
func (s *Service) used(ctx context.Context, r row, failed error) {
	words := ""
	if failed != nil {
		words = failed.Error()
	}
	err := s.db.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE cf_analytics SET last_used_at = ?, last_error = ? WHERE id = ? AND token = ?`,
			s.clock().Unix(), words, r.ID, r.token)
		return err
	})
	if err != nil && s.log != nil {
		s.log.Warn("cloudflare lookup: its outcome was not saved", "zone", r.ID, "err", err)
	}
}
