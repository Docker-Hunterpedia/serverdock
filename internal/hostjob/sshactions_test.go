package hostjob

import (
	"testing"
)

func TestSSHFile(t *testing.T) {
	want := sshFileHeader + "PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin no\n"
	if got := string((SSHSettings{Password: SSHOff, Root: SSHOff}).Render()); got != want {
		t.Fatalf("%q", got)
	}
	for _, p := range []string{SSHOwn, SSHOff} {
		for _, r := range []string{SSHOwn, SSHKeys, SSHOff} {
			s := SSHSettings{Password: p, Root: r}
			if got, ok := ParseSSHFile(s.Render()); !ok || got != s {
				t.Errorf("%v: %v %v", s, got, ok)
			}
			// One byte more is somebody else's file.
			if _, ok := ParseSSHFile(append(s.Render(), '\n')); ok {
				t.Errorf("%v: a changed file was taken for ours", s)
			}
		}
	}
}

func TestSSHNewSignIns(t *testing.T) {
	c := SSHChange{BootID: "aaaa-bbbb", LoadNS: 5_000_000, Before: []int{10},
		Provers: []SSHProver{{Account: "ops", Fingerprints: []string{"SHA256:ok"}}}}
	good := KeySignIn{Boot: "aaaabbbb", Mono: 6000, PID: 11, Account: "ops", Fingerprint: "SHA256:ok"}
	if p, o := newSignIns(c, []KeySignIn{good}, nowhere); p == nil || o != nil {
		t.Fatalf("%v %v", p, o)
	}
	for name, change := range map[string]func(*KeySignIn){
		"another boot":                  func(k *KeySignIn) { k.Boot = "cccc" },
		"before the reload":             func(k *KeySignIn) { k.Mono = 5000 },
		"a process of the old settings": func(k *KeySignIn) { k.PID = 10 },
	} {
		k := good
		change(&k)
		if p, o := newSignIns(c, []KeySignIn{k}, nowhere); p != nil || o != nil {
			t.Errorf("%s: %v %v", name, p, o)
		}
	}
	for name, change := range map[string]func(*KeySignIn){
		"another account": func(k *KeySignIn) { k.Account = "me" },
		"another key":     func(k *KeySignIn) { k.Fingerprint = "SHA256:no" },
	} {
		k := good
		change(&k)
		if p, o := newSignIns(c, []KeySignIn{k}, nowhere); p != nil || o == nil {
			t.Errorf("%s: %v %v", name, p, o)
		}
	}
	c.LoadNS = 0
	if p, _ := newSignIns(c, []KeySignIn{good}, nowhere); p != nil {
		t.Error("SSH was not reloaded yet, and a sign-in counted")
	}
}

func TestSSHWeakens(t *testing.T) {
	s := func(p, r string) SSHSettings { return SSHSettings{Password: p, Root: r} }
	for _, c := range []struct {
		old, next SSHSettings
		want      bool
	}{
		{s("own", "own"), s("off", "keys"), false},
		{s("off", "keys"), s("off", "off"), false},
		{s("off", "own"), s("own", "own"), true},
		{s("own", "off"), s("own", "keys"), true},
		{s("own", "keys"), s("own", "own"), true},
	} {
		if got := weakens(c.old, c.next); got != c.want {
			t.Errorf("%v to %v: %v", c.old, c.next, got)
		}
	}
}

// The record of a change keeps neither the session nor what was seen.
func TestSSHSetRecorded(t *testing.T) {
	got := Recorded(JobSSHSet, map[string]string{"password": "off", "root": "keys", "seen": testID, "session": "secret"})
	if len(got) != 2 || got["password"] != "off" || got["root"] != "keys" || !validRecorded(JobSSHSet, got) {
		t.Fatal(got)
	}
}

func nowhere(string) bool { return false }
