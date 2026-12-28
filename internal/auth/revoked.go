package auth

import (
	"context"
	"database/sql"
)

// Plan 0047: what a session holds ends with it. A browser's push subscription is deleted in
// the transaction that revokes the session; what runs in memory (terminals) is told after
// the commit. A session that only expires keeps its subscription.

// Revoked says which sessions were revoked: the one with the public id Session, or every
// session of User except the one with the public id Except.
type Revoked struct {
	Session string
	User    int64
	Except  string
}

// OnRevoked sets what is told about revoked sessions. Set once, before requests are served.
// It must not block.
func (s *Store) OnRevoked(fn func(Revoked)) { s.onRevoked = fn }

// CancelsJobs sets what cancels the jobs of a session that ends with no action behind it: the
// fifth wrong code and the session cap (ADR 0052). Set once, before requests are served.
func (s *Store) CancelsJobs(jc JobCanceller) { s.jobs = jc }

// endedJobsTx cancels, in the transaction that deletes them, the jobs the sessions queued. The
// returned function (nil: nothing) runs after the commit. A failed cancel is only logged: the
// session must still end, and a wrong code must still count.
func (s *Store) endedJobsTx(ctx context.Context, tx *sql.Tx, sessions ...string) func() {
	if s.jobs == nil || len(sessions) == 0 {
		return nil
	}
	after, err := s.jobs.CancelSessionJobsTx(ctx, tx, sessions, SessionRevokedJobReason)
	if err != nil {
		s.log.Error("the jobs of an ended session could not be cancelled", "err", err.Error())
		return nil
	}
	return after
}

func (s *Store) revoked(r Revoked) {
	if s.onRevoked != nil {
		s.onRevoked(r)
	}
}

// replacedSession tells of the session a committed sign-in took the browser from.
func (s *Store) replacedSession(r LoginResult) {
	if r.Session.ended != nil {
		r.Session.ended() // the session cap
	}
	if r.replaced != "" {
		s.revoked(Revoked{Session: r.replaced})
	}
}

// The statements that delete subscriptions. A subscription belongs to the session that last
// confirmed it.
const (
	dropUserDevices    = `DELETE FROM push_subscriptions WHERE user_id = ?`
	dropSessionDevices = `DELETE FROM push_subscriptions WHERE user_id = ? AND session_ref = ?`
	// Also the ones whose session has expired: "sign out the others" means every other device.
	dropOtherDevices = `DELETE FROM push_subscriptions WHERE user_id = ? AND session_ref <> ?`
)

func dropDevices(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}
