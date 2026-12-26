// Package domains holds the pure rules for domain names, Host values and uploaded
// certificates (plan 0006, D2, D11 and D16). It imports no database and no Caddy, so
// the control plane and the agent share one definition of each rule.
//
// Nothing here runs at package load. The only lazy table is the embedded Cloudflare
// Origin CA roots (origin.go), parsed on first use.
package domains

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/netip"
	"strings"

	"golang.org/x/net/idna"
)

// Limits of D16.
const (
	// MaxNameLen is the longest domain name in its ASCII form.
	MaxNameLen = 253
	// MaxLabelLen is the longest label.
	MaxLabelLen = 63
	// MaxRawName bounds the input before it reaches the IDNA tables.
	MaxRawName = 1024
	// MaxPerService and MaxTotal cap the domain rows (D16). The total counts every
	// row, the panel domain included, so proxy_apply's list never exceeds 200.
	MaxPerService = 10
	MaxTotal      = 200
)

// NameError is a refused domain name. Its text is fixed wording (never the input).
type NameError struct{ Msg string }

func (e *NameError) Error() string { return e.Msg }

func nameErr(msg string) error { return &NameError{Msg: msg} }

// Name is a validated domain name in both forms. ASCII is the only form ever
// stored, compared or sent to a CA.
type Name struct {
	ASCII   string // lowercase, no trailing dot
	Unicode string // the form people read; equal to ASCII for an ASCII-only name
}

// Differs reports whether the Unicode form is not the ASCII form.
func (n Name) Differs() bool { return n.Unicode != n.ASCII }

// Display is the Unicode form and, when it differs, the ASCII form in brackets
// (UI rule of D16).
func (n Name) Display() string {
	if n.Differs() {
		return n.Unicode + " (" + n.ASCII + ")"
	}
	return n.ASCII
}

// reservedSuffixes are names that never get a certificate from a public CA, or that
// Caddy would treat as local (D16).
var reservedSuffixes = [...]string{"localhost", "local", "internal", "test", "example", "invalid", "onion", "home.arpa"}

// PrivateEndings are the endings of names that only a private network resolves. An app may
// be served under one only with a certificate of the panel's own authority (plan 0046 G).
func PrivateEndings() []string { return []string{"internal", "home.arpa", "lan", "local"} }

// Private reports whether a stored name ends in one of PrivateEndings: no public authority
// is ever asked for it.
func Private(name string) bool {
	for _, e := range PrivateEndings() {
		if strings.HasSuffix(name, "."+e) {
			return true
		}
	}
	return false
}

// ParseName applies D16 to one domain name typed by a person or sent by a client:
// trimmed; one trailing dot removed; IDNA (UTS 46, lookup profile) to ASCII;
// lowercased; at most 253 characters; labels of 1 to 63 letters, digits and hyphens
// with no leading or trailing hyphen; at least two labels; the last label not all
// digits; no IP literal; no wildcard; not a reserved name. Refusals carry fixed text.
//
// ParseName(n.ASCII) returns n again (the fuzzer checks it).
func ParseName(raw string) (Name, error) { return parseName(raw, false) }

func parseName(raw string, private bool) (Name, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Name{}, nameErr("Enter a domain name.")
	}
	if len(s) > MaxRawName {
		return Name{}, nameErr("That domain name is too long.")
	}
	s = strings.TrimSuffix(s, ".")
	if strings.ContainsRune(s, '*') {
		return Name{}, nameErr("Wildcard names aren't supported. Add each name on its own.")
	}
	if isIPLiteral(s) {
		return Name{}, nameErr("An IP address can't be a domain name.")
	}
	ascii, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return Name{}, nameErr("That isn't a valid domain name.")
	}
	ascii = strings.ToLower(ascii)
	if msg := checkASCIIName(ascii, private && Private(ascii)); msg != "" {
		return Name{}, nameErr(msg)
	}
	uni, err := idna.Display.ToUnicode(ascii)
	if err != nil {
		return Name{}, nameErr("That isn't a valid domain name.")
	}
	// The ASCII form must be exactly what the Unicode form maps back to: no name is
	// accepted whose two forms could name different things.
	if back, err := idna.Lookup.ToASCII(uni); err != nil || strings.ToLower(back) != ascii {
		return Name{}, nameErr("That isn't a valid domain name.")
	}
	return Name{ASCII: ascii, Unicode: uni}, nil
}

