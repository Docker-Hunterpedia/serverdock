//go:build m7aspike

// Command smoke is the plan 0009 step 1 spike's API client (V3). It signs a fresh
// server in, then runs the M3a/M3b/M4a smoke through the real API: an image deploy,
// a named volume, bind mounts under bind roots, and a domain on the internal issuer.
// Throwaway tooling (the password below is for a test server that is removed again);
// nothing in the product imports it. Standard library only. The session lives in the
// -state file (0600) and nothing secret is printed.
//
//	smoke -addr 127.0.0.1:443 -state FILE setup -token-file FILE
//	smoke ... create  -image REF -bind-t DIR -bind-h DIR
//	smoke ... persist            (writes a marker, redeploys, reads it back)
//	smoke ... domain  -name NAME
//	smoke ... redeploy
//	smoke ... bindchecks         (V5: bind-source rules inside the sandbox; needs the dirs from scripts/05)
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	username = "admin"
	password = "correct horse battery staple" // test server only
	project  = "spike"
)

type client struct {
	addr string
	http *http.Client
	st   state
}

type state struct {
	Cookie string `json:"cookie"`
	CSRF   string `json:"csrf"`
	Secret string `json:"secret,omitempty"` // test server's TOTP seed, for the step-up
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "smoke:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("smoke", flag.ContinueOnError)
	addr := fs.String("addr", "127.0.0.1:443", "the server's HTTPS address")
	stateFile := fs.String("state", "", "session file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 || *stateFile == "" {
		return errors.New("usage: smoke -addr HOST:PORT -state FILE setup|create|persist|domain|redeploy")
	}
	c := &client{addr: *addr, http: &http.Client{Timeout: 30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}} // the panel leaf is self-signed
	cmd, rest := fs.Arg(0), fs.Args()[1:]
	if cmd != "setup" {
		b, err := os.ReadFile(*stateFile)
		if err != nil {
			return fmt.Errorf("no session (run setup first): %w", err)
		}
		if err := json.Unmarshal(b, &c.st); err != nil {
			return err
		}
	}
	sf := flag.NewFlagSet(cmd, flag.ContinueOnError)
	switch cmd {
	case "setup":
		tokenFile := sf.String("token-file", "", "file with the setup token")
		if err := sf.Parse(rest); err != nil {
			return err
		}
		return c.setup(*tokenFile, *stateFile)
	case "create":
		image := sf.String("image", "", "app image reference (listens on 8080)")
		bindT := sf.String("bind-t", "", "bind source on the tmpfs (nosuid,nodev) root")
		bindH := sf.String("bind-h", "", "bind source on the root under /home")
		if err := sf.Parse(rest); err != nil {
			return err
		}
		return c.create(*image, *bindT, *bindH)
	case "persist":
		return c.persist()
	case "redeploy":
		return c.redeployAll()
	case "bindchecks":
		return c.bindChecks()
	case "domain":
		name := sf.String("name", "spike-app.example.org", "domain name")
		if err := sf.Parse(rest); err != nil {
			return err
		}
		return c.domain(*name)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

func (c *client) post(path string, in, out any) error {
	var body io.Reader = http.NoBody
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest("POST", "https://"+c.addr+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://"+c.addr)
	if c.st.CSRF != "" {
		req.Header.Set("X-SD-CSRF", c.st.CSRF)
	}
	if c.st.Cookie != "" {
		req.Header.Set("Cookie", c.st.Cookie)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		return fmt.Errorf("%s: %d %s: %s", path, resp.StatusCode, e.Error.Code, e.Error.Message)
	}
	var cookies []string
	for _, ck := range resp.Cookies() {
		cookies = append(cookies, ck.Name+"="+ck.Value)
	}
	if len(cookies) > 0 {
		c.st.Cookie = strings.Join(cookies, "; ")
	}
	if out == nil {
		return nil
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if strings.HasPrefix(path, "/api/v1/actions/") && json.Unmarshal(b, &env) == nil && env.Data != nil {
		b = env.Data
	}
	return json.Unmarshal(b, out)
}

func totpAt(secret string, t time.Time) (string, error) {
	key, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(strings.TrimRight(secret, "=")))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(t.Unix()/30))
	h := hmac.New(sha1.New, key)
	h.Write(msg[:])
	sum := h.Sum(nil)
	o := sum[len(sum)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[o:o+4])&0x7fffffff)%1000000), nil
}

func totp(secret string) (string, error) { return totpAt(secret, time.Now()) }

