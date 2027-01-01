package hostpanel

import (
	"encoding/json"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"testing"
)

// journal is what journalctl gave after a real reload of sshd (testdata/, captured in the
// system containers): a key sign-in before the reload, and after it a key sign-in, a password
// sign-in, an unknown name and a wrong key. The "#" lines say what the reload saw.
type journal struct {
	head    map[string]string
	signIns SSHSignIns
}

func readJournal(t *testing.T, image string) journal {
	t.Helper()
	b, err := os.ReadFile("../hostjob/testdata/sshd-journal-" + image + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	j := journal{head: map[string]string{}}
	count := NewSignInCounter()
	for line := range strings.Lines(string(b)) {
		if rest, ok := strings.CutPrefix(line, "#"); ok {
			k, v, _ := strings.Cut(strings.TrimSpace(rest), " ")
			j.head[k] = strings.TrimSpace(v)
			continue
		}
		var e struct {
			Message string `json:"MESSAGE"`
			PID     string `json:"_PID"`
			Boot    string `json:"_BOOT_ID"`
			Mono    string `json:"__MONOTONIC_TIMESTAMP"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		if ev, ok := ParseSignIn(e.Message); ok {
			pid, _ := strconv.Atoi(e.PID)
			mono, _ := strconv.ParseInt(e.Mono, 10, 64)
			count.Add(ev, 1, mono, e.Boot, pid)
		}
	}
	j.signIns = count.Result(true)
	return j
}

// change is the change that waited when the journal was written.
func (j journal) change(t *testing.T) SSHChange {
	t.Helper()
	load, err := strconv.ParseInt(j.head["load"], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	before := []int{}
	for _, p := range strings.Fields(j.head["before"]) {
		n, _ := strconv.Atoi(p)
		before = append(before, n)
	}
	return SSHChange{Format: SSHFormat, ID: testID, BootID: j.head["boot"], Session: "sess", LoadNS: load, Before: before,
		New: SSHSettings{Password: SSHOff, Root: SSHOwn}, Old: SSHSettings{Password: SSHOwn, Root: SSHOwn},
		Active:  []string{"ssh.service"},
		Provers: []SSHProver{{Account: "ops", Fingerprints: []string{j.head["fingerprint"]}}}}
}

var journalImages = []string{"ubuntu24.04", "debian13"}

// Keep "after a sign-in" passes only when the journal has one that began after the reload.
func TestSSHKeepAfterSignInOfTheJournal(t *testing.T) {
	for _, image := range journalImages {
		j := readJournal(t, image)
		c := j.change(t)
		if len(j.signIns.Keys) != 2 || j.signIns.Failed != 2 {
			t.Fatalf("%s: %d key sign-ins, %d failed", image, len(j.signIns.Keys), j.signIns.Failed)
		}
		proof, other := newSignIns(c, j.signIns.Keys, nowhere)
		if proof == nil || other != nil || proof.PID != j.signIns.Keys[1].PID || proof.Account != "ops" {
			t.Fatalf("%s: proof %+v, other %+v", image, proof, other)
		}
		if p, o := newSignIns(c, j.signIns.Keys[:1], nowhere); p != nil || o != nil {
			t.Errorf("%s: the sign-in before the reload counted: %+v %+v", image, p, o)
		}

		for name, seen := range map[string]SSHSignIns{"after": j.signIns, "only before": {Known: true, Keys: j.signIns.Keys[:1]}} {
			r := newRig(t)
			r.d.OwnNetworks = func() ([]netip.Prefix, error) { return nil, nil }
			r.boot(c.BootID)
			state, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			r.file(SSHChangeFile, string(state))
			var kept []Request
			data, err := json.Marshal(seen)
			if err != nil {
				t.Fatal(err)
			}
			r.helper(func(req Request, conn net.Conn) {
				out := `{"result":{"state":"succeeded"}}`
				switch req.Job {
				case ReadSignIns:
					out = `{"result":{"state":"succeeded","data":` + string(data) + `}}`
				case QuickSSHKeep:
					kept = append(kept, req)
				}
				_, _ = conn.Write([]byte(out + "\n"))
			})
			r.d.ReadSocket = r.d.Socket
			_, err = invoke(t, r, registry(t, r.d), ActionSSHKeep, `{"id":"`+testID+`","proof":"signin"}`)
			if name == "after" {
				if err != nil || len(kept) != 1 || string(kept[0].Values["proof"]) != `"`+ProofSignIn+`"` || string(kept[0].Values["session"]) != `"sess"` || string(kept[0].Values["id"]) != `"`+testID+`"` {
					t.Errorf("%s, %s: %v %v", image, name, err, kept)
				}
				continue
			}
			if err == nil || err.Error() != TextSSHNoSignIn || len(kept) != 0 {
				t.Errorf("%s, %s: %v %v", image, name, err, kept)
			}
		}
	}
}
