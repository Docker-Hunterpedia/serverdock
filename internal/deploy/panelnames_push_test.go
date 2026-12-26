package deploy

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

// Leaving a name deletes the subscriptions made on it, whatever their session (plan 0047).
func TestDevicesOfALeftNameGo(t *testing.T) {
	st := storetest.Open(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := st.W.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id, username, scope, created_at) VALUES (1, 'ada', 'admin', 0)`)
	for i, origin := range []string{"https://old.example.com", "https://old.example.com:8443", "https://old.example.com.", "https://old.example.com.au", "https://new.example.com", "https://192.0.2.1"} {
		exec(`INSERT INTO push_subscriptions(public_id, user_id, session_ref, endpoint_hash, sub_enc, provider, origin, label, show_names, created_at)
			VALUES (?, 1, 'gone', randomblob(32), x'00', 'google', ?, 'd', 0, 0)`, strings.Repeat(string(rune('a'+i)), 24), origin)
	}
	left := func() (got []string) {
		t.Helper()
		rows, err := st.R.Query(`SELECT origin FROM push_subscriptions ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var o string
			if err := rows.Scan(&o); err != nil {
				t.Fatal(err)
			}
			got = append(got, o)
		}
		return got
	}
	if err := st.WriteTx(context.Background(), func(tx *sql.Tx) error { return dropDevicesTx(context.Background(), tx, "old.example.com") }); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(left(), " "); got != "https://old.example.com.au https://new.example.com https://192.0.2.1" {
		t.Fatal(got)
	}
	// A --panel-host that is gone at the next start: the same rule.
	if _, err := endSessionsForDroppedHosts(context.Background(), st, []string{"new.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := endSessionsForDroppedHosts(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(left(), " "); got != "https://old.example.com.au https://192.0.2.1" {
		t.Fatal(got)
	}
}