// stepUp makes the session fresh for 5 minutes (POST /api/v1/auth/reauth). A code is never
// used twice, so it sends the next 30-second code, like the e2e fixture nextCode.
func (c *client) stepUp() error {
	if c.st.Secret == "" {
		return errors.New("step-up: no seed in the state file; run setup again")
	}
	code, err := totpAt(c.st.Secret, time.Now().Add(30*time.Second))
	if err != nil {
		return err
	}
	return c.post("/api/v1/auth/reauth", map[string]string{"code": code}, nil)
}

func (c *client) setup(tokenFile, stateFile string) error {
	tb, err := os.ReadFile(tokenFile)
	if err != nil {
		return err
	}
	token := strings.TrimSpace(string(tb))
	var en struct {
		Secret       string `json:"secret"`
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := c.post("/api/v1/setup/enroll", map[string]string{"token": token, "username": username}, &en); err != nil {
		return err
	}
	code, err := totp(en.Secret)
	if err != nil {
		return err
	}
	var done struct {
		CSRF string `json:"csrf"`
	}
	if err := c.post("/api/v1/setup/complete", map[string]string{"token": token, "enrollment_id": en.EnrollmentID,
		"username": username, "password": password, "code": code}, &done); err != nil {
		return err
	}
	if done.CSRF == "" || c.st.Cookie == "" {
		return errors.New("setup/complete returned no session")
	}
	c.st.CSRF = done.CSRF
	c.st.Secret = en.Secret
	b, _ := json.Marshal(c.st)
	if err := os.WriteFile(stateFile, b, 0o600); err != nil {
		return err
	}
	time.Sleep(2 * time.Second) // a job refuses a tie with the credential change second
	fmt.Println("setup: signed in")
	return nil
}

type deployRef struct {
	Service string `json:"service"`
	Deploy  int    `json:"deploy"`
}

func (c *client) waitDeploy(service string, number int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var out struct {
			Deploy struct{ Status, Stage, Reason string } `json:"deploy"`
		}
		if err := c.post("/api/v1/actions/deploys.get", map[string]any{"service": service, "number": number}, &out); err != nil {
			return err
		}
		switch out.Deploy.Status {
		case "succeeded":
			return nil
		case "failed", "cancelled", "superseded":
			return fmt.Errorf("%s deploy %d: %s (%s)", service, number, out.Deploy.Status, out.Deploy.Reason)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s deploy %d: still %s/%s", service, number, out.Deploy.Status, out.Deploy.Stage)
		}
		time.Sleep(2 * time.Second)
	}
}

// services: name, public port, volume spec
type svc struct {
	name string
	port int
	vols []map[string]any
}

func (c *client) all(bindT, bindH string) []svc {
	return []svc{
		{"vol", 18080, []map[string]any{{"kind": "volume", "name": "data", "target": "/data"}}},
		{"bindt", 18081, []map[string]any{{"kind": "bind", "path": bindT, "target": "/data"}}},
		{"bindh", 18082, []map[string]any{{"kind": "bind", "path": bindH, "target": "/data"}}},
	}
}

func (c *client) create(image, bindT, bindH string) error {
	if image == "" || bindT == "" || bindH == "" {
		return errors.New("create: -image, -bind-t and -bind-h are required")
	}
	for _, s := range c.all(bindT, bindH) {
		var out struct {
			Deploy *deployRef `json:"deploy"`
		}
		err := c.post("/api/v1/actions/services.create", map[string]any{"project": project, "name": s.name, "image_ref": image,
			"container_port": 8080, "public_port": s.port, "deploy": false,
			"health": map[string]any{"kind": "http", "path": "/", "passes": 1}}, &out)
		if err != nil {
			return err
		}
		if err := c.post("/api/v1/actions/services.set_volumes", map[string]any{"service": project + "/" + s.name, "volumes": s.vols}, nil); err != nil {
			return fmt.Errorf("set_volumes %s: %w", s.name, err)
		}
		var d deployRef
		if err := c.post("/api/v1/actions/services.deploy", map[string]any{"service": project + "/" + s.name}, &d); err != nil {
			return err
		}
		if err := c.waitDeploy(d.Service, d.Deploy, 3*time.Minute); err != nil {
			return err
		}
		fmt.Printf("create: %s deployed on %d\n", s.name, s.port)
	}
	return nil
}

func getPost(method, url, body string) (string, error) {
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("%s %s: %d", method, url, resp.StatusCode)
	}
	return strings.TrimSpace(string(b)), nil
}

