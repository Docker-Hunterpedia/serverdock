package policy

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestEnvRules(t *testing.T) {
	// names
	for _, n := range []string{"A", "_", "a_b", "PATH", "_9", "Z9_z", strings.Repeat("A", 128), "SDX", "S", "SD", "sd"} {
		if err := ValidateEnvName(n); err != nil {
			t.Errorf("name %q refused: %v", n, err)
		}
	}
	for name, n := range map[string]string{
		"empty": "", "digit first": "1A", "dash": "A-B", "dot": "A.B", "space": "A B", "equals": "A=B",
		"too long": strings.Repeat("A", 129), "unicode": "Ä", "NUL": "A\x00", "newline": "A\n",
		"SD_": "SD_", "SD_X": "SD_X", "sd_x": "sd_x", "Sd_X": "Sd_X", "sD_x": "sD_x", "SD_DEPLOY_ID": "SD_DEPLOY_ID",
	} {
		if ValidateEnvName(n) == nil {
			t.Errorf("name %s (%q) accepted", name, n)
		}
	}
	// values
	for name, v := range map[string]string{
		"empty": "", "plain": "x", "tab, lf, cr": "a\tb\nc\rd", "unicode": "héllo ✓ 日本", "equals": "a=b", "DEL": "a\x7fb",
		"quotes": `"'<>&`, "json": `{"a":[1,2]}`, "long": strings.Repeat("a", 5000),
	} {
		if err := ValidateEnvValue(v); err != nil {
			t.Errorf("value %s refused: %v", name, err)
		}
	}
	for name, v := range map[string]string{
		"NUL": "a\x00b", "SOH": "a\x01", "bell": "\a", "backspace": "\b", "VT": "\v", "FF": "\f", "ESC": "\x1b",
		"US": "\x1f", "invalid UTF-8": "\xff", "truncated rune": "\xe2\x82", "overlong": "\xc0\xaf", "surrogate": "\xed\xa0\x80",
	} {
		if ValidateEnvValue(v) == nil {
			t.Errorf("value %s accepted", name)
		}
	}
	// a variable: a secret is at least 8 bytes
	if err := ValidateEnvVar(EnvVar{Name: "TOKEN", Value: "12345678", Secret: true}); err != nil {
		t.Error(err)
	}
	for _, v := range []string{"", "1234567", "é€"} { // "é€" is 5 bytes
		if ValidateEnvVar(EnvVar{Name: "TOKEN", Value: v, Secret: true}) == nil {
			t.Errorf("secret %q accepted", v)
		}
	}
	if err := ValidateEnvVar(EnvVar{Name: "MODE", Value: "x"}); err != nil {
		t.Errorf("a short plain value: %v", err)
	}
	if err := ValidateEnvVar(EnvVar{Name: "SD_X", Value: "x"}); err == nil {
		t.Error("a reserved name")
	}
}

func TestEnvSetRules(t *testing.T) {
	many := func(n int) []EnvVar {
		var v []EnvVar
		for i := 0; i < n; i++ {
			v = append(v, EnvVar{Name: fmt.Sprintf("V%d", i), Value: "1"})
		}
		return v
	}
	if err := ValidateEnvSet(nil); err != nil {
		t.Error(err)
	}
	if err := ValidateEnvSet(many(100)); err != nil {
		t.Errorf("100 variables: %v", err)
	}
	if ValidateEnvSet(many(101)) == nil {
		t.Error("101 variables accepted")
	}
	if ValidateEnvSet([]EnvVar{{Name: "A", Value: "1"}, {Name: "A", Value: "2"}}) == nil {
		t.Error("a duplicate name accepted")
	}
	// Case-different names are different variables.
	if err := ValidateEnvSet([]EnvVar{{Name: "A", Value: "1"}, {Name: "a", Value: "2"}}); err != nil {
		t.Error(err)
	}
	// The cap counts the context variables at their maximum length: it is
	// measured as the request encoder writes it (a "<" is 6 bytes).
	ctx := EnvEncodedSize(ContextEnvMax())
	if ctx < 300 || ctx > 600 {
		t.Fatalf("context variables measure %d bytes", ctx)
	}
	fill := func(valueByte string, total int) []EnvVar {
		// one variable "A" whose value makes the encoded array exactly total bytes
		per := EnvEncodedSize([]string{"A=" + valueByte}) - EnvEncodedSize([]string{"A="})
		base := EnvEncodedSize(append([]string{"A="}, ContextEnvMax()...))
		n := (total - base) / per
		return []EnvVar{{Name: "A", Value: strings.Repeat(valueByte, n)}}
	}
	for _, b := range []string{"a", "<", "\n", "\""} {
		ok := fill(b, MaxEnvBytes)
		if err := ValidateEnvSet(ok); err != nil {
			t.Errorf("at the cap with %q: %v", b, err)
		}
		over := ok
		over[0].Value += strings.Repeat(b, 2)
		if ValidateEnvSet(over) == nil {
			t.Errorf("over the cap with %q accepted", b)
		}
	}
	// Errors never echo a value.
	err := ValidateEnvSet([]EnvVar{{Name: "A", Value: "s3cr3t\x00"}})
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("error: %v", err)
	}
	err = ValidateEnvSet([]EnvVar{{Name: "TOKEN", Value: "short", Secret: true}})
	if err == nil || strings.Contains(err.Error(), "short") {
		t.Errorf("error: %v", err)
	}
}

