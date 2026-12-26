package proxyspec

import (
	"strings"
	"testing"
)

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(h, "correct horse") || CheckPassword(h, "correct horsf") || CheckPassword(h, "") || strings.Contains(h, "horse") {
		t.Fatal("the hash does not tell the password apart")
	}
	if h, err := parseHash(DummyHash); err != nil || h.rounds != hashRounds {
		t.Fatalf("the dummy hash: %v", err)
	}
	for _, bad := range []string{"", "plain", strings.Replace(h, "600000", "1", 1), strings.Replace(h, "600000", "99999999", 1), strings.Replace(h, "sha256", "md5", 1), h + "$x", h[:len(h)-2]} {
		if CheckPassword(bad, "correct horse") {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestRedirectRules(t *testing.T) {
	for _, s := range []string{"/new", "/new?x=1", "https://example.com", "http://example.com:81/a", "/%D9%85"} {
		if err := ValidateTo(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"", "new", "//evil.example", "/\\evil.example", "javascript:alert(1)", "https://", "https://u:p@example.com", "ftp://example.com", "/a b", "/a\nb", "/a#b", "/%0d%0aX: 1", "/%zz", "https:example.com"} {
		if ValidateTo(s) == nil {
			t.Errorf("%q was accepted as a target", s)
		}
	}
	for in, want := range map[string]string{"/old": "/old", "/old/": "/old", "/": "/", "/a%20b": "/a b"} {
		if got, err := CleanFrom(in); err != nil || got != want {
			t.Errorf("CleanFrom(%q) = %q %v", in, got, err)
		}
	}
	if _, err := CleanFrom("/old?x"); err == nil {
		t.Error("a query was accepted in the old path")
	}
	ok := []Redirect{{From: "/a", To: "/b"}, {From: "/b", To: "/c/"}}
	if err := ValidateRedirects(ok); err != nil {
		t.Fatal(err)
	}
	for name, rs := range map[string][]Redirect{
		"itself":      {{From: "/a", To: "/a/?x=1"}},
		"a circle":    {{From: "/a", To: "/b"}, {From: "/b", To: "/c"}, {From: "/c", To: "/a"}},
		"twice":       {{From: "/a", To: "/b"}, {From: "/a", To: "/c"}},
		"not cleaned": {{From: "/a/", To: "/b"}},
	} {
		if ValidateRedirects(rs) == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if got := (Redirect{To: "/b?x=1"}).Location("y=2"); got != "/b?x=1&y=2" {
		t.Error(got)
	}
}

func TestLoginNamesAndMessages(t *testing.T) {
	for _, s := range []string{"", "a:b", "a\nb", " a", strings.Repeat("a", 65), "\xff"} {
		if ValidateLoginUser(s) == nil {
			t.Errorf("login name %q was accepted", s)
		}
	}
	if ValidateLoginUser("سام") != nil || ValidateLoginUser("Sam Lee") != nil {
		t.Error("a normal name was refused")
	}
	if ValidatePassword("short") == nil || ValidatePassword("long enough") != nil {
		t.Error("password length")
	}
	if ValidateMessage("Back at {time}\nSorry") != nil || ValidateMessage("\x1b[31m") == nil || ValidateMessage(strings.Repeat("é", MaxMaintenance+1)) == nil {
		t.Error("message rules")
	}
}
