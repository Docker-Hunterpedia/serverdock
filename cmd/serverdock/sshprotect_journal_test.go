package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// ssh.signins over what journalctl gave on a real system after a reload of sshd (the same
// test data internal/hostjob judges Keep with).
func TestReadSignInsOfARealJournal(t *testing.T) {
	for _, image := range []string{"ubuntu24.04", "debian13"} {
		b, err := os.ReadFile("../../internal/hostjob/testdata/sshd-journal-" + image + ".jsonl")
		if err != nil {
			t.Fatal(err)
		}
		head, lines := map[string]string{}, []string{}
		for l := range strings.Lines(string(b)) {
			if rest, ok := strings.CutPrefix(l, "#"); ok {
				k, v, _ := strings.Cut(strings.TrimSpace(rest), " ")
				head[k] = strings.TrimSpace(v)
				continue
			}
			lines = append(lines, strings.TrimSuffix(l, "\n"))
		}
		first, ok := parseSSHDEntry(lines[0])
		if !ok || first.at == 0 {
			t.Fatalf("%s: the first line was not read", image)
		}

		r := newJobRig(t)
		r.env.Install.Now = func() time.Time { return time.Unix(first.at+600, 0) }
		r.prog.during = func(argv []string) {
			if argv[0] != "journalctl" {
				return
			}
			out := lines
			// journalctl's own filter of the search for password sign-ins.
			if slices.ContainsFunc(argv, func(a string) bool { return strings.HasPrefix(a, "--grep=") }) {
				out = slices.DeleteFunc(slices.Clone(lines), func(l string) bool {
					return !strings.Contains(l, `"MESSAGE":"Accepted password`)
				})
			}
			r.prog.out[strings.Join(argv, " ")] = out
		}
		got, reason := readSignIns(context.Background(), r.env, nil)
		d, ok := got.(hostjob.SSHSignIns)
		if reason != "" || !ok {
			t.Fatalf("%s: %q %T", image, reason, got)
		}
		if !d.Known || d.More || d.Since != first.at || d.Failed != 2 || len(d.Guessed) != 0 ||
			len(d.Top) != 1 || d.Top[0] != (hostjob.AddressCount{Address: head["address"], Count: 2}) ||
			!slices.Equal(d.PasswordAccounts, []string{"ops"}) {
			t.Errorf("%s: %+v", image, d)
		}
		if len(d.Keys) != 2 {
			t.Fatalf("%s: %+v", image, d.Keys)
		}
		boot := strings.ReplaceAll(head["boot"], "-", "")
		for i, k := range d.Keys {
			if k.Account != "ops" || k.Fingerprint != head["fingerprint"] || k.Boot != boot || k.PID < 2 || k.Mono <= 0 || i > 0 && k.Mono <= d.Keys[0].Mono {
				t.Errorf("%s: %+v", image, k)
			}
		}
	}
}
