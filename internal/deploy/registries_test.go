package deploy

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// fakeDNS is the resolver's lookup: a map the test changes.
type fakeDNS struct {
	mu    sync.Mutex
	m     map[string][]netip.Addr
	fail  bool
	calls int
}

func (d *fakeDNS) lookup(_ context.Context, host string) ([]netip.Addr, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls++
	if d.fail {
		return nil, errors.New("no such host")
	}
	return d.m[host], nil
}

func (d *fakeDNS) set(host string, a ...string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.m[host] = addrList(a...)
}

func addrList(s ...string) []netip.Addr {
	var out []netip.Addr
	for _, a := range s {
		out = append(out, netip.MustParseAddr(a))
	}
	return out
}

type regRig struct {
	*svcRig
	box  *secretbox.Box
	dns  *fakeDNS
	res  *RegistryResolver
	logs *bytes.Buffer
}

func newRegRig(t *testing.T) *regRig {
	t.Helper()
	g := newSvcRig(t)
	r := &regRig{svcRig: g, box: testBox(t, 7), logs: &bytes.Buffer{}, dns: &fakeDNS{m: map[string][]netip.Addr{
		"ghcr.io":       addrList("140.82.112.34"),
		"reg.other.io":  addrList("93.184.216.34"),
		"reg.lan":       addrList("10.0.0.5"),
		"reg.mixed.io":  addrList("93.184.216.34", "10.0.0.5"),
		"reg.local":     addrList("127.0.0.1"),
		"reg.mine":      addrList("192.0.2.77"),
		"reg.meta":      addrList("169.254.169.254"),
		"localhost":     addrList("127.0.0.1"),
		"reg.example":   addrList("93.184.216.34"),
		"registry.test": addrList("93.184.216.35"),
	}}}
	r.res = &RegistryResolver{DB: g.st, Box: r.box, Lookup: r.dns.lookup, HostAddrs: func() ([]netip.Addr, error) { return addrList("192.0.2.77", "172.17.0.1"), nil }}
	RegisterRegistryActions(g.reg, RegistryDeps{Resolver: r.res, Now: g.clk.Now, Log: slog.New(slog.NewTextHandler(r.logs, nil)), Servers: &servers.Registry{DB: g.st}})
	return r
}

func (r *regRig) set(in m) (RegistrySetOut, error) {
	return callAs[RegistrySetOut](r.svcRig, adminActor(), "registries.set", in)
}

func (r *regRig) mustSet(in m) RegistrySetOut {
	r.t.Helper()
	out, err := r.set(in)
	if err != nil {
		r.t.Fatalf("registries.set: %v", err)
	}
	return out
}

func (r *regRig) list() []RegistryOut {
	return must[RegistriesOut](r.svcRig, "registries.list", m{}).Registries
}

// decodeAuth reads an X-Registry-Auth value back (a test-only view).
func decodeAuth(t *testing.T, auth string) (user, password, addr string) {
	t.Helper()
	b, err := base64.URLEncoding.DecodeString(auth)
	if err != nil {
		t.Fatalf("auth is not base64url: %v", err)
	}
	var c struct{ Username, Password, Serveraddress string }
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.Username, c.Password, c.Serveraddress
}

const regPass = "REGISTRY-SENTINEL-pass-93"

