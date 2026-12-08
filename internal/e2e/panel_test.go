package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The panel's HTTPS API, as the spike's smoke client used it (spike/m7a/smoke): setup with a token, sign-in with a
// password and a TOTP code, and the actions the scenarios need. The panel's own certificate is self-signed, so the
// client does not verify it. The test account's password is for a server that is removed again.

const (
	panelAddr = "127.0.0.1:443"
	adminUser = "admin"
	adminPass = "correct horse battery staple e2e" // a throw-away server only
	project   = "e2e"
)

// account is the administrator the scenarios create: the password and the TOTP seed, and the last code step used
// (a code is never accepted twice, so the next sign-in needs a later step).
type account struct {
	User, Pass, Secret string
	mu                 sync.Mutex
	last               int64
}

func totpAt(secret string, step int64) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	o := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[o:o+4])&0x7fffffff)%1000000), nil
}

// nextCode returns a code for a step later than any used before: this step when it is free, else the next one
// (the server accepts one step ahead), else it waits for the clock.
func (a *account) nextCode() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		now := time.Now().Unix() / 30
		step := int64(0)
		switch {
		case now > a.last:
			step = now
		case now+1 > a.last:
			step = now + 1
		default:
			time.Sleep(2 * time.Second)
			continue
		}
		a.last = step
		return totpAt(a.Secret, step)
	}
}

type panel struct {
	hc   *http.Client
	csrf string
	acc  *account
	// recovery holds the recovery codes setup/complete returned. They are secrets: the scenario registers them
	// (host.registerSecrets) so none may appear in a printed line, the journal or a support bundle.
	recovery []string
}

func newPanel(acc *account) *panel {
	jar, _ := cookiejar.New(nil)
	return &panel{acc: acc, hc: &http.Client{Timeout: 45 * time.Second, Jar: jar,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}}
}

type apiError struct {
	Status int
	Code   string
	Msg    string
}

func (e *apiError) Error() string { return fmt.Sprintf("%d %s: %s", e.Status, e.Code, e.Msg) }

func (p *panel) do(method, path string, in, out any, unwrap bool) error {
	var body io.Reader = http.NoBody
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "https://"+panelAddr+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://"+panelAddr)
	if p.csrf != "" {
		req.Header.Set("X-SD-CSRF", p.csrf)
	}
	resp, err := p.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return &apiError{resp.StatusCode, e.Error.Code, e.Error.Message}
	}
	if out == nil {
		return nil
	}
	if unwrap {
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		if json.Unmarshal(b, &env) == nil && env.Data != nil {
			b = env.Data
		}
	}
	return json.Unmarshal(b, out)
}

func (p *panel) action(name string, in, out any) error {
	if in == nil {
		in = map[string]any{}
	}
	return p.do("POST", "/api/v1/actions/"+name, in, out, true)
}

// setupRequired asks the one unauthenticated question: does the panel still wait for its first administrator?
func (p *panel) setupRequired() (bool, error) {
	var out struct {
		Required bool `json:"setup_required"`
	}
	err := p.do("GET", "/api/v1/setup/status", nil, &out, false)
	return out.Required, err
}

