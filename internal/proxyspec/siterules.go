package proxyspec

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The site rules of one app (plan 0037): maintenance mode, logins and path redirects. They
// are table values like an upstream: a change swaps the proxy's table and loads no config,
// and no rule text ever reaches Caddy's JSON (so braces are ordinary text here).

// Limits of one app's rules. MaxRulesBytes bounds all the rules one proxy_apply carries, so
// that they fit its request line beside the longest domain list.
const (
	MaxLogins      = 20
	MaxRedirects   = 50
	MaxLoginUser   = 64
	MinPassword    = 8
	MaxPassword    = 256
	MaxPath        = 512
	MaxMaintenance = 500 // characters
	MaxRulesBytes  = 24 << 10
)

// SiteRules is the rules of one app. The zero value has none.
type SiteRules struct {
	// Maintenance answers every request with 503 and Message; the app keeps running.
	Maintenance bool   `json:"maintenance,omitempty"`
	Message     string `json:"message,omitempty"`
	// Logins protect the app: not empty means a visitor must sign in as one of them.
	Logins    []Login    `json:"logins,omitempty"`
	Redirects []Redirect `json:"redirects,omitempty"`
}

// Login is one person's name and the hash of their password (HashPassword).
type Login struct {
	User string `json:"user"`
	Hash string `json:"hash"`
}

// Redirect sends one exact path elsewhere. To is a path of the same site or a whole
// http(s) address; the visitor's query is kept.
type Redirect struct {
	From      string `json:"from"`
	To        string `json:"to"`
	Permanent bool   `json:"permanent,omitempty"`
}

// HostRedirect sends every request for a domain to another name, path and query kept.
type HostRedirect struct {
	Host      string `json:"host"`
	Permanent bool   `json:"permanent,omitempty"`
}

// Empty reports whether e has no rule.
func (e SiteRules) Empty() bool { return !e.Maintenance && len(e.Logins) == 0 && len(e.Redirects) == 0 }

// Validate checks one app's rules as proxy_apply does. No error text holds a hash.
func (e SiteRules) Validate() error {
	if err := ValidateMessage(e.Message); err != nil {
		return err
	}
	if len(e.Logins) > MaxLogins {
		return fmt.Errorf("at most %d logins", MaxLogins)
	}
	users := map[string]bool{}
	for _, l := range e.Logins {
		if err := ValidateLoginUser(l.User); err != nil {
			return err
		}
		if users[l.User] {
			return errors.New("a login appears twice")
		}
		users[l.User] = true
		if _, err := parseHash(l.Hash); err != nil {
			return err
		}
	}
	return ValidateRedirects(e.Redirects)
}

// ValidateMessage checks the text of the maintenance page (plain text, shown escaped).
func ValidateMessage(s string) error {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxMaintenance {
		return fmt.Errorf("the message is over %d characters", MaxMaintenance)
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' {
			return errors.New("the message holds a control character")
		}
	}
	return nil
}

// ValidateLoginUser: printable text with no colon (HTTP Basic splits on the first one).
func ValidateLoginUser(s string) error {
	if s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > MaxLoginUser {
		return fmt.Errorf("a login name has 1 to %d characters", MaxLoginUser)
	}
	for _, r := range s {
		if r == ':' || !unicode.IsPrint(r) {
			return errors.New("a login name can't hold a colon or a control character")
		}
	}
	if strings.TrimSpace(s) != s {
		return errors.New("a login name can't start or end with a space")
	}
	return nil
}

// ValidatePassword checks a new password.
func ValidatePassword(s string) error {
	if len(s) < MinPassword || len(s) > MaxPassword || !utf8.ValidString(s) {
		return fmt.Errorf("a password has %d to %d characters", MinPassword, MaxPassword)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return errors.New("a password can't hold a control character")
		}
	}
	return nil
}

// CleanFrom is the stored form of a redirect's path: decoded, no slash at the end (both
// forms match) except for "/" itself.
func CleanFrom(s string) (string, error) {
	u, err := parsePath(s)
	if err != nil {
		return "", err
	}
	if u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("the old path can't hold a question mark")
	}
	return trimSlash(u.Path), nil
}

func trimSlash(p string) string {
	if t := strings.TrimRight(p, "/"); t != "" {
		return t
	}
	return "/"
}

func parsePath(s string) (*url.URL, error) {
	if !strings.HasPrefix(s, "/") || strings.HasPrefix(s, "//") {
		return nil, errors.New("a path starts with one slash, such as /old-page")
	}
	return parseTarget(s)
}

