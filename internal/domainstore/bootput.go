package domainstore

import (
	"context"
	"database/sql"
	"errors"
)

// ErrPutRefused is what a CertPutter returns when the agent refused the certificate
// (its structure re-check failed). The pass then sets cert_put_refused on the domain.
var ErrPutRefused = errors.New("domainstore: the agent refused the certificate")

// CertPutter puts one stored certificate into the proxy (tls_cert_put). The key is
// passed once and is never kept, printed or returned; the SHA-256 it answers is the
// agent's own.
type CertPutter func(ctx context.Context, host, chainPEM, keyPEM string) (sha256 string, err error)

// BootPutReport is what BootPutPass did. It holds names and counts only.
type BootPutReport struct {
	Put      int      // certificates the agent accepted
	Accepted []string // the domains the agent accepted (plan 0027: DropMovedLegacy reads it)
	KeyLost  []string // key could not be opened: cert_key_lost was set
	Refused  []string // unreadable row or refused by the agent: cert_put_refused was set
	Failed   []string // the put itself failed (agent unreachable): flags untouched, retried at the next start
	Mismatch []string // the agent's SHA-256 differs from the stored one
}

// BootPutPass is step (1) of D4's boot order: before the first Caddy load, decrypt
// every uploaded key and put it into the proxy's map, so no uploaded name ever
// handshakes against an empty map. One bad row never stops boot (plan 0006 Revision
// 7, step 5): an unopenable key (ErrKeyUnavailable) sets that domain's cert_key_lost,
// an unreadable row or a refused put sets cert_put_refused, and the pass carries on.
// Only a cancelled context ends it early.
func (s *Store) BootPutPass(ctx context.Context, put CertPutter) (BootPutReport, error) {
	var rep BootPutReport
	ds, err := s.List(ctx)
	if err != nil {
		return rep, err
	}
	for _, d := range ds {
		if d.Kind != "app" || d.CertSource != SourceUpload {
			continue
		}
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		c, err := s.LoadCertificate(ctx, d.Name)
		switch {
		case errors.Is(err, ErrNotFound):
			continue // waiting for an upload, or the key was forgotten: nothing to put
		case errors.Is(err, ErrKeyUnavailable):
			rep.KeyLost = append(rep.KeyLost, d.Name)
			if err := s.setFlag(ctx, d.Name, "cert_key_lost"); err != nil {
				return rep, err
			}
			continue
		case err != nil:
			rep.Refused = append(rep.Refused, d.Name)
			if err := s.setFlag(ctx, d.Name, "cert_put_refused"); err != nil {
				return rep, err
			}
			continue
		}
		sha, err := put(ctx, d.Name, c.ChainPEM, string(c.KeyPEM()))
		c.Wipe()
		switch {
		case errors.Is(err, ErrPutRefused):
			rep.Refused = append(rep.Refused, d.Name)
			if err := s.setFlag(ctx, d.Name, "cert_put_refused"); err != nil {
				return rep, err
			}
		case err != nil:
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			rep.Failed = append(rep.Failed, d.Name)
		case sha != c.SHA256:
			rep.Mismatch = append(rep.Mismatch, d.Name)
		default:
			rep.Put++
			rep.Accepted = append(rep.Accepted, d.Name)
			// The agent accepted it: whatever an earlier start flagged is no longer true.
			if err := s.clearFlags(ctx, d.Name); err != nil {
				return rep, err
			}
		}
	}
	return rep, nil
}

// setFlag sets one of the two certificate flags (a fixed column name, never input).
func (s *Store) setFlag(ctx context.Context, name, col string) error {
	if col != "cert_key_lost" && col != "cert_put_refused" {
		return errors.New("domainstore: unknown flag")
	}
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE domains SET `+col+` = 1 WHERE name = ?`, name)
		return err
	})
}

// clearFlags clears cert_key_lost and cert_put_refused after a successful put.
func (s *Store) clearFlags(ctx context.Context, name string) error {
	return s.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE domains SET cert_key_lost = 0, cert_put_refused = 0 WHERE name = ? AND (cert_key_lost <> 0 OR cert_put_refused <> 0)`, name)
		return err
	})
}