// persist writes a marker through each app, redeploys it (a new container) and reads it back.
func (c *client) persist() error {
	for _, s := range c.all("", "") {
		url := fmt.Sprintf("http://127.0.0.1:%d/cgi-bin/data", s.port)
		marker := "marker-" + s.name
		if _, err := getPost("POST", url, marker); err != nil {
			return err
		}
		var d deployRef
		if err := c.post("/api/v1/actions/services.redeploy", map[string]any{"service": project + "/" + s.name}, &d); err != nil {
			return err
		}
		if err := c.waitDeploy(d.Service, d.Deploy, 3*time.Minute); err != nil {
			return err
		}
		got, err := getPost("GET", url, "")
		if err != nil {
			return err
		}
		if got != marker {
			return fmt.Errorf("%s: after redeploy got %q, want %q", s.name, got, marker)
		}
		fmt.Printf("persist: %s kept %q across a redeploy\n", s.name, got)
	}
	return nil
}

func (c *client) redeployAll() error {
	for _, s := range c.all("", "") {
		var d deployRef
		if err := c.post("/api/v1/actions/services.redeploy", map[string]any{"service": project + "/" + s.name}, &d); err != nil {
			return err
		}
		if err := c.waitDeploy(d.Service, d.Deploy, 3*time.Minute); err != nil {
			return err
		}
		fmt.Printf("redeploy: %s ok\n", s.name)
	}
	return nil
}

func (c *client) domain(name string) error {
	var add struct {
		Domain struct{ State, Code, Issuer string } `json:"domain"`
	}
	if err := c.post("/api/v1/actions/domains.add", map[string]any{"service": project + "/vol", "name": name}, &add); err != nil {
		return err
	}
	fmt.Printf("domain: added %s state=%s code=%s issuer=%s\n", name, add.Domain.State, add.Domain.Code, add.Domain.Issuer)
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		var l struct {
			Domains []struct{ Name, State, Code, Issuer, Detail string } `json:"domains"`
		}
		if err := c.post("/api/v1/actions/domains.list", map[string]any{}, &l); err != nil {
			return err
		}
		for _, d := range l.Domains {
			if d.Name == name {
				fmt.Printf("domain: %s state=%s code=%s issuer=%s\n", d.Name, d.State, d.Code, d.Issuer)
				// The name does not point at this server, so the state stays not_public;
				// what V3 needs is a certificate from the internal issuer.
				if d.Issuer != "" {
					return nil
				}
			}
		}
		time.Sleep(3 * time.Second)
	}
	return errors.New("domain: no certificate within 60 s")
}

// bindChecks tries bind sources on a throwaway service (no deploy): what the rules accept and
// refuse inside the unit's mount namespace (V5). The directories and links are made by
// scripts/05-probe-v5.sh.
func (c *client) bindChecks() error {
	// Bind sources need a fresh two-factor step-up; without it every case is a 403 mfa_required
	// before any bind rule runs (the first run of V5 missed this).
	if err := c.stepUp(); err != nil {
		return err
	}
	err := c.post("/api/v1/actions/services.create", map[string]any{"project": project, "name": "chk", "image_ref": "127.0.0.1:5000/sd-testapp:1",
		"container_port": 8080, "deploy": false}, nil)
	if err != nil && !strings.Contains(err.Error(), "exists") && !strings.Contains(err.Error(), "taken") {
		return err
	}
	cases := []struct{ what, path string }{
		{"under the /srv tmpfs root", "/srv/sd-bind-t/chk"},
		{"under the /home root", "/home/sd-bind-h/chk"},
		{"symlink inside the /srv root to a dir inside it", "/srv/sd-bind-t/link-in"},
		{"symlink inside the /srv root to /etc", "/srv/sd-bind-t/link-out"},
		{"symlink inside the /home root to /srv/sd-bind-t/chk2 (other root)", "/home/sd-bind-h/link-cross"},
		{"the root itself", "/srv/sd-bind-t"},
		{"/srv (above the root)", "/srv"},
		{"/home (above the root)", "/home"},
		{"/home/admin (a user's home, outside any root)", "/home/admin"},
		{"dot-dot out of the root", "/srv/sd-bind-t/chk/../../../etc"},
		{"directory with o+r under the /srv root", "/srv/sd-bind-t/open"},
		{"directory owned by another user under the /home root", "/home/sd-bind-h/foreign"},
	}
	for _, k := range cases {
		err := c.post("/api/v1/actions/services.set_volumes", map[string]any{"service": project + "/chk",
			"volumes": []map[string]any{{"kind": "bind", "path": k.path, "target": "/data"}}}, nil)
		got := "ACCEPTED"
		if err != nil {
			got = "refused: " + err.Error()
		}
		fmt.Printf("bind %-62s %-44s %s\n", k.what, k.path, got)
	}
	return nil
}
