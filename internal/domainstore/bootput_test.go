package domainstore

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestBootPutPassSurvivesAnUnreadableRow(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	names := []string{"good.example.com", "lostkey.example.com", "badrow.example.com", "refused.example.com", "down.example.com", "waiting.example.com"}
	for _, n := range names {
		uploadDomain(t, s, n)
	}
	for _, n := range names[:5] {
		if err := s.PutCertificate(ctx, n, validated(t, n), actor); err != nil {
			t.Fatal(err)
		}
	}
	// The key of one row cannot be opened; another row's JSON is damaged.
	exec(t, s.DB, `UPDATE domain_certificates SET key_ciphertext = x'00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff' WHERE domain_id = (SELECT id FROM domains WHERE name = 'lostkey.example.com')`)
	exec(t, s.DB, `UPDATE domain_certificates SET sans_json = 'not json' WHERE domain_id = (SELECT id FROM domains WHERE name = 'badrow.example.com')`)

	var putKeys []string
	put := func(_ context.Context, host, chain, key string) (string, error) {
		putKeys = append(putKeys, key)
		switch host {
		case "refused.example.com":
			return "", ErrPutRefused
		case "down.example.com":
			return "", errors.New("agent unreachable")
		}
		c, _ := s.LoadCertificate(ctx, host)
		return c.SHA256, nil
	}
	rep, err := s.BootPutPass(ctx, put)
	if err != nil {
		t.Fatalf("one bad row stopped the boot pass: %v", err)
	}
	if rep.Put != 1 || len(rep.KeyLost) != 1 || rep.KeyLost[0] != "lostkey.example.com" ||
		len(rep.Refused) != 2 || len(rep.Failed) != 1 || rep.Failed[0] != "down.example.com" {
		t.Fatalf("%+v", rep)
	}
	flags := func(n string) (lost, refused bool) {
		d, err := s.Get(ctx, n)
		if err != nil {
			t.Fatal(err)
		}
		return d.CertKeyLost, d.CertPutRefused
	}
	for name, want := range map[string][2]bool{
		"good.example.com": {false, false}, "lostkey.example.com": {true, false}, "badrow.example.com": {false, true},
		"refused.example.com": {false, true}, "down.example.com": {false, false}, "waiting.example.com": {false, false},
	} {
		if l, r := flags(name); l != want[0] || r != want[1] {
			t.Errorf("%s: key_lost=%v put_refused=%v, want %v", name, l, r, want)
		}
	}
	// A put sees only the opened key of rows that opened.
	for _, k := range putKeys {
		if !strings.Contains(k, "PRIVATE KEY") {
			t.Errorf("a put got %d bytes that are not a key", len(k))
		}
	}
	// A cancelled context ends the pass early with its error.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.BootPutPass(cctx, put); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}

// A successful put clears what an earlier start flagged (review fix 9).
func TestBootPutPassClearsFlagsAfterASuccessfulPut(t *testing.T) {
	s := newStore(t, 1)
	ctx := context.Background()
	uploadDomain(t, s, "back.example.com")
	if err := s.PutCertificate(ctx, "back.example.com", validated(t, "back.example.com"), actor); err != nil {
		t.Fatal(err)
	}
	exec(t, s.DB, `UPDATE domains SET cert_key_lost = 1, cert_put_refused = 1 WHERE name = 'back.example.com'`)
	rep, err := s.BootPutPass(ctx, func(_ context.Context, host, chain, key string) (string, error) {
		c, _ := s.LoadCertificate(ctx, host)
		return c.SHA256, nil
	})
	if err != nil || rep.Put != 1 {
		t.Fatalf("%+v %v", rep, err)
	}
	if d, _ := s.Get(ctx, "back.example.com"); d.CertKeyLost || d.CertPutRefused {
		t.Errorf("flags %v %v after a good put", d.CertKeyLost, d.CertPutRefused)
	}
	// A mismatching answer clears nothing.
	exec(t, s.DB, `UPDATE domains SET cert_put_refused = 1 WHERE name = 'back.example.com'`)
	_, _ = s.BootPutPass(ctx, func(context.Context, string, string, string) (string, error) { return "00", nil })
	if d, _ := s.Get(ctx, "back.example.com"); !d.CertPutRefused {
		t.Error("a mismatching answer cleared the flag")
	}
}
