package redact

import "testing"

func TestFileLinesHidesAScramSecretWithoutItsQuotes(t *testing.T) {
	const secret = "SCRAM-SHA-256$4096:c2FsdA==$AAAA:BBBB"
	r := ForSecrets(FileLines(`"app" "` + secret + `"` + "\n")...)
	if got := r.String("auth " + secret + " failed"); got != "auth "+Placeholder+" failed" {
		t.Errorf("%q", got)
	}
}
