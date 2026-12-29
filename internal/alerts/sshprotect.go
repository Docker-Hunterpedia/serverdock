package alerts

import (
	"context"
	"fmt"
)

// The alerts of SSH protection (plan 0060 D5, D3). Each is one episode: raised once, and
// closed at a later look. None names the account of a failed try.

const (
	// KindSSHGuessed: an address failed many times and then signed in with a password (loud).
	// Its key has the address.
	KindSSHGuessed = "ssh_guessed"
	// KindSSHFailed: many failed sign-ins while passwords work (quiet).
	KindSSHFailed = "ssh_failed"
	// KindSSHUnjudged: there were too many lines to say whether a password was guessed (quiet).
	KindSSHUnjudged = "ssh_unjudged"
	// KindSSHBack: the old SSH settings did not come back (loud).
	KindSSHBack = "ssh_way_back"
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
	e.episode(Alert{Key: KindSSHGuessed + ":" + address, Kind: KindSSHGuessed, Title: "Somebody may have guessed an SSH password",
		Detail: fmt.Sprintf("%s signed in as %s with a password after many failed tries. If this was not you, change that password, look at the server and turn password sign-in off.", address, account)})
}

// SSHGuessedOver closes those of every address.
func (e *Engine) SSHGuessedOver() {
	if e == nil {
		return
	}
	e.enqueue(func(ctx context.Context) {
		rows, err := e.DB.R.QueryContext(ctx, `SELECT key FROM alerts WHERE kind = ? AND resolved_at IS NULL`, KindSSHGuessed)
		if err != nil {
			return
		}
		var keys []string
		for rows.Next() {
			var k string
			if rows.Scan(&k) == nil {
				keys = append(keys, k)
			}
		}
		_ = rows.Close()
		for _, k := range keys {
			e.resolve(ctx, k)
		}
	})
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

// SSHUnjudged: a flood cut the count short.
func (e *Engine) SSHUnjudged() {
	e.episode(Alert{Key: KindSSHUnjudged, Kind: KindSSHUnjudged, Quiet: true, Title: "SSH sign-ins could not be judged",
		Detail: "The server's log of SSH was too long to read whole, so ServerDock cannot say whether a password was guessed. Look at the server, and turn password sign-in off."})
}

// SSHJudged closes it.
func (e *Engine) SSHJudged() {
	if e != nil {
		e.Resolve(KindSSHUnjudged)
	}
}

// What root's page notices of a way back that failed mean.
var sshWayFailed = map[string]string{
	"restore_failed": "The old SSH settings could not be put back or loaded. Sign in through your provider's console if SSH does not answer, and run: sudo serverdock ssh reset",
	"not_loaded":     "The old SSH settings are saved, but SSH did not load them. On the server, run: sudo systemctl try-reload-or-restart ssh",
	"not_answering":  "SSH does not answer after the last change went back. Use your provider's console and run: sudo serverdock ssh reset",
}

// SSHWayFailed raises the alert of the notice.
func (e *Engine) SSHWayFailed(notice string) {
	if detail := sshWayFailed[notice]; detail != "" {
		e.episode(Alert{Key: KindSSHBack, Kind: KindSSHBack, Title: "The old SSH settings did not come back", Detail: detail})
	}
}

// SSHWayFine closes it.
func (e *Engine) SSHWayFine() {
	if e != nil {
		e.Resolve(KindSSHBack)
	}
}
