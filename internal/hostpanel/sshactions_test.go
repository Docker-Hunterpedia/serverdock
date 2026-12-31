package hostpanel

import (
	"context"
	"encoding/json"
	"fmt"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"net"
	"slices"
	"testing"
	"time"
)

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

// toldSSH records what the alerts are told.
type toldSSH struct{ told []string }

func (s *toldSSH) SSHGuessed(a, u string) { s.told = append(s.told, "guessed "+a+" "+u) }
func (s *toldSSH) SSHGuessedOver()        { s.told = append(s.told, "guessed over") }
func (s *toldSSH) SSHFailures(n int)      { s.told = append(s.told, fmt.Sprintf("failures %d", n)) }
func (s *toldSSH) SSHFailuresOver()       { s.told = append(s.told, "failures over") }
func (s *toldSSH) SSHUnjudged()           { s.told = append(s.told, "unjudged") }
func (s *toldSSH) SSHJudged()             { s.told = append(s.told, "judged") }
func (s *toldSSH) SSHWayFailed(n string)  { s.told = append(s.told, "way failed "+n) }
func (s *toldSSH) SSHWayFine()            { s.told = append(s.told, "way fine") }

// What is told of the sign-ins and of a way back.
func TestSSHAlertsTold(t *testing.T) {
	two := []GuessedSignIn{{Address: "198.51.100.7", Account: "deploy"}, {Address: "203.0.113.9", Account: "root"}}
	hourAgo := time.Now().Add(-time.Hour).Unix()
	for name, c := range map[string]struct {
		data    SSHSignIns
		accepts string
		want    []string
	}{
		"quiet":                  {SSHSignIns{Known: true, Judged: true, Failed: 3}, "", []string{"judged", "guessed over", "failures over"}},
		"two guessed":            {SSHSignIns{Known: true, Judged: true, Guessed: two}, "", []string{"guessed 198.51.100.7 deploy", "guessed 203.0.113.9 root", "judged", "failures over"}},
		"a flood":                {SSHSignIns{Known: true, More: true, Failed: 3}, "", []string{"unjudged"}},
		"many, passwords on":     {SSHSignIns{Known: true, Judged: true, Failed: 501}, PasswordOn, []string{"judged", "guessed over", "failures 501"}},
		"many, nobody's account": {SSHSignIns{Known: true, Judged: true, Failed: 501}, PasswordUnknown, []string{"judged", "guessed over", "failures 501"}},
		"many, passwords off":    {SSHSignIns{Known: true, Judged: true, Failed: 501}, PasswordOff, []string{"judged", "guessed over", "failures over"}},
		"no log":                 {SSHSignIns{}, "", nil},
		// A log that does not reach a day back (rotated by a flood) closes nothing.
		"a short log":              {SSHSignIns{Known: true, Judged: true, Failed: 3, Since: hourAgo}, "", nil},
		"a short log, one guessed": {SSHSignIns{Known: true, Judged: true, Guessed: two[:1], Since: hourAgo}, "", []string{"guessed 198.51.100.7 deploy"}},
		"a short log, many":        {SSHSignIns{Known: true, Judged: true, Failed: 501, Since: hourAgo}, PasswordOff, []string{"failures over"}},
	} {
		r := newRig(t)
		told := &toldSSH{}
		r.d.SSHAlerts = told
		data, err := json.Marshal(SSHData{SSH: SSHInfo{AcceptsPasswords: c.accepts, PasswordLogin: PasswordOff}})
		if err != nil {
			t.Fatal(err)
		}
		r.helper(func(_ Request, conn net.Conn) {
			_, _ = conn.Write([]byte(`{"result":{"state":"succeeded","data":` + string(data) + `}}` + "\n"))
		})
		r.d.judgeSignIns(context.Background(), c.data)
		if !slices.Equal(told.told, c.want) {
			t.Errorf("%s: %q", name, told.told)
		}
	}
	for name, c := range map[string]struct {
		p    SSHProtection
		want []string
	}{
		"fine": {SSHProtection{State: SSHReady, Listens: []string{"*:22"}}, []string{"way fine"}},
		// Where SSH listens could not be read: that it is fine is not known.
		"not seen": {SSHProtection{State: SSHReady}, nil},
		"waiting":  {SSHProtection{State: SSHWaiting}, nil},
		"failed":   {SSHProtection{State: SSHReady, Notice: SSHNoticeNoAnswer}, []string{"way failed not_answering"}},
	} {
		told := &toldSSH{}
		(&Deps{SSHAlerts: told}).judgeNotice(c.p)
		if !slices.Equal(told.told, c.want) {
			t.Errorf("%s: %q", name, told.told)
		}
	}
}