func parseTarget(s string) (*url.URL, error) {
	if len(s) > MaxPath {
		return nil, fmt.Errorf("an address is over %d characters", MaxPath)
	}
	for _, r := range s {
		if r <= ' ' || r == 0x7f || r == '\\' || r == '#' || r == utf8.RuneError {
			return nil, errors.New("an address can't hold a space, a backslash, a # or a control character")
		}
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil, errors.New("this is not a valid address")
	}
	for _, r := range u.Path {
		if r < ' ' || r == 0x7f || r == '\\' {
			return nil, errors.New("an address can't hold a control character")
		}
	}
	return u, nil
}

// ValidateTo checks where a redirect goes: a path, or an http(s) address with a host.
func ValidateTo(s string) error {
	if strings.HasPrefix(s, "/") {
		_, err := parsePath(s)
		return err
	}
	u, err := parseTarget(s)
	if err != nil {
		return err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return errors.New("the new address is a path such as /new-page, or a whole address that starts with https://")
	}
	return nil
}

// ValidateRedirects checks a list: each From in its stored form and once, valid targets, and
// no chain of paths that comes back to where it started.
func ValidateRedirects(rs []Redirect) error {
	if len(rs) > MaxRedirects {
		return fmt.Errorf("at most %d redirects", MaxRedirects)
	}
	next := map[string]string{}
	for _, r := range rs {
		if r.From == "" || r.From[0] != '/' || len(r.From) > MaxPath || trimSlash(r.From) != r.From || !utf8.ValidString(r.From) {
			return errors.New("a redirect's path is not in its stored form")
		}
		if _, ok := next[r.From]; ok {
			return fmt.Errorf("the path %q is redirected twice", clip(r.From))
		}
		if err := ValidateTo(r.To); err != nil {
			return err
		}
		next[r.From] = ""
		if u, err := url.Parse(r.To); err == nil && u.Host == "" {
			next[r.From] = trimSlash(u.Path)
		}
	}
	for from := range next {
		at := from
		for range next {
			to, ok := next[at]
			if !ok || to == "" {
				break
			}
			if to == from {
				return fmt.Errorf("the redirect of %q comes back to itself", clip(from))
			}
			at = to
		}
	}
	return nil
}

// Location is where r sends a request with this raw query.
func (r Redirect) Location(rawQuery string) string {
	if rawQuery == "" {
		return r.To
	}
	if strings.Contains(r.To, "?") {
		return r.To + "&" + rawQuery
	}
	return r.To + "?" + rawQuery
}

// ---- password hashes ----

// The proxy checks a password on a visitor's request, on servers with 1 GB of memory, so
// the hash costs time and no memory: PBKDF2-HMAC-SHA256 with OWASP's 600,000 rounds, from
// the standard library (argon2id, which the panel's own sign-in uses, takes 19 MiB a try).
const (
	hashScheme = "pbkdf2-sha256"
	hashRounds = 600_000
	minRounds  = 100_000
	maxRounds  = 2_000_000
	saltLen    = 16
	keyLen     = 32
)

// PasswordHash is a parsed hash.
type PasswordHash struct {
	rounds    int
	salt, key []byte
}

// HashPassword returns "pbkdf2-sha256$<rounds>$<salt>$<key>" with a new random salt.
func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, hashRounds, keyLen)
	if err != nil {
		return "", err
	}
	b := base64.RawStdEncoding
	return hashScheme + "$" + strconv.Itoa(hashRounds) + "$" + b.EncodeToString(salt) + "$" + b.EncodeToString(key), nil
}

func parseHash(s string) (PasswordHash, error) {
	bad := errors.New("a login's password hash is not valid")
	p := strings.Split(s, "$")
	if len(p) != 4 || p[0] != hashScheme {
		return PasswordHash{}, bad
	}
	n, err := strconv.Atoi(p[1])
	if err != nil || n < minRounds || n > maxRounds || strconv.Itoa(n) != p[1] {
		return PasswordHash{}, bad
	}
	b := base64.RawStdEncoding.Strict()
	salt, err1 := b.DecodeString(p[2])
	key, err2 := b.DecodeString(p[3])
	if err1 != nil || err2 != nil || len(salt) != saltLen || len(key) != keyLen {
		return PasswordHash{}, bad
	}
	return PasswordHash{rounds: n, salt: salt, key: key}, nil
}

// CheckPassword reports whether password matches hash; a bad hash matches nothing.
func CheckPassword(hash, password string) bool {
	h, err := parseHash(hash)
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, h.salt, h.rounds, keyLen)
	return err == nil && subtle.ConstantTimeCompare(got, h.key) == 1
}

// DummyHash is checked for a name nobody has, so that it takes as long as a wrong password.
// Its key is all zero bytes, which no known password gives.
var DummyHash = hashScheme + "$" + strconv.Itoa(hashRounds) + "$" + strings.Repeat("A", 22) + "$" + strings.Repeat("A", 43)