// setup creates the first administrator with the setup token.
func (p *panel) setup(token string) error {
	var en struct {
		Secret       string `json:"secret"`
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := p.do("POST", "/api/v1/setup/enroll", map[string]string{"token": token, "username": adminUser}, &en, false); err != nil {
		return fmt.Errorf("setup/enroll: %w", err)
	}
	p.acc.User, p.acc.Pass, p.acc.Secret = adminUser, adminPass, en.Secret
	code, err := p.acc.nextCode()
	if err != nil {
		return err
	}
	var done struct {
		CSRF     string   `json:"csrf"`
		Recovery []string `json:"recovery_codes"`
	}
	if err := p.do("POST", "/api/v1/setup/complete", map[string]string{"token": token, "enrollment_id": en.EnrollmentID,
		"username": adminUser, "password": adminPass, "code": code}, &done, false); err != nil {
		return fmt.Errorf("setup/complete: %w", err)
	}
	if done.CSRF == "" {
		return errors.New("setup/complete returned no session")
	}
	p.csrf = done.CSRF
	p.recovery = done.Recovery
	time.Sleep(2 * time.Second) // a job refuses a tie with the credential change second
	return nil
}

// login signs in with the password and a fresh TOTP code.
func (p *panel) login() error {
	var l struct {
		TwoFactor bool `json:"two_factor_required"`
	}
	if err := p.do("POST", "/api/v1/auth/login", map[string]string{"username": p.acc.User, "password": p.acc.Pass}, &l, false); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	if !l.TwoFactor {
		return errors.New("login: the panel did not ask for the second factor")
	}
	code, err := p.acc.nextCode()
	if err != nil {
		return err
	}
	var out struct {
		CSRF string `json:"csrf"`
	}
	if err := p.do("POST", "/api/v1/auth/2fa", map[string]string{"code": code}, &out, false); err != nil {
		return fmt.Errorf("2fa: %w", err)
	}
	p.csrf = out.CSRF
	return nil
}

// reauth makes the session fresh for the actions that need a step-up.
func (p *panel) reauth() error {
	code, err := p.acc.nextCode()
	if err != nil {
		return err
	}
	return p.do("POST", "/api/v1/auth/reauth", map[string]string{"code": code}, nil, false)
}

type deployRef struct {
	Service string `json:"service"`
	Deploy  int    `json:"deploy"`
	Job     int    `json:"job"`
}

func (p *panel) waitDeploy(ref deployRef, limit time.Duration) error {
	end := time.Now().Add(limit)
	for {
		var out struct {
			Deploy struct{ Status, Stage, Reason string } `json:"deploy"`
		}
		if err := p.action("deploys.get", map[string]any{"service": ref.Service, "number": ref.Deploy}, &out); err != nil {
			return err
		}
		switch out.Deploy.Status {
		case "succeeded":
			return nil
		case "failed", "cancelled", "superseded":
			return fmt.Errorf("%s deploy %d: %s (%s)", ref.Service, ref.Deploy, out.Deploy.Status, out.Deploy.Reason)
		}
		if time.Now().After(end) {
			return fmt.Errorf("%s deploy %d: still %s/%s", ref.Service, ref.Deploy, out.Deploy.Status, out.Deploy.Stage)
		}
		time.Sleep(2 * time.Second)
	}
}

// createApp makes a service from the test image listening on 8080 and published on hostPort. The health path is
// "/" for a healthy app; a path that answers 502 keeps a deploy running (the test app's /cgi-bin/peer answers 502
// until the named peer exists).
func (p *panel) createApp(name string, hostPort int, healthPath string, deploy bool) (deployRef, error) {
	return p.createAppWithTimeout(name, hostPort, healthPath, deploy, 0)
}

// createAppWithTimeout is createApp with the health check's time limit in seconds (5 to 600; 0 keeps the default of
// 60). A scenario whose deploy must stay running for minutes (a health path that answers 502) asks for 600, so the
// deploy is still running when the scenario acts and does not fail for time first.
func (p *panel) createAppWithTimeout(name string, hostPort int, healthPath string, deploy bool, timeoutS int) (deployRef, error) {
	var out struct {
		Deploy *deployRef `json:"deploy"`
	}
	health := map[string]any{"kind": "http", "path": healthPath, "passes": 1}
	if timeoutS > 0 {
		health["timeout_s"] = timeoutS
	}
	err := p.action("services.create", map[string]any{"project": project, "name": name, "image_ref": appImage,
		"container_port": 8080, "public_port": hostPort, "deploy": false,
		"health": health}, &out)
	if err != nil {
		return deployRef{}, fmt.Errorf("services.create %s: %w", name, err)
	}
	if !deploy {
		return deployRef{}, nil
	}
	return p.deploy(name)
}

func (p *panel) deploy(name string) (deployRef, error) {
	var d deployRef
	if err := p.action("services.deploy", map[string]any{"service": project + "/" + name}, &d); err != nil {
		return d, fmt.Errorf("services.deploy %s: %w", name, err)
	}
	return d, nil
}

func (p *panel) redeploy(name string) (deployRef, error) {
	var d deployRef
	if err := p.action("services.redeploy", map[string]any{"service": project + "/" + name}, &d); err != nil {
		return d, fmt.Errorf("services.redeploy %s: %w", name, err)
	}
	return d, nil
}

// addDomain adds a name (issued by the internal issuer when the server runs with --tls-issuer internal).
func (p *panel) addDomain(name, domain string) error {
	return p.action("domains.add", map[string]any{"service": project + "/" + name, "name": domain}, nil)
}

// dockerAvailable is the panel's own view of Docker (system.docker).
func (p *panel) dockerAvailable() (bool, error) {
	var out struct {
		Available bool `json:"available"`
	}
	err := p.action("system.docker", nil, &out)
	return out.Available, err
}

// ---- watching an app while the server is down ----

// watcher sends a request every 100 ms and keeps count: how many answered 200 with the app's own body, how many did
// not, and the longest stretch of failures (the outage). The app's public_port and its domain are both served by the
// proxy inside the ServerDock process, so they are down while the service is stopped. Only a request straight to
// the container's address on its network (containerGet) does not depend on ServerDock.
type watcher struct {
	name  string
	do    func() error
	stop  chan struct{}
	done  chan struct{}
	ok    atomic.Int64
	bad   atomic.Int64
	mu    sync.Mutex
	worst time.Duration
}

func startWatcher(name string, do func() error) *watcher {
	w := &watcher{name: name, do: do, stop: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(w.done)
		var failStart time.Time
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-w.stop:
				if !failStart.IsZero() {
					w.noteOutage(time.Since(failStart))
				}
				return
			case <-tick.C:
			}
			if err := w.do(); err != nil {
				w.bad.Add(1)
				if failStart.IsZero() {
					failStart = time.Now()
				}
			} else {
				w.ok.Add(1)
				if !failStart.IsZero() {
					w.noteOutage(time.Since(failStart))
					failStart = time.Time{}
				}
			}
		}
	}()
	return w
}

func (w *watcher) noteOutage(d time.Duration) {
	w.mu.Lock()
	if d > w.worst {
		w.worst = d
	}
	w.mu.Unlock()
}

func (w *watcher) finish() (ok, bad int64, worst time.Duration) {
	close(w.stop)
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ok.Load(), w.bad.Load(), w.worst
}

// httpGetOK asks for url (with the Host header `host` when it is not empty) and wants a 200 whose body starts with
// `marker`: the app's own answer, not an error page of the proxy.
func httpGetOK(c *http.Client, url, host, marker string) func() error {
	return func() error {
		req, err := http.NewRequest("GET", url, nil)
		if err != nil {
			return err
		}
		if host != "" {
			req.Host = host
		}
		resp, err := c.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		if resp.StatusCode != 200 {
			return fmt.Errorf("status %d", resp.StatusCode)
		}
		if marker != "" && !strings.HasPrefix(string(b), marker) {
			return fmt.Errorf("the body does not start with %q: %.60q", marker, b)
		}
		return nil
	}
}

// appMarker starts the body of the test app's /cgi-bin/id: "app-<container id>".
const appMarker = "app-"

func shortClient() *http.Client {
	return &http.Client{Timeout: 2 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}
}
