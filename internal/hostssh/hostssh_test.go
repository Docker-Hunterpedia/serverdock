package hostssh

import (
	"crypto/ed25519"
	"crypto/rsa"
	"math/big"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// testKey is a key of no use: its private half is known to anyone who reads this.
var testKey, testFingerprint = keyOf(1)

func keyOf(seed byte) (line, fingerprint string) {
	s := make([]byte, ed25519.SeedSize)
	s[0] = seed
	pub, err := ssh.NewPublicKey(ed25519.NewKeyFromSeed(s).Public())
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), ssh.FingerprintSHA256(pub)
}

func rsaKey(bits uint) string {
	n := new(big.Int).Lsh(big.NewInt(1), bits-1)
	n.SetBit(n, 0, 1)
	pub, err := ssh.NewPublicKey(&rsa.PublicKey{N: n, E: 65537})
	if err != nil {
		panic(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

func TestParseNewKey(t *testing.T) {
	got, err := ParseNewKey("  " + testKey + "  me@laptop\twork\u202e  \n")
	if err != nil || got.Line != testKey+" me@laptop work" || got.Fingerprint != testFingerprint || got.Type != "ssh-ed25519" {
		t.Errorf("%+v %v", got, err)
	}
	if got, err = ParseNewKey(testKey); err != nil || got.Line != testKey {
		t.Errorf("without a name: %+v %v", got, err)
	}
	if _, err := ParseNewKey(rsaKey(2048)); err != nil {
		t.Errorf("RSA 2048: %v", err)
	}
	blob := strings.Fields(testKey)[1]
	for name, s := range map[string]string{
		"options":            `command="/bin/sh" ` + testKey,
		"an option of words": "restrict,pty " + testKey,
		"a second line":      testKey + "\n" + testKey,
		"a carriage return":  testKey + " a\rcommand=x",
		"another type word":  "ssh-rsa " + blob,
		"no type word":       "foo " + blob,
		"RSA 1024":           rsaKey(1024),
		"a security key":     "sk-ssh-ed25519@openssh.com " + blob,
		"dsa":                "ssh-dss " + blob,
		"cut":                testKey[:30],
		"a private key":      "-----BEGIN OPENSSH PRIVATE KEY-----",
		"nothing":            "",
		"too long":           testKey + " " + strings.Repeat("a", MaxNewKey),
	} {
		if _, err := ParseNewKey(s); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestParseAuthorizedKeys(t *testing.T) {
	other, otherFP := keyOf(2)
	blob := strings.Fields(testKey)[1]
	file := "# mine\n\n" + testKey + " laptop\r\n" + `  from="10.0.0.1",command="x y" ` + other + " ci\n" +
		"ssh-ed25519 broken\nfoo " + blob + "\n" + testKey
	keys, unreadable := ParseAuthorizedKeys([]byte(file))
	if len(keys) != 3 || unreadable != 2 {
		t.Fatalf("%+v, %d unreadable", keys, unreadable)
	}
	if k := keys[0]; k.Restricted || k.Fingerprint != testFingerprint || k.Name != "laptop" || file[k.Start:k.End] != testKey+" laptop\r\n" {
		t.Errorf("%+v", k)
	}
	if k := keys[1]; !k.Restricted || k.Fingerprint != otherFP || k.Name != "ci" {
		t.Errorf("%+v", k)
	}
	// The last line has no line break.
	if k := keys[2]; file[k.Start:k.End] != testKey || k.End != len(file) {
		t.Errorf("%+v", k)
	}
}

func FuzzAuthorizedKeys(f *testing.F) {
	f.Add([]byte("# c\n" + testKey + " n\n"))
	f.Add([]byte(`command="a b",no-pty ` + testKey + "\r\nssh-rsa AAAA\n\x00"))
	f.Add([]byte("\n\n\"" + testKey))
	f.Fuzz(func(t *testing.T, b []byte) {
		keys, unreadable := ParseAuthorizedKeys(b)
		last := 0
		for _, k := range keys {
			if k.Start < last || k.End <= k.Start || k.End > len(b) {
				t.Fatalf("lines overlap or leave the file: %+v", k)
			}
			last = k.End
			line := string(b[k.Start:k.End])
			if strings.Contains(strings.TrimSuffix(line, "\n"), "\n") {
				t.Fatalf("a key of more than one line: %q", line)
			}
			if !ValidFingerprint(k.Fingerprint) || strings.ContainsAny(k.Name, "\n\r\x00\x1b") {
				t.Fatalf("%+v", k)
			}
		}
		if unreadable < 0 {
			t.Fatal(unreadable)
		}
		// What may be added from a line is one line of type, key and name.
		if n, err := ParseNewKey(string(b)); err == nil {
			again, err := ParseNewKey(n.Line)
			if err != nil || again.Line != n.Line || again.Fingerprint != n.Fingerprint || strings.ContainsAny(n.Line, "\n\r") {
				t.Fatalf("%q then %+v %v", n.Line, again, err)
			}
		}
	})
}

func TestAccessValues(t *testing.T) {
	for _, c := range []struct {
		job    string
		values map[string]string
		ok     bool
	}{
		{JobKeyAdd, map[string]string{"account": "root", "key": testKey}, true},
		{JobKeyAdd, map[string]string{"account": "-x", "key": testKey}, false},
		{JobKeyAdd, map[string]string{"account": "a/b", "key": testKey}, false},
		{JobKeyAdd, map[string]string{"account": "root", "key": "restrict " + testKey}, false},
		{JobKeyAdd, map[string]string{"account": "root", "key": testKey, "file": "/etc/passwd"}, false},
		{JobKeyRemove, map[string]string{"account": "root", "fingerprint": testFingerprint}, true},
		{JobKeyRemove, map[string]string{"account": "root", "fingerprint": "SHA256:x"}, false},
		{JobTerminalSet, map[string]string{"state": "on", "account": "a", "allow_root": "no"}, true},
		{JobTerminalSet, map[string]string{"state": "off"}, true},
		{JobTerminalSet, map[string]string{"state": "off", "account": "a"}, false},
		{JobTerminalSet, map[string]string{"state": "on", "account": "a"}, false},
		{JobTerminalSet, map[string]string{"state": "on", "account": "a", "allow_root": "maybe"}, false},
		{JobFolderAdd, map[string]string{"path": "/srv/b"}, true},
		{JobFolderAdd, map[string]string{"path": "/etc"}, false},
		{JobFolderDrop, map[string]string{"path": "/srv/a b"}, false},
	} {
		_, _, err := CheckJob(Request{Job: c.job, Values: Values(c.values)})
		if (err == nil) != c.ok {
			t.Errorf("%s %v: %v", c.job, c.values, err)
		}
	}
	if _, _, err := CheckJob(Request{Job: RootReadKeys}); err == nil {
		t.Error("the read of keys is a job: it could be queued")
	}
	if _, _, err := CheckRootRead(Request{Job: JobKeyAdd}); err == nil {
		t.Error("a job is a read")
	}
}
