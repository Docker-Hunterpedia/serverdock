package servers

import "testing"

// Plan 0041: a consumed enrollment token also drops the name's public address and takes the
// secret from its tunnel, keeping the tunnel's id. Another server keeps both.
func TestEnrollForgetsTheAddressAndTunnelOfThatName(t *testing.T) {
	f := newFixture(t)
	a, err := f.reg.Add(ctx, "web-1", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.reg.Add(ctx, "web-2", 0, false); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO server_addresses(server_name, ipv4, updated_at) VALUES ('web-1', '192.0.2.1', 'x'), ('web-2', '192.0.2.2', 'x'), (NULL, '192.0.2.3', 'x')`,
		`INSERT INTO tunnels(server_name, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at)
			VALUES ('web-1', 'a', 't1', 'n', x'00', 'on', 'x', 'x'), ('web-2', 'a', 't2', 'n', x'00', 'on', 'x', 'x')`,
	} {
		if _, err := f.st.W.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.reg.Enroll(ctx, a.Token, csr(t), "x"); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]string{
		`SELECT group_concat(ifnull(server_name, '-') ORDER BY ifnull(server_name, '-')) FROM server_addresses`:           "-,web-2",
		`SELECT group_concat(cf_tunnel_id || '/' || state || '/' || (secret IS NULL) ORDER BY cf_tunnel_id) FROM tunnels`: "t1/lost/1,t2/on/0",
	} {
		var got string
		if err := f.st.R.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q (%v), want %q", q, got, err, want)
		}
	}
}