func TestRegistrySetListDelete(t *testing.T) {
	r := newRegRig(t)
	if got := r.list(); len(got) != 0 {
		t.Fatalf("empty list: %+v", got)
	}
	out := r.mustSet(m{"host": "GHCR.io", "username": "bob", "secret": regPass})
	if out.Registry.Host != "ghcr.io" || out.Registry.Username != "bob" || !out.Registry.HasSecret || out.Registry.AllowPrivate {
		t.Fatalf("set: %+v", out)
	}
	// keep_secret keeps the password and may change the username.
	r.mustSet(m{"host": "ghcr.io", "username": "alice", "keep_secret": true, "allow_private": false})
	var u string
	var ct []byte
	if err := r.st.R.QueryRow(`SELECT username, secret FROM registries WHERE host = 'ghcr.io'`).Scan(&u, &ct); err != nil || u != "alice" {
		t.Fatalf("row: %q %v", u, err)
	}
	if pt, err := r.box.Open("registries/ghcr.io/secret", ct); err != nil || string(pt) != regPass {
		t.Fatalf("the stored password is not the bare password under its AAD: %q %v", pt, err)
	}
	// Without keep_secret and without a secret the entry is stored anonymous.
	r.mustSet(m{"host": "ghcr.io", "allow_private": false})
	got := r.list()
	if len(got) != 1 || got[0].HasSecret || got[0].Username != "" {
		t.Fatalf("anonymous: %+v", got)
	}
	// keep_secret with nothing stored is refused.
	if _, err := r.set(m{"host": "ghcr.io", "keep_secret": true}); !errors.Is(err, actions.ErrInvalidInput) {
		t.Errorf("keep_secret with no secret: %v", err)
	}
	// Docker Hub names are one row.
	r.mustSet(m{"host": "index.docker.io", "username": "hubuser", "secret": regPass + "-hub"})
	r.mustSet(m{"host": "registry-1.docker.io", "username": "hubuser2", "secret": regPass + "-hub2"})
	var n int
	r.st.R.QueryRow(`SELECT count(*) FROM registries WHERE host = 'docker.io'`).Scan(&n)
	if n != 1 || len(r.list()) != 2 {
		t.Errorf("hub rows: %d, list %+v", n, r.list())
	}
	if _, err := callAs[RegistryDeleteOut](r.svcRig, adminActor(), "registries.delete", m{"host": "docker.io"}); err != nil {
		t.Fatal(err)
	}
	if _, err := callAs[RegistryDeleteOut](r.svcRig, adminActor(), "registries.delete", m{"host": "INDEX.docker.io"}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("a second delete: %v", err)
	}
	if len(r.list()) != 1 {
		t.Errorf("after the delete: %+v", r.list())
	}
}

func TestRegistrySetRulesNeverEchoTheCredential(t *testing.T) {
	r := newRegRig(t)
	bad := map[string]m{
		"short password":      {"host": "ghcr.io", "username": "bob", "secret": "short7!"},
		"no username":         {"host": "ghcr.io", "secret": regPass},
		"username, no secret": {"host": "ghcr.io", "username": "bob-" + regPass},
		"keep and secret":     {"host": "ghcr.io", "username": "bob", "secret": regPass, "keep_secret": true},
		"colon in the user":   {"host": "ghcr.io", "username": "bo:b", "secret": regPass},
		"control in the pass": {"host": "ghcr.io", "username": "bob", "secret": regPass + "\x07x"},
		"newline in the pass": {"host": "ghcr.io", "username": "bob", "secret": regPass + "\nx"},
		"too long a password": {"host": "ghcr.io", "username": "bob", "secret": strings.Repeat("p", MaxRegistrySecret+1)},
		"too long a user":     {"host": "ghcr.io", "username": strings.Repeat("u", MaxRegistryUser+1), "secret": regPass},
		"not a registry":      {"host": "myregistry", "username": "bob", "secret": regPass},
		"a scheme":            {"host": "https://ghcr.io", "username": "bob", "secret": regPass},
		"a path":              {"host": "ghcr.io/acme", "username": "bob", "secret": regPass},
		"an empty host":       {"host": "", "username": "bob", "secret": regPass},
	}
	for name, in := range bad {
		_, err := r.set(in)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("%s: %v (want invalid input)", name, err)
		}
		for _, leak := range []string{regPass, "bob-REG", strings.Repeat("<", 20)} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("%s: the error echoes input: %q", name, err)
			}
		}
	}
	if len(r.list()) != 0 {
		t.Errorf("a refused call stored something: %+v", r.list())
	}
	if _, err := callAs[RegistriesOut](r.svcRig, readTok, "registries.list", m{}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a read token lists registries: %v", err)
	}
	if _, err := callAs[RegistrySetOut](r.svcRig, writeTok, "registries.set", m{"host": "ghcr.io"}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a write token sets a registry: %v", err)
	}
	if _, err := callAs[RegistryDeleteOut](r.svcRig, writeTok, "registries.delete", m{"host": "ghcr.io"}); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("a write token deletes a registry: %v", err)
	}
	if _, err := callAs[RegistriesOut](r.svcRig, writeTok, "registries.list", m{}); err != nil {
		t.Errorf("a write token cannot list: %v", err)
	}
}

