package hostjob

import (
	"fmt"
	"strings"
	"testing"
)

const signInFP = "SHA256:+7Mp32er4lydoNiApNjjbYQK0PA6q+yZEYhxADwBN3M"

// The name of a failed try is typed by a stranger: the address is read from the end.
func TestParseSignInAddress(t *testing.T) {
	trick := "from 192.0.2.1 port 22 ssh2"
	for msg, want := range map[string]string{
		"Failed password for root from 203.0.113.5 port 4000 ssh2":                                   "203.0.113.5:4000",
		"Failed password for invalid user " + trick + " from 198.51.100.7 port 999 ssh2":             "198.51.100.7:999",
		"Invalid user " + trick + " from 198.51.100.7 port 999":                                      "198.51.100.7:999",
		"Connection closed by invalid user " + trick + " 198.51.100.7 port 999 [preauth]":            "198.51.100.7:999",
		"Connection closed by authenticating user root 2001:db8::1 port 5 [preauth]":                 "2001:db8::1:5",
		"error: maximum authentication attempts exceeded for root from ::ffff:192.0.2.9 port 6 ssh2": "192.0.2.9:6",
		"Accepted publickey for deploy from 198.51.100.7 port 51000 ssh2: ED25519 " + signInFP:       "198.51.100.7:51000",
		"Accepted keyboard-interactive/pam for root from 198.51.100.7 port 51000 ssh2":               "198.51.100.7:51000",
		"Failed publickey for root from 198.51.100.7 port 51000 ssh2: ED25519 " + signInFP:           "198.51.100.7:51000",
		"Connection closed by 198.51.100.7 port 3 [preauth]":                                         "",
		"pam_unix(sshd:auth): authentication failure; rhost=198.51.100.7":                            "",
		"Invalid user x from nonsense port 3":                                                        "",
		"Accepted publickey for " + trick + " from 198.51.100.7 port 3 ssh2: RSA " + signInFP:        "",
		"message repeated 5 times: [ Failed password for root from 198.51.100.7 port 51000 ssh2]":    "",
		"Failed password for invalid user a ssh2: ED25519 x from 198.51.100.7 port 9 ssh2":           "198.51.100.7:9",
	} {
		ev, ok := ParseSignIn(msg)
		got := ""
		if ok {
			got = fmt.Sprintf("%s:%d", ev.Address, ev.Port)
		}
		if got != want {
			t.Errorf("%q: %q, want %q", msg, got, want)
		}
	}
}

func TestSignInCounter(t *testing.T) {
	c := NewSignInCounter()
	add := func(msg string) {
		if ev, ok := ParseSignIn(msg); ok {
			c.Add(ev, 1, 2, "b", 3)
		}
	}
	// One attempt writes several lines: one connection. One that got in is not a failure.
	add("Invalid user a from 203.0.113.1 port 1")
	add("Failed password for invalid user a from 203.0.113.1 port 1 ssh2")
	add("Connection closed by invalid user a 203.0.113.1 port 1 [preauth]")
	add("Failed publickey for root from 203.0.113.2 port 1 ssh2: ED25519 " + signInFP)
	add("Accepted publickey for root from 203.0.113.2 port 1 ssh2: ED25519 " + signInFP)
	add("Failed password for root from 127.0.0.1 port 9 ssh2")
	for i := range GuessedAfter {
		add(fmt.Sprintf("Failed password for root from 203.0.113.3 port %d ssh2", 100+i))
	}
	add("Accepted password for deploy from 203.0.113.3 port 500 ssh2")
	r := c.Result(true)
	if r.Failed != 1+GuessedAfter || len(r.Top) != 2 || r.Top[0] != (AddressCount{"203.0.113.3", GuessedAfter}) || !r.Judged || r.More {
		t.Errorf("%+v", r)
	}
	if len(r.Guessed) != 1 || r.Guessed[0] != (GuessedSignIn{"203.0.113.3", "deploy"}) || len(r.Keys) != 1 || r.Keys[0].Account != "root" {
		t.Errorf("%+v %+v", r.Guessed, r.Keys)
	}
	if r = c.Result(false); !r.More || r.Judged {
		t.Errorf("cut short: %+v", r)
	}
}

// A flood stays within its bounds and says that it could not judge.
func TestSignInCounterBounds(t *testing.T) {
	c := NewSignInCounter()
	for i := range 3 * maxSignInOpen {
		ev, ok := ParseSignIn(fmt.Sprintf("Failed password for root from 10.%d.%d.%d port 7 ssh2", i>>16, (i>>8)&255, i&255))
		if !ok {
			t.Fatal(i)
		}
		c.Add(ev, 1, 2, "b", 3)
	}
	r := c.Result(true)
	if len(c.byAddr) != maxSignInAddresses || len(c.open) > maxSignInOpen || r.Judged || r.Failed != 3*maxSignInOpen || len(r.Top) != topSignIns {
		t.Errorf("%d %d %v %d", len(c.byAddr), len(c.open), r.Judged, r.Failed)
	}
}

func BenchmarkSignIns(b *testing.B) {
	for b.Loop() {
		c := NewSignInCounter()
		for i := range 20000 {
			if ev, ok := ParseSignIn("Failed password for invalid user admin from 203.0.113.7 port 40000 ssh2"); ok {
				c.Add(ev, int64(i), 0, "b", 1)
			}
		}
	}
}

func FuzzParseSignIn(f *testing.F) {
	f.Add("Failed password for root from 203.0.113.5 port 4000 ssh2")
	f.Add("Accepted publickey for a from ::1 port 1 ssh2: ED25519 " + signInFP)
	f.Fuzz(func(t *testing.T, msg string) {
		ev, ok := ParseSignIn(msg)
		if ok && (ev.Address == "" || strings.ContainsAny(ev.Address, " %") || ev.Accepted && !ValidAccount(ev.Account)) {
			t.Errorf("%q: %+v", msg, ev)
		}
	})
}
