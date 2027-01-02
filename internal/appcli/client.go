package appcli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

const (
	requestBound = 90 * time.Second
	maxAnswer    = 8 << 20
)

var errPin = errors.New("the panel's certificate is not the one you accepted at sign-in. If it was replaced on purpose, sign in again; if not, someone may be between you and the panel")

// tlsConfig trusts the system's authorities, or, with a pin, exactly one certificate.
func tlsConfig(pin string) (*tls.Config, error) {
	if pin == "" {
		return &tls.Config{MinVersion: tls.VersionTLS12}, nil
	}
	want, err := pki.ParseFingerprint(pin)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The usual check can't pass for the panel's own certificate. VerifyConnection takes its
		// place, and runs on resumed sessions too.
		InsecureSkipVerify: true, //nolint:gosec // replaced by VerifyConnection below
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 || pki.DigestOf(cs.PeerCertificates[0].Raw) != want {
				return errPin
			}
			return nil
		},
	}, nil
}

// client calls the actions of one panel.
type client struct {
	p    profile
	http *http.Client
}

func newClient(p profile) (*client, error) {
	tc, err := tlsConfig(p.Pin)
	if err != nil {
		return nil, err
	}
	return &client{p: p, http: &http.Client{
		Timeout:   requestBound,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: tc, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second, IdleConnTimeout: 90 * time.Second},
		// Never followed: Go would send the token along to another port of the same host.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

// apiError is a refusal in the panel's own words.
type apiError struct {
	Status  int
	Code    string
	Message string
	// Service and Public are set on a refusal by a deploy lock: the app, and the words that
	// hold neither the reason nor who locked it.
	Service, Public string
}

func (e *apiError) Error() string { return e.Message }

// passing reports an error that may be gone in a moment: the panel restarts, or the network
// is away. Only reads are tried again.
func passing(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status == http.StatusBadGateway || ae.Status == http.StatusServiceUnavailable || ae.Status == http.StatusGatewayTimeout || ae.Status == http.StatusTooManyRequests
	}
	var ue *url.Error
	return errors.As(err, &ue) && !untrusted(err) && !errors.Is(err, errPin) && !errors.Is(err, context.Canceled)
}

// untrusted reports a certificate the system does not trust.
func untrusted(err error) bool {
	var cv *tls.CertificateVerificationError
	return errors.As(err, &cv)
}

// call runs an action and decodes its data into out (nil: the data is dropped).
func (c *client) call(ctx context.Context, action string, in, out any) error {
	raw, err := c.raw(ctx, action, in)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errAnswer
	}
	return nil
}

func (c *client) raw(ctx context.Context, action string, in any) (json.RawMessage, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.p.URL+"/api/v1/actions/"+url.PathEscape(action), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.p.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		return nil, &apiError{Status: resp.StatusCode, Code: "redirect", Message: c.p.URL + " sends its visitors to another address. The token was not sent there; sign in to the panel's own address"}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxAnswer {
		return nil, errors.New("the panel's answer is too large")
	}
	var env struct {
		Data    json.RawMessage `json:"data"`
		Service string          `json:"service"`
		Public  string          `json:"public"`
		Error   *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	jerr := json.Unmarshal(b, &env)
	switch {
	case jerr == nil && env.Error != nil:
		return nil, &apiError{Status: resp.StatusCode, Code: env.Error.Code, Message: agent.CleanLogText(env.Error.Message, 2048),
			Service: agent.CleanText(env.Service, 200), Public: agent.CleanText(env.Public, 200)}
	case jerr != nil || resp.StatusCode != http.StatusOK:
		return nil, &apiError{Status: resp.StatusCode, Code: "not_a_panel", Message: fmt.Sprintf("%s did not answer like a ServerDock panel (HTTP %d)", c.p.URL, resp.StatusCode)}
	}
	return env.Data, nil
}

var errSeen = errors.New("seen")

// probe connects to the panel and sends nothing. It returns nil when the system trusts the
// panel's certificate, and otherwise the certificate, for a person to compare.
func probe(ctx context.Context, base string) (*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Reached only when the usual check passed; it ends the connection before a request.
		VerifyConnection: func(tls.ConnectionState) error { return errSeen },
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/", nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err == nil {
		resp.Body.Close()
		return nil, errors.New("the panel did not use TLS")
	}
	var cv *tls.CertificateVerificationError
	switch {
	case errors.Is(err, errSeen):
		return nil, nil
	case errors.As(err, &cv) && len(cv.UnverifiedCertificates) > 0:
		return cv.UnverifiedCertificates[0], nil
	}
	return nil, err
}
