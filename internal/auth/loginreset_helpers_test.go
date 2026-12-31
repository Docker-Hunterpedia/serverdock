package auth

// sessionOf is the public id of a session of the user, made when there is none.
func (e *env) sessionOf(uid int64) string {
	e.t.Helper()
	var id string
	if e.st.R.QueryRow(`SELECT public_id FROM sessions WHERE user_id = ?`, uid).Scan(&id) == nil {
		return id
	}
	id = "test-session-of-user-" + string(rune('0'+uid))
	if _, err := e.st.W.Exec(`INSERT INTO sessions (id_hash, public_id, user_id, created_at, last_seen_at, idle_expires_at, abs_expires_at, mfa_fresh_until, ip_key, user_agent)
		VALUES (randomblob(32), ?, ?, 1, 1, 9999999999, 9999999999, 0, 'ip', 'ua')`, id, uid); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) phcOf(uid int64) string {
	e.t.Helper()
	h, err := e.s.PasswordHash(ctx, uid)
	if err != nil {
		e.t.Fatal(err)
	}
	return h
}

func seedOf(t interface{ Fatal(...any) }, secret string) []byte {
	b, err := b32().DecodeString(secret)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.st.W.Exec(q, args...); err != nil {
		e.t.Fatal(err)
	}
}
