package push

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

const (
	dialTimeout = 5 * time.Second
	// SendTimeout bounds one request when the caller's context has no shorter end.
	SendTimeout = 15 * time.Second
	// ttl is how long the push service keeps a message for a device that is off.
	ttl = 24 * time.Hour
)

// Outcome is what became of one request. The zero value is success; the others, but Gone,
// are the values of push_subscriptions.last_error.
type Outcome string

// The outcomes.
const (
	Accepted    Outcome = ""
	Gone        Outcome = "gone"         // 404 or 410: the subscription is over, delete it
	Unreachable Outcome = "unreachable"  // no connection
	TimedOut    Outcome = "timeout"      // no answer in time; stored as unreachable
	Refused     Outcome = "refused"      // an address or a request that is not accepted
	Busy        Outcome = "busy"         // 429 or a fault of the push service
	RejectedKey Outcome = "rejected_key" // 401 or 403: the token or the key (often the clock)
)

// Sender sends messages. Its requests reach public addresses of the four push services
// only, follow no redirect and use no proxy.
type Sender struct {
	// Policy returns this host's addresses and networks, read just before the send.
	Policy    func(ctx context.Context) netpolicy.Policy
	UserAgent string
	Now       func() time.Time

	// Test hooks (zero in production). dial replaces the dialer and its policy; resolve
	// replaces the address before the policy judges it.
	dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	resolve func(addr string) string
	roots   *x509.CertPool
}

// Topic names a thread of messages on one device: a newer one replaces the older one that
// still waits. It says nothing about either.
func Topic(thread, device string) string {
	sum := sha256.Sum256([]byte(thread + "\x00" + device))
	return base64.RawURLEncoding.EncodeToString(sum[:24]) // 32 characters, the most allowed
}

// Send encrypts payload for sub and hands it to sub's push service, once. It answers an
// Outcome only: an error of the network would hold the address.
func (s *Sender) Send(ctx context.Context, key *Key, sub Subscription, topic string, payload []byte) Outcome {
	// The address is judged again, not only when it was saved.
	u, _, err := CheckEndpoint(sub.Endpoint)
	if err != nil {
		return Refused
	}
	to, err := sub.keys()
	if err != nil {
		return Refused
	}
	plain, err := pad(payload)
	if err != nil {
		return Refused
	}
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return Refused
	}
	salt := make([]byte, 16)
	_, _ = rand.Read(salt) // never fails
	body, err := encrypt(to, plain, sender, salt)
	if err != nil {
		return Refused
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	auth, err := key.authorization(u, now)
	if err != nil {
		return RejectedKey
	}
	ctx, cancel := context.WithTimeout(ctx, SendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return Refused
	}
	agent := s.UserAgent
	if agent == "" {
		agent = "ServerDock"
	}
	for k, v := range map[string]string{
		"Authorization": auth, "Content-Encoding": "aes128gcm", "Content-Type": "application/octet-stream",
		"TTL": strconv.Itoa(int(ttl / time.Second)), "Topic": topic, "Urgency": "high", "User-Agent": agent,
	} {
		req.Header.Set(k, v)
	}
	resp, err := s.client(ctx).Do(req)
	if err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() || errors.Is(err, context.DeadlineExceeded) {
			return TimedOut
		}
		return Unreachable
	}
	// The status says all; the body is not read, so a service that stalls it holds nothing up.
	_ = resp.Body.Close()
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		return Accepted
	case c == http.StatusNotFound || c == http.StatusGone:
		return Gone
	case c == http.StatusUnauthorized || c == http.StatusForbidden:
		return RejectedKey
	case c == http.StatusTooManyRequests || c >= 500:
		return Busy
	}
	return Refused
}

// prepared reads the policy now, once, for the sends of one alert: reading it asks Docker,
// and that time is not a push service's.
func (s *Sender) prepared(ctx context.Context) *Sender {
	c := *s
	if s.Policy != nil && s.dial == nil {
		p := s.Policy(ctx)
		c.Policy = func(context.Context) netpolicy.Policy { return p }
	}
	return &c
}

func (s *Sender) client(ctx context.Context) *http.Client {
	dial := s.dial
	if dial == nil {
		pol := netpolicy.Policy{}
		if s.Policy != nil {
			pol = s.Policy(ctx)
		}
		d := pol.Dialer(dialTimeout)
		dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if s.resolve != nil {
				addr = s.resolve(addr)
			}
			return d.DialContext(ctx, network, addr)
		}
	}
	tr := &http.Transport{
		Proxy:                  nil, // never an environment proxy: the policy judges the real destination
		DialContext:            dial,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.roots},
		TLSHandshakeTimeout:    dialTimeout,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 16 << 10,
		ForceAttemptHTTP2:      true, // Apple's service speaks HTTP/2 only
	}
	return &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}
