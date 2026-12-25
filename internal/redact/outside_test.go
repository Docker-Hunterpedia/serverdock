package redact

import (
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"strings"
	"testing"
)

func TestForOutsideHidesPartsAndEncodings(t *testing.T) {
	const secret = "Old Pass/word+111?"
	file := "# settings\npassword: Fil3Val-ue99\nDB_PASS = 'Qu0ted-value7'\n"
	conf := `{"client": {"secret": "Js0n-Value-42", "user": "deploy-bot-user"}}`
	rd, ok := ForOutside([]string{secret, "postgres://app:p%40ss-w0rd-long@db/app"}, []string{file, conf})
	if !ok {
		t.Fatal("refused")
	}
	hidden := []string{secret, "Fil3Val-ue99", "Qu0ted-value7", "Js0n-Value-42", "p%40ss-w0rd-long", "p@ss-w0rd-long",
		hex.EncodeToString([]byte(secret)), strings.ToUpper(hex.EncodeToString([]byte(secret))),
		url.QueryEscape(secret), url.PathEscape(secret), strings.ToLower(url.QueryEscape(secret))}
	for _, h := range hidden {
		if h == strings.ToLower(url.QueryEscape(secret)) {
			h = lowerEscapes(url.QueryEscape(secret))
		}
		if got := rd.String("say " + h + " now"); got != "say "+Placeholder+" now" {
			t.Errorf("%q: %q", h, got)
		}
	}
	// base64 with 0, 1 and 2 bytes before the value and some after: at most the characters
	// that share bits with a neighbour stay.
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding} {
		for _, before := range []string{"", "u", "u:", "user:"} {
			for _, after := range []string{"", "x", "xyz"} {
				s := enc.EncodeToString([]byte(before + secret + after))
				got := rd.String(s)
				if !strings.Contains(got, Placeholder) || len(strings.ReplaceAll(got, Placeholder, "")) > len(s)-len(secret) {
					t.Errorf("%q %q: %q became %q", before, after, s, got)
				}
			}
		}
	}
}

func TestForOutsideHidesTokensAndTheRestOfAValueOfSeveralLines(t *testing.T) {
	rd, ok := ForOutside([]string{"Authorization: Bearer Bear3r-Value-1234", "https://h.example/x?api_key=Qu3ry-Value-5678&n=1", "correct\r\nhorse\r\nbattery", "host=db user=app password=Pgs3cret-word99", "https://Gh0-Token-abcdef12@git.example/r", "hook-https-example-T000", "T000/B000/zzYYxx11"}, []string{"//registry.example/:_authToken=Npm-Token-abc123\n//registry.example/:_password=TnBtLXBhc3M0\n"})
	if !ok {
		t.Fatal("refused")
	}
	for _, h := range []string{"Bear3r-Value-1234", "Qu3ry-Value-5678", "horse\nbattery", "Pgs3cret-word99", "Gh0-Token-abcdef12", "Npm-Token-abc123", "TnBtLXBhc3M0",
		"hook-https-example-T000/B000/zzYYxx11"} /* two values that overlap */ {
		want := "say " + Placeholder + strings.Repeat("\n"+Placeholder, strings.Count(h, "\n")) + " now"
		if got := rd.String("say " + h + " now"); got != want {
			t.Errorf("%q: %q", h, got)
		}
	}
}

// Short values and common words in a secret file or URL make no part: a normal log stays as
// it is.
func TestForOutsideLeavesANormalLogReadable(t *testing.T) {
	file := "debug: true\nhost: db.internal.example\nport: 8080\nuser: deploy-bot-user\nrole: admin\nmode = production\nserver: localhost\nlevel: information\n"
	rd, ok := ForOutside([]string{"postgres://admin:admin@localhost/app-database"}, []string{file, `{"name":"billing-service","env":"development"}`})
	if !ok {
		t.Fatal("refused")
	}
	log := "true admin 8080 localhost production development information deploy-bot-user db.internal.example billing-service listening"
	// The lines of 8 bytes or more of a secret file are hidden whole, as before; their parts
	// are not.
	if got := rd.String(log); got != log {
		t.Errorf("%q", got)
	}
}

func TestForOutsideRefusesTooMuch(t *testing.T) {
	var values []string
	for i := range 6000 {
		values = append(values, strings.Repeat("v", 500)+hex.EncodeToString([]byte{byte(i >> 8), byte(i)}))
	}
	if _, ok := ForOutside(values, nil); ok {
		t.Error("not refused")
	}
}
