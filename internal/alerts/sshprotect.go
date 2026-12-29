package alerts

import (
	"context"
	"fmt"
)

// The two alerts of failed SSH sign-ins (plan 0060 D5). Each is one episode: raised once,
// and closed at a later look. Neither names the account of a failed try.

const (
	// KindSSHGuessed: an address failed many times and then signed in with a password (loud).
	KindSSHGuessed = "ssh_guessed"
	// KindSSHFailed: many failed sign-ins while passwords work (quiet).
	KindSSHFailed = "ssh_failed"
)

// episode raises the alert of key unless it is open already.
func (e *Engine) episode(a Alert) {
	if e == nil {
		return
	}
	e.enqueue(func(ctx context.Context) {
		var n int
		if err := e.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM alerts WHERE key = ? AND resolved_at IS NULL`, a.Key).Scan(&n); err == nil && n > 0 {
			return
		}
		e.raise(ctx, a)
	})
}

// SSHGuessed: address signed in with a password to account after many failed tries.
func (e *Engine) SSHGuessed(address, account string) {
	e.episode(Alert{Key: KindSSHGuessed, Kind: KindSSHGuessed, Title: "Somebody may have guessed an SSH password",
		Detail: fmt.Sprintf("%s signed in as %s with a password after many failed tries. If this was not you, change that password, look at the server and turn password sign-in off.", address, account)})
}

// SSHGuessedOver closes it.
func (e *Engine) SSHGuessedOver() {
	if e != nil {
		e.Resolve(KindSSHGuessed)
	}
}

// SSHFailures: count failed connections in 24 hours while passwords work.
func (e *Engine) SSHFailures(count int) {
	e.episode(Alert{Key: KindSSHFailed, Kind: KindSSHFailed, Quiet: true, Title: "Many failed SSH sign-ins",
		Detail: fmt.Sprintf("Over %d failed connections in 24 hours, and password sign-in is not off. Turn password sign-in off on the server's SSH protection page.", count)})
}

// SSHFailuresOver closes it.
func (e *Engine) SSHFailuresOver() {
	if e != nil {
		e.Resolve(KindSSHFailed)
	}
}