// ParseDomainName reads a name an app domain may be stored or served under: a name ParseName
// takes, a private name (Private, plan 0046 G), or a wildcard, one star as the whole first label
// before a name ParseName takes (plan 0041). It
// does not guard the panel domain, a redirect target or a Host header: those use ParseName and
// NormaliseHost.
func ParseDomainName(raw string) (Name, error) {
	base, ok := strings.CutPrefix(strings.TrimSpace(raw), "*.")
	if !ok || base != strings.TrimSpace(base) {
		return parseName(raw, true)
	}
	n, err := ParseName(base) // no private wildcard
	if err != nil {
		return Name{}, err
	}
	if len(n.ASCII)+2 > MaxNameLen {
		return Name{}, nameErr("That domain name is too long or too short (at most 253 characters).")
	}
	return Name{ASCII: "*." + n.ASCII, Unicode: "*." + n.Unicode}, nil
}

// IsWildcard reports whether a stored name is a wildcard.
func IsWildcard(name string) bool { return strings.HasPrefix(name, "*.") }

// LookupName is the name to look up in DNS for a stored name: the name itself, and for a
// wildcard a random label under the star, which only the wildcard record can answer.
func LookupName(name string) string {
	base, ok := strings.CutPrefix(name, "*.")
	if !ok {
		return name
	}
	var b [6]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return "sd-" + hex.EncodeToString(b[:]) + "." + base
}

// CheckAppDomain is ParseName plus the rule that an app domain is never one of the
// current --panel-host names (D16, D4). Panel hosts are compared after
// NormaliseHost, so a differently written panel host still matches.
func CheckAppDomain(raw string, panelHosts []string) (Name, error) {
	return checkAppName(raw, panelHosts, ParseName)
}

// CheckAppDomainName is CheckAppDomain for a name that may be a wildcard (ParseDomainName). A
// wildcard is never equal to a panel host, and the proxy answers a panel host before any app.
func CheckAppDomainName(raw string, panelHosts []string) (Name, error) {
	return checkAppName(raw, panelHosts, ParseDomainName)
}

func checkAppName(raw string, panelHosts []string, parse func(string) (Name, error)) (Name, error) {
	n, err := parse(raw)
	if err != nil {
		return Name{}, err
	}
	for _, h := range panelHosts {
		// A --panel-host may be written in Unicode or as a Host value: compare both forms.
		if k, ok := NormaliseHost(h); ok && k == n.ASCII {
			return Name{}, nameErr("That name is the panel's own address. Use a different name for the app.")
		}
		if pn, err := ParseName(h); err == nil && pn.ASCII == n.ASCII {
			return Name{}, nameErr("That name is the panel's own address. Use a different name for the app.")
		}
	}
	return n, nil
}

// isIPLiteral reports whether s is an IP address, bracketed or not.
func isIPLiteral(s string) bool {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = s[1 : len(s)-1]
	}
	_, err := netip.ParseAddr(s)
	return err == nil
}

// checkASCIIName holds the rules every accepted name meets, whatever IDNA did. It
// returns the refusal text, or "".
func checkASCIIName(s string, private bool) string {
	if s == "" || len(s) > MaxNameLen {
		return "That domain name is too long or too short (at most 253 characters)."
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return "Use a full domain name with at least two parts, such as app.example.com."
	}
	for _, l := range labels {
		if l == "" || len(l) > MaxLabelLen {
			return "Each part of a domain name must be 1 to 63 characters."
		}
		if l[0] == '-' || l[len(l)-1] == '-' {
			return "A part of a domain name can't start or end with a hyphen."
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "A domain name can only use letters, digits, hyphens and dots."
			}
		}
		if len(l) >= 4 && l[2] == '-' && l[3] == '-' && !strings.HasPrefix(l, "xn--") {
			return "A part of a domain name can't have hyphens in its third and fourth place."
		}
	}
	if allDigits(labels[len(labels)-1]) {
		return "The last part of a domain name can't be only digits."
	}
	for _, suf := range reservedSuffixes {
		if private {
			break
		}
		if s == suf || strings.HasSuffix(s, "."+suf) {
			return "That name is reserved for private use or testing and can't get a public certificate."
		}
	}
	return ""
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// IsNameError reports whether err is a refused name.
func IsNameError(err error) bool {
	var ne *NameError
	return errors.As(err, &ne)
}
