// Package push sends Web Push messages: the panel's own key (VAPID, RFC 8292), the
// encryption for one browser (RFC 8291) and the request to its push service (RFC 8030),
// on the standard library (plan 0047, track E).
package push

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

// MaxEndpoint is the longest address of a subscription.
const MaxEndpoint = 1024

// The push services, as push_subscriptions.provider stores them.
const (
	Google    = "google"
	Apple     = "apple"
	Mozilla   = "mozilla"
	Microsoft = "microsoft"
)

// Subscription is what a browser gave for push messages. Whoever has the address can use
// it, so it is a secret: it prints as nothing, and it is stored sealed as this JSON
// object of plain strings.
type Subscription struct {
	Endpoint string `json:"endpoint" sd:"secret"`
	P256DH   string `json:"p256dh" sd:"secret"` // the browser's public key, base64url
	Auth     string `json:"auth" sd:"secret"`   // the browser's authentication secret, base64url
}

// Format keeps the address and keys out of logs and errors, whatever the verb.
func (Subscription) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte("[subscription]")) }

// ProviderOf is the push service that serves host. The list is closed: the panel calls an
// address that a browser gave it, so it calls only the four browser vendors' services.
func ProviderOf(host string) (string, bool) {
	switch {
	case host == "fcm.googleapis.com":
		return Google, true
	case host == "updates.push.services.mozilla.com":
		return Mozilla, true
	case strings.HasSuffix(host, ".push.apple.com"):
		return Apple, true
	case strings.HasSuffix(host, ".notify.windows.com"):
		return Microsoft, true
	}
	return "", false
}

// CheckEndpoint judges a subscription's address and answers its parts and its provider.
// Its errors name at most the host, never the rest of the address.
func CheckEndpoint(endpoint string) (*url.URL, string, error) {
	if len(endpoint) > MaxEndpoint {
		return nil, "", errors.New("endpoint: longer than 1,024 bytes")
	}
	// Printable ASCII only, so that what is judged here is what is dialed.
	for i := 0; i < len(endpoint); i++ {
		if endpoint[i] <= ' ' || endpoint[i] >= 0x7f {
			return nil, "", errors.New("endpoint: not an address")
		}
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Fragment != "" {
		return nil, "", errors.New("endpoint: an https address")
	}
	if u.User != nil {
		return nil, "", errors.New("endpoint: no user name in the address")
	}
	if p := u.Port(); (p != "" && p != "443") || strings.HasSuffix(u.Host, ":") {
		return nil, "", errors.New("endpoint: port 443 only")
	}
	host := u.Hostname()
	if !hostname(host) {
		return nil, "", errors.New("endpoint: not a host name")
	}
	provider, ok := ProviderOf(host)
	if !ok {
		return nil, "", fmt.Errorf("endpoint: %s is not a push service ServerDock knows", host)
	}
	return u, provider, nil
}

// hostname: lowercase labels of letters, digits and hyphens, none empty.
func hostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, label := range strings.Split(h, ".") {
		if label == "" {
			return false
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return false
			}
		}
	}
	return true
}

// keys are the subscription's decoded keys.
type keys struct {
	public *ecdh.PublicKey
	auth   []byte
}

func (s Subscription) keys() (keys, error) {
	raw, err := decode(s.P256DH)
	if err != nil || len(raw) != 65 {
		return keys{}, errors.New("p256dh: a P-256 public key of 65 bytes, base64url")
	}
	pub, err := ecdh.P256().NewPublicKey(raw) // refuses a point that is not on the curve
	if err != nil {
		return keys{}, errors.New("p256dh: not a point of the curve P-256")
	}
	auth, err := decode(s.Auth)
	if err != nil || len(auth) != 16 {
		return keys{}, errors.New("auth: 16 bytes, base64url")
	}
	return keys{pub, auth}, nil
}

// decode takes base64url with or without padding.
func decode(s string) ([]byte, error) {
	if len(s) > 128 {
		return nil, errors.New("too long")
	}
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// Check judges everything a browser gave and answers the provider.
func (s Subscription) Check() (string, error) {
	_, provider, err := CheckEndpoint(s.Endpoint)
	if err != nil {
		return "", err
	}
	if _, err := s.keys(); err != nil {
		return "", err
	}
	return provider, nil
}

// LogValue does the same for a structured log, whose JSON form would otherwise spell the
// fields out. A struct that holds a Subscription is never logged.
func (Subscription) LogValue() slog.Value { return slog.StringValue("[subscription]") }

// Marshal is the plaintext that is sealed into push_subscriptions.sub_enc.
func (s Subscription) Marshal() []byte {
	b, _ := json.Marshal(s) // three strings
	return b
}