func TestEnvEncodedSizeIsWhatJSONMarshalWrites(t *testing.T) {
	if EnvEncodedSize(nil) != 0 {
		t.Error("nil")
	}
	if got := EnvEncodedSize([]string{"A=<"}); got != len("[\"A=\\u003c\"]") {
		t.Errorf("html escaping: %d", got)
	}
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

func FuzzEnvName(f *testing.F) {
	for _, s := range []string{"A", "SD_X", "sd_x", "1A", "", "A=B", "A\x00", strings.Repeat("A", 129), "é", "_a9"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		err := ValidateEnvName(s)
		reserved := len(s) >= 3 && strings.EqualFold(s[:3], "SD_")
		want := envNameRe.MatchString(s) && !reserved
		if (err == nil) != want {
			t.Fatalf("%q: err=%v, want accepted=%v", s, err, want)
		}
		if err == nil && strings.ContainsAny(s, "=\x00\n ") {
			t.Fatalf("accepted a name with a separator: %q", s)
		}
		// Whatever the name rule says, the in-body rule (the agent's) agrees on
		// shape: a name it lets through as a user variable passes ValidateEnvName.
		if err == nil {
			if _, e := checkEnvList([]any{s + "=x", "SD_DEPLOY_ID=1", "SD_ENV=production", "SD_FQDN=", "SD_COMMIT="}, "1"); e != nil {
				t.Fatalf("the body rule refused a valid name %q: %v", s, e)
			}
		}
	})
}

func FuzzEnvValue(f *testing.F) {
	for _, s := range []string{"", "a", "a\x00", "a\tb\nc\r", "\x1b[0m", "\xff", "héllo", "a=b", strings.Repeat("<", 100)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		err := ValidateEnvValue(s)
		if err == nil {
			if !utf8.ValidString(s) {
				t.Fatalf("accepted invalid UTF-8: %q", s)
			}
			for i := 0; i < len(s); i++ {
				if c := s[i]; c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
					t.Fatalf("accepted control byte %#x in %q", c, s)
				}
			}
		}
		if err != nil && strings.Contains(err.Error(), s) && len(s) > 3 {
			t.Fatalf("the error echoes the value: %v", err)
		}
		// A value that passes also passes in the body rule and round-trips the
		// size measure without a panic.
		if err == nil {
			list := []any{"A=" + s, "SD_DEPLOY_ID=1", "SD_ENV=production", "SD_FQDN=", "SD_COMMIT="}
			_, e := checkEnvList(list, "1")
			if e != nil && EnvEncodedSize([]string{"A=" + s}) <= MaxEnvBytes-200 {
				t.Fatalf("the body rule refused a valid value: %v", e)
			}
		}
		if err2 := ValidateEnvVar(EnvVar{Name: "A", Value: s, Secret: true}); err2 == nil && (err != nil || len(s) < MinSecretLen) {
			t.Fatalf("secret rule accepted %q", s)
		}
	})
}

// Plan 0039: SD_ENV is an environment's name; anything else is refused by the agent as before.
func TestSDEnvIsAnEnvironmentName(t *testing.T) {
	list := func(env string) []any {
		return []any{"SD_DEPLOY_ID=1", "SD_ENV=" + env, "SD_FQDN=", "SD_COMMIT="}
	}
	for _, ok := range []string{"production", "staging", "qa-2", "preview", strings.Repeat("a", MaxEnvironmentName)} {
		if _, err := checkEnvList(list(ok), "1"); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Staging", "a b", "a/b", "-a", "a-", strings.Repeat("a", MaxEnvironmentName+1)} {
		if _, err := checkEnvList(list(bad), "1"); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
