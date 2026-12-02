package domains

import (
	"errors"
	"strings"
)

// MaxEmail is the longest ACME contact address (RFC 5321 path limit).
const MaxEmail = 254

// ErrEmail is a refused ACME contact e-mail. Its text is fixed wording: the input is
// never echoed (it may be an attempt to smuggle a Caddy placeholder, D9).
var ErrEmail = errors.New("Enter one plain e-mail address, such as admin@example.org: letters, digits and . _ + - before the @, an ASCII domain name after it, at most 254 characters.")

// CheckEmail is the strict e-mail of D9 (a): a single ASCII addr-spec of at most 254
// characters, with no CR or LF, no braces (Caddy expands {file.*} and {env.*} in the
// e-mail, E2), no display name, no comment, no quoted string and no second address. It
// is narrower than RFC 5322 on purpose: the local part may use letters, digits and
// . _ + - only, so nothing that means something in a mailto: URL ("?", "%") or in a
// Caddy placeholder ("{", "}") can pass. The domain part is a name in its ASCII form
// that D16 accepts. The empty string is not an e-mail: callers treat it as "none".
//
// It returns the address with its domain part lowercased.
func CheckEmail(s string) (string, error) {
	if s == "" || len(s) > MaxEmail {
		return "", ErrEmail
	}
	at := strings.IndexByte(s, '@')
	if at < 1 || at != strings.LastIndexByte(s, '@') {
		return "", ErrEmail
	}
	local, domain := s[:at], s[at+1:]
	if len(local) > 64 || local[0] == '.' || local[len(local)-1] == '.' || strings.Contains(local, "..") {
		return "", ErrEmail
	}
	for i := 0; i < len(local); i++ {
		c := local[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == '+', c == '-':
		default:
			return "", ErrEmail
		}
	}
	for i := 0; i < len(domain); i++ { // ASCII letters, digits, hyphen and dot only
		c := domain[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.':
		default:
			return "", ErrEmail
		}
	}
	if domain == "" || domain[0] == '.' || domain[len(domain)-1] == '.' {
		return "", ErrEmail
	}
	n, err := ParseName(domain)
	if err != nil || n.ASCII != strings.ToLower(domain) {
		return "", ErrEmail
	}
	return local + "@" + n.ASCII, nil
}