func TestRegistrySecretNeverReturnedOrLogged(t *testing.T) {
	r := newRegRig(t)
	const user = "REGUSER-sentinel-17"
	out := r.mustSet(m{"host": "ghcr.io", "username": user, "secret": regPass})
	raw, _ := json.Marshal(out)
	list, _ := json.Marshal(r.list())
	// A failed set, a delete and a second set.
	r.set(m{"host": "reg.lan", "username": user, "secret": regPass}) // refused: a private address
	r.mustSet(m{"host": "reg.example", "username": user, "secret": regPass + "-2"})
	callAs[RegistryDeleteOut](r.svcRig, adminActor(), "registries.delete", m{"host": "reg.example"})
	for what, b := range map[string][]byte{"set output": raw, "list output": list} {
		if bytes.Contains(b, []byte(regPass)) {
			t.Errorf("%s holds the password: %s", what, b)
		}
	}
	if strings.Contains(r.logs.String(), regPass) {
		t.Errorf("the log holds the password: %s", r.logs.String())
	}
	// Audit: every column of every row.
	rows, err := r.st.R.Query(`SELECT args_json, target, error FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var a, o, e string
		if err := rows.Scan(&a, &o, &e); err != nil {
			t.Fatal(err)
		}
		n++
		if strings.Contains(a+o+e, regPass) {
			t.Errorf("an audit row holds the password: %s | %s | %s", a, o, e)
		}
	}
	if n == 0 {
		t.Fatal("no audit rows were written: the check proves nothing")
	}
	// The database holds the password only sealed.
	if b := dbBytes(t, r.st.Dir); bytes.Contains(b, []byte(regPass)) {
		t.Error("the plaintext password is in the database bytes")
	}
	// A wrong key cannot open it, and its error is generic.
	var ct []byte
	r.st.R.QueryRow(`SELECT secret FROM registries WHERE host = 'ghcr.io'`).Scan(&ct)
	if _, err := testBox(t, 9).Open("registries/ghcr.io/secret", ct); err == nil {
		t.Error("another key opened the secret")
	}
	if _, err := r.box.Open("registries/other.io/secret", ct); err == nil {
		t.Error("the secret opened for another host")
	}
}

// What registries.set stores is exactly what deploy.Secrets reads to hide the
// password: the bare password, the AAD by host, and Docker Hub under any of its names.
func TestRegistryStoreMatchesWhatSecretsForHides(t *testing.T) {
	r := newRegRig(t)
	e := &envRig{svcRig: r.svcRig, box: r.box}
	RegisterEnvActions(r.reg, EnvDeps{DB: r.st, Box: r.box, Now: r.clk.Now})
	r.create("p", "web", nil)
	r.st.R.QueryRow(`SELECT s.id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = 'p' AND s.name = 'web'`).Scan(&e.svc)
	r.mustSet(m{"host": "Reg.Example:5000", "username": "u", "secret": "PASSWORD-for-reg-example"})
	r.dns.set("reg.example", "93.184.216.34")
	r.mustSet(m{"host": "registry-1.docker.io", "username": "u", "secret": "PASSWORD-for-the-hub"})
	s := &Secrets{DB: r.st, Box: r.box}
	for image, want := range map[string]string{
		"reg.example:5000/acme/web:1":    "[redacted] PASSWORD-for-the-hub",
		"REG.example:5000/acme/web:1":    "[redacted] PASSWORD-for-the-hub", // host names are not case-sensitive
		"nginx:1":                        "PASSWORD-for-reg-example [redacted]",
		"index.docker.io/library/nginx":  "PASSWORD-for-reg-example [redacted]",
		"reg.example/acme/web:1":         "PASSWORD-for-reg-example PASSWORD-for-the-hub", // another port: another registry
		"ghcr.io/acme/web:1":             "PASSWORD-for-reg-example PASSWORD-for-the-hub",
		"registry-1.docker.io/foo/bar:1": "PASSWORD-for-reg-example [redacted]",
	} {
		d := addDeployWithSnap(t, r.st, e.svc, int(r.nextNumber()), "failed", "10.250.0.2", snapFor(image, 0))
		rd, err := s.For(context.Background(), d)
		if err != nil {
			t.Fatalf("%s: %v", image, err)
		}
		if got := rd.String("PASSWORD-for-reg-example PASSWORD-for-the-hub"); got != want {
			t.Errorf("%s: %q, want %q", image, got, want)
		}
	}
}

var nextDeployNumber int

func (r *regRig) nextNumber() int { nextDeployNumber++; return nextDeployNumber }

func TestPrivateAddressNeedsAllowPrivate(t *testing.T) {
	r := newRegRig(t)
	// Set: a private, a host-own and a mixed registry are refused without allow_private.
	for _, host := range []string{"reg.lan", "reg.mine", "reg.mixed.io"} {
		_, err := r.set(m{"host": host})
		if !errors.Is(err, actions.ErrInvalidInput) || !strings.Contains(err.Error(), "allow_private") {
			t.Errorf("%s without allow_private: %v", host, err)
		}
		if _, err := r.set(m{"host": host, "allow_private": true}); err != nil {
			t.Errorf("%s with allow_private: %v", host, err)
		}
	}
	// Pull: the same rule, from the stored setting.
	for _, ref := range []string{"reg.lan/a/b:1", "reg.mine/a/b:1", "reg.mixed.io/a/b:1"} {
		if _, allow, err := r.res.ForPull(context.Background(), ref); err != nil || !allow {
			t.Errorf("%s with allow_private stored: allow_private %v, %v", ref, allow, err)
		}
	}
	r.dns.set("reg.other.io", "10.1.2.3")
	_, _, err := r.res.ForPull(context.Background(), "reg.other.io/a/b:1")
	var re *RegistryError
	if !errors.As(err, &re) || re.Transient || !strings.Contains(re.Msg, "allow_private") {
		t.Errorf("an unknown registry on a private address: %v", err)
	}
	// Never open: metadata and link-local, whatever allow_private says.
	if _, err := r.set(m{"host": "reg.meta", "allow_private": true}); err == nil {
		t.Error("a metadata address was accepted with allow_private")
	}
	// Loopback needs the flag, not allow_private.
	if _, err := r.set(m{"host": "reg.local", "allow_private": true}); err == nil || !strings.Contains(err.Error(), "allow-loopback-registry") {
		t.Errorf("loopback with allow_private: %v", err)
	}
	r.res.AllowLoopback = true
	if _, err := r.set(m{"host": "reg.local"}); err != nil {
		t.Errorf("loopback with the flag: %v", err)
	}
	if _, _, err := r.res.ForPull(context.Background(), "localhost:5000/a/b:1"); err != nil {
		t.Errorf("localhost with the flag: %v", err)
	}
	// An IP literal needs no lookup and is judged the same way.
	for ref, ok := range map[string]bool{"93.184.216.34:5000/a:1": true, "10.0.0.9:5000/a:1": false, "[fd00::1]:5000/a:1": false, "169.254.169.254/a:1": false} {
		_, _, err := r.res.ForPull(context.Background(), ref)
		if (err == nil) != ok {
			t.Errorf("%s: %v", ref, err)
		}
	}
	// A lookup that fails is transient, never a refusal; Docker Hub is not looked up.
	r.dns.fail = true
	if _, _, err := r.res.ForPull(context.Background(), "reg.example/a:1"); !errors.As(err, &re) || !re.Transient {
		t.Errorf("a failed lookup: %v", err)
	}
	r.dns.calls = 0
	if _, _, err := r.res.ForPull(context.Background(), "nginx:1"); err != nil || r.dns.calls != 0 {
		t.Errorf("Docker Hub: %v, %d lookups", err, r.dns.calls)
	}
}

func TestPullSendsCredentialsOnlyForTheMatchingHost(t *testing.T) {
	r := newRegRig(t)
	r.mustSet(m{"host": "ghcr.io", "username": "gh-user", "secret": "GHCR-PASSWORD-1"})
	r.mustSet(m{"host": "docker.io", "username": "hub-user", "secret": "HUB-PASSWORD-1"})
	r.dns.set("reg.example", "93.184.216.34")
	r.mustSet(m{"host": "reg.example:5000", "username": "own-user", "secret": "OWN-PASSWORD-1"})
	cases := []struct {
		ref, user, pw, addr string
	}{
		{"ghcr.io/acme/web:1", "gh-user", "GHCR-PASSWORD-1", "ghcr.io"},
		{"GHCR.io/acme/web:1", "gh-user", "GHCR-PASSWORD-1", "ghcr.io"}, // host names are not case-sensitive
		{"nginx:1", "hub-user", "HUB-PASSWORD-1", "https://index.docker.io/v1/"},
		{"library/nginx@sha256:" + strings.Repeat("a", 64), "hub-user", "HUB-PASSWORD-1", "https://index.docker.io/v1/"},
		{"index.docker.io/library/nginx:1", "hub-user", "HUB-PASSWORD-1", "https://index.docker.io/v1/"},
		{"reg.example:5000/a/b:1", "own-user", "OWN-PASSWORD-1", "reg.example:5000"},
		{"reg.example/a/b:1", "", "", ""},          // the same name on another port is another registry
		{"reg.other.io/a/b:1", "", "", ""},         // a registry with no row
		{"ghcr.io.evil.example/a/b:1", "", "", ""}, // a look-alike name
		{"evil.example/ghcr.io/b:1", "", "", ""},   // the credential's host inside the path
	}
	r.dns.set("ghcr.io.evil.example", "93.184.216.40")
	r.dns.set("evil.example", "93.184.216.41")
	for _, c := range cases {
		auth, _, err := r.res.ForPull(context.Background(), c.ref)
		if err != nil {
			t.Errorf("%s: %v", c.ref, err)
			continue
		}
		if c.user == "" {
			if auth != "" {
				t.Errorf("%s: a credential was built for a host that has none", c.ref)
			}
			continue
		}
		u, p, a := decodeAuth(t, auth)
		if u != c.user || p != c.pw || a != c.addr {
			t.Errorf("%s: %q %q %q", c.ref, u, p, a)
		}
		if !dockerapi.ValidRegistryAuth(auth) {
			t.Errorf("%s: the header is not valid for the agent", c.ref)
		}
	}
	// An anonymous entry (allow_private only) builds no credential.
	r.mustSet(m{"host": "reg.lan", "allow_private": true})
	if auth, _, err := r.res.ForPull(context.Background(), "reg.lan/a:1"); err != nil || auth != "" {
		t.Errorf("anonymous entry: %q %v", auth, err)
	}
	// A key that cannot open the secret fails with a generic text.
	bad := &RegistryResolver{DB: r.st, Box: testBox(t, 9), Lookup: r.dns.lookup, HostAddrs: r.res.HostAddrs}
	_, _, err := bad.ForPull(context.Background(), "ghcr.io/acme/web:1")
	var re *RegistryError
	if !errors.As(err, &re) || re.Transient || strings.Contains(err.Error(), "GHCR-PASSWORD-1") {
		t.Errorf("a wrong key: %v", err)
	}
	if _, _, err := (&RegistryResolver{DB: r.st, Lookup: r.dns.lookup, HostAddrs: r.res.HostAddrs}).ForPull(context.Background(), "ghcr.io/acme/web:1"); err == nil {
		t.Error("no key, and a credential was built")
	}
}

func TestRegistrySetValidateRefusesInvalidUTF8(t *testing.T) {
	if err := (RegistrySetIn{Host: "ghcr.io", Username: "bob", Secret: "\xff\xfe" + regPass}).Validate(); err == nil {
		t.Error("invalid UTF-8 in a password accepted")
	}
	if err := (RegistrySetIn{Host: "ghcr.io", Username: "b\xffb", Secret: regPass}).Validate(); err == nil {
		t.Error("invalid UTF-8 in a username accepted")
	}
}

func TestRegistryAuthHeaderFitsTheAgentsLimitAtTheMaximumInputs(t *testing.T) {
	user, pass := strings.Repeat("u", MaxRegistryUser), strings.Repeat("<&>", MaxRegistrySecret/3)
	auth, err := registryAuth(strings.Repeat("h", 63)+".example.com:5000", user, pass)
	if err != nil || !dockerapi.ValidRegistryAuth(auth) {
		t.Fatalf("a maximal credential: %v", err)
	}
	if _, p, _ := decodeAuth(t, auth); p != pass {
		t.Error("the password did not survive the encoding unchanged")
	}
	// The backstop: an over-long server address (not reachable through the checks) is refused.
	if _, err := registryAuth(strings.Repeat("h", 4000), user, pass); err == nil {
		t.Error("an oversized header was built")
	}
}

var _ = io.Discard

// Whatever registries.set is given, Validate never panics, never puts the password in
// its error, and accepts only a credential whose header the agent accepts and which
// decodes to what was given.
func FuzzRegistrySetIn(f *testing.F) {
	f.Add("ghcr.io", "bob", regPass, false)
	f.Add("Reg.Example:5000", "alice", "p<&>ssword-1234", false)
	f.Add("docker.io", "u", "short", false)
	f.Add("ghcr.io", "", "", true)
	f.Add("localhost:5000", "bo:b", regPass, false)
	f.Add("x.io", "u\x07", regPass+"\n", false)
	f.Add("", "", "", false)
	f.Fuzz(func(t *testing.T, host, user, secret string, keep bool) {
		in := RegistrySetIn{Host: host, Username: user, Secret: secret, KeepSecret: keep}
		err := in.Validate()
		if err != nil {
			if len(secret) >= 8 && strings.Contains(err.Error(), secret) && !strings.Contains(secret, "registry") && !strings.Contains(secret, " ") {
				t.Fatalf("the error holds the password: %v", err)
			}
			return
		}
		key, kerr := policy.RegistryKey(host)
		if kerr != nil {
			t.Fatalf("Validate accepted a host RegistryKey refuses: %q", host)
		}
		if secret == "" {
			return
		}
		if len(secret) < MinRegistrySecret || len(secret) > MaxRegistrySecret || len(user) > MaxRegistryUser || user == "" || strings.Contains(user, ":") {
			t.Fatalf("accepted a credential outside the limits: %d / %d bytes", len(user), len(secret))
		}
		auth, aerr := registryAuth(key, user, secret)
		if aerr != nil || !dockerapi.ValidRegistryAuth(auth) {
			t.Fatalf("accepted a credential whose header is not valid: %v", aerr)
		}
		b, derr := base64.URLEncoding.DecodeString(auth)
		var c struct{ Username, Password string }
		if derr != nil || json.Unmarshal(b, &c) != nil || c.Username != user || c.Password != secret {
			t.Fatalf("the header does not carry what was given")
		}
	})
}

// TestRegistriesSetServersPolicyAndShape: registries.set_servers is Sensitive and session-only,
// refuses a server that is not enrolled, lists the servers in registries.list, and its audit row
// names the servers and never the credential.
func TestRegistriesSetServersPolicyAndShape(t *testing.T) {
	r := newRegRig(t)
	r.mustSet(m{"host": "ghcr.io", "username": "bob", "secret": regPass})
	mustExec(t, r.st, `INSERT INTO servers(name, state, cert_serial, cert_sha256, cert_not_after, enrolled_at, created_at, updated_at) VALUES ('web1', 'enrolled', '01', '01', 'x', 'x', 'x', 'x')`)
	mustExec(t, r.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('new1', 'pending', 'x', 'x')`)
	in := m{"host": "ghcr.io", "servers": []string{"web1"}}
	stale := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(-time.Minute))
	write := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeWrite, time.Now().Add(time.Hour))
	for name, a := range map[string]actions.Actor{"stale 2FA": stale, "write scope": write, "admin token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin),
		"mcp": actions.MCPActor("m", actions.RoleAdmin), "webhook": actions.WebhookActor("h", "x.example.com")} {
		if _, err := callAs[RegistrySetServersOut](r.svcRig, a, "registries.set_servers", in); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	fresh := actions.UserSessionActor("1", "s1", actions.RoleAdmin, actions.ScopeAdmin, time.Now().Add(time.Hour))
	if _, err := callAs[RegistrySetServersOut](r.svcRig, fresh, "registries.set_servers", m{"host": "ghcr.io", "servers": []string{"new1"}}); err == nil {
		t.Error("a pending server was accepted")
	}
	if _, err := callAs[RegistrySetServersOut](r.svcRig, fresh, "registries.set_servers", m{"host": "nope.example", "servers": []string{}}); !errors.Is(err, actions.ErrNotFound) {
		t.Errorf("unknown registry: %v", err)
	}
	out, err := callAs[RegistrySetServersOut](r.svcRig, fresh, "registries.set_servers", in)
	if err != nil || len(out.Servers) != 1 || out.Servers[0] != "web1" {
		t.Fatalf("%+v %v", out, err)
	}
	if got := r.list(); len(got) != 1 || len(got[0].Servers) != 1 || got[0].Servers[0] != "web1" {
		t.Fatalf("list: %+v", got)
	}
	var args string
	if err := r.st.R.QueryRow(`SELECT COALESCE(args_json, '') FROM audit_log WHERE action = 'registries.set_servers' ORDER BY id DESC LIMIT 1`).Scan(&args); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(args, "web1") || strings.Contains(args, regPass) {
		t.Errorf("audit args %q", args)
	}
}
