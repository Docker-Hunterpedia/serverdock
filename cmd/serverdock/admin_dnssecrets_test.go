package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

const (
	zoneTokenSentinel    = "zone-token-sentinel-0123456789"
	tunnelSecretSentinel = "tunnel-secret-sentinel-0123456789"
	lookupTokenSentinel  = "lookup-token-sentinel-0123456789" // plan 0040
)

// Plan 0041: a zone token and a tunnel secret are sealed values like the others. The bundle
// checks the journal for them, and a reset without the key clears both and says which.
func TestAdminResetForgetsZoneTokensAndTunnelSecrets(t *testing.T) {
	a := seedAdmin(t)
	seedAppSecrets(t, a.data)
	key, err := os.ReadFile(secretbox.KeyPath(a.data))
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	seal := func(aad, v string) []byte {
		ct, err := box.Seal(aad, []byte(v))
		if err != nil {
			t.Fatal(err)
		}
		return ct
	}
	st, err := store.Open(context.Background(), a.data)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql string
		arg []byte
	}{
		{`INSERT INTO dns_zones(id, name, cf_zone_id, cf_account_id, token, state, created_at, updated_at)
			VALUES (7, 'example.com', 'z', 'a', ?, 'ok', 'x', 'x')`, seal("dns_zones/7/token", zoneTokenSentinel)},
		{`INSERT INTO tunnels(id, cf_account_id, cf_tunnel_id, name, secret, state, created_at, updated_at)
			VALUES (9, 'a', 't', 'serverdock-home', ?, 'on', 'x', 'x')`, seal("tunnels/9/secret", tunnelSecretSentinel)},
		{`INSERT INTO cf_analytics(id, label, zone_id, token, created_at, updated_at)
			VALUES (5, 'shop', '0123456789abcdef0123456789abcdef', ?, 1, 1)`, seal("cf_analytics/5/token", lookupTokenSentinel)},
	} {
		if _, err := st.W.Exec(q.sql, q.arg); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()

	vals, err := appSecretValues(a.data)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(vals, zoneTokenSentinel) || !slices.Contains(vals, tunnelSecretSentinel) || !slices.Contains(vals, lookupTokenSentinel) {
		t.Fatal("the bundle does not check the journal for the zone token, the tunnel secret and the lookup token")
	}

	if err := os.Remove(secretbox.KeyPath(a.data)); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runReset(t, a.data, "--yes", "--forget-app-secrets")
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	for _, want := range []string{"Cloudflare token for example.com", "secret of the tunnel serverdock-home", "1 Cloudflare token(s) cleared", "1 tunnel secret(s) cleared (delete these at Cloudflare: serverdock-home)",
		"analytics token of the zone shop", "1 Cloudflare analytics token(s) cleared"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	for _, s := range []string{zoneTokenSentinel, tunnelSecretSentinel, lookupTokenSentinel} {
		if strings.Contains(out+errOut, s) {
			t.Error("the output holds a secret")
		}
	}
	if got := dbString(t, a.data, `SELECT CAST(token IS NULL AS TEXT) || '/' || state FROM dns_zones`); got != "1/refused" {
		t.Errorf("zone %q", got)
	}
	if got := dbString(t, a.data, `SELECT CAST(token IS NULL AS TEXT) || '/' || label FROM cf_analytics`); got != "1/shop" {
		t.Errorf("lookup zone %q", got)
	}
	if got := dbString(t, a.data, `SELECT CAST(secret IS NULL AS TEXT) || '/' || state || '/' || cf_tunnel_id FROM tunnels`); got != "1/lost/t" {
		t.Errorf("tunnel %q", got)
	}
}
