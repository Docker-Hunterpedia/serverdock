// Package hostssh reads SSH public keys and authorized_keys files for the server buttons
// (plan 0049 D8). Only the panel's program links it: hostjob, which the agent and
// serverdock-host link too, has no SSH library. Linking it is what lets the job
// "sshkeys.add" pass hostjob's table; without it that job is refused.
package hostssh

import (
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob" // one vocabulary, split only by what it links
)

func init() {
	SetNewKeyCheck(func(s string) bool {
		_, err := ParseNewKey(s)
		return err == nil
	})
}

// NewKey is a public key that may be added.
type NewKey struct {
	// Line is what is written: type, key and the cleaned name, nothing else.
	Line        string
	Type        string
	Fingerprint string
}

// addable are the types of key that are added (D8).
var addable = []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "ssh-rsa"}

// knownTypes are the types that a line of a file may begin with.
var knownTypes = append([]string{"ssh-dss", "sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com"}, addable...)

var errKey = errors.New("not a public key that can be added: one line of an Ed25519, ECDSA or RSA (2048 bits or more) key, without options")

// plainKey reads "type base64 [comment]": the type word must be the key's own type, so that
// nothing that sshd would take as options passes for a key without them.
func plainKey(line string) (key ssh.PublicKey, comment string, ok bool) {
	f := strings.Fields(line)
	if len(f) < 2 || !slices.Contains(knownTypes, f[0]) {
		return nil, "", false
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, "", false
	}
	key, err = ssh.ParsePublicKey(blob)
	if err != nil || key.Type() != f[0] {
		return nil, "", false
	}
	return key, strings.Join(f[2:], " "), true
}

func rsaBits(key ssh.PublicKey) int {
	if c, ok := key.(ssh.CryptoPublicKey); ok {
		if k, ok := c.CryptoPublicKey().(*rsa.PublicKey); ok {
			return k.N.BitLen()
		}
	}
	return 0
}

// KeyName is a key's comment as it may be written and shown.
func KeyName(s string) string { return strings.TrimSpace(Clean(s, MaxKeyName)) }

// ParseNewKey reads a key that is to be added. Options and a second line are refused.
func ParseNewKey(s string) (NewKey, error) {
	if len(s) > MaxNewKey || !utf8.ValidString(s) {
		return NewKey{}, errKey
	}
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "\n\r\x00") {
		return NewKey{}, errKey
	}
	key, comment, ok := plainKey(s)
	if !ok || !slices.Contains(addable, key.Type()) || key.Type() == "ssh-rsa" && rsaBits(key) < MinRSABits {
		return NewKey{}, errKey
	}
	// Written again from the key, so that only what was understood is in the line.
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if name := KeyName(comment); name != "" {
		line += " " + name
	}
	return NewKey{Line: line, Type: key.Type(), Fingerprint: ssh.FingerprintSHA256(key)}, nil
}

// KeyLine is one key of an authorized_keys file.
type KeyLine struct {
	// Start and End are the line's bytes in the file, its line break included.
	Start int `json:"-"`
	End   int `json:"-"`

	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name,omitempty"`
	// Restricted: the line has options.
	Restricted bool `json:"restricted,omitempty"`
	Bits       int  `json:"bits,omitempty"`
}

// ParseAuthorizedKeys reads a file line by line. unreadable counts the lines that are
// neither empty, a comment nor a key that is understood; they are kept as they are.
func ParseAuthorizedKeys(b []byte) (keys []KeyLine, unreadable int) {
	for start := 0; start < len(b); {
		end := len(b)
		if i := slices.Index(b[start:], '\n'); i >= 0 {
			end = start + i + 1
		}
		k := KeyLine{Start: start, End: end}
		line := strings.TrimLeft(strings.TrimRight(string(b[start:end]), "\r\n"), " \t")
		start = end
		if line == "" || line[0] == '#' {
			continue
		}
		key, comment, ok := plainKey(line)
		if !ok {
			first := strings.Fields(line)
			// A line that begins with a type and is no key of it is broken, not restricted.
			if len(first) == 0 || slices.Contains(knownTypes, first[0]) {
				unreadable++
				continue
			}
			var options []string
			var err error
			var rest []byte
			key, comment, options, rest, err = ssh.ParseAuthorizedKey([]byte(line))
			if err != nil || len(options) == 0 || len(rest) != 0 {
				unreadable++
				continue
			}
			k.Restricted = true
		}
		k.Type, k.Fingerprint, k.Name, k.Bits = key.Type(), ssh.FingerprintSHA256(key), KeyName(comment), rsaBits(key)
		keys = append(keys, k)
	}
	return keys, unreadable
}
