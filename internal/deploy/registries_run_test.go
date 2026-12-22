package deploy

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// regRunRig is a runner rig whose pulls go through a RegistryResolver with a fake DNS.
func regRunRig(t *testing.T) (*rrig, *RegistryResolver, *fakeDNS) {
	t.Helper()
	g := newRRig(t)
	dns := &fakeDNS{m: map[string][]netip.Addr{"reg.example": addrList("93.184.216.34"), "ghcr.io": addrList("140.82.112.34")}}
	res := &RegistryResolver{DB: g.st, Box: testBox(t, 7), Lookup: dns.lookup, HostAddrs: func() ([]netip.Addr, error) { return addrList("192.0.2.77"), nil }}
	g.runner.cfg.Registries = res
	return g, res, dns
}

func seedRegistry(t *testing.T, g *rrig, res *RegistryResolver, host, user, pw string) {
	t.Helper()
	ct, err := res.Box.Seal("registries/"+host+"/secret", []byte(pw))
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, g.st, `INSERT INTO registries(host, username, secret, allow_private, created_at, updated_at) VALUES (?, ?, ?, 0, 'x', 'x')
		ON CONFLICT(host) DO UPDATE SET username = excluded.username, secret = excluded.secret`, host, user, ct)
}

func (f *fakeOps) auths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.pullAuths...)
}

// The registry's addresses are resolved and checked again at each pull: a name that
// resolved to a public address when the registry was saved and now points at the
// metadata address is refused, before any request is sent to Docker.
func TestPullRechecksTheAddressAtEachPull(t *testing.T) {
	g, res, dns := regRunRig(t)
	seedRegistry(t, g, res, "reg.example", "u", "REGISTRY-PASSWORD-1")
	g.start(false)
	image := func(sn *Snapshot) { sn.ImageRef = "reg.example/app:1" }

	d1, j1 := g.deploy(g.svc, image)
	if s := g.wait(j1); s != jobs.StateSucceeded {
		t.Fatalf("the first deploy: %s %+v", s, g.row(d1))
	}
	if got := g.ops.auths(); len(got) != 1 || got[0] == "" {
		t.Fatalf("the first pull carried no credential: %q", got)
	}
	dnsCalls := dns.calls

	// DNS now answers with the metadata address.
	dns.set("reg.example", "169.254.169.254")
	d2, j2 := g.deploy(g.svc, image)
	if s := g.wait(j2); s != jobs.StateFailed {
		t.Fatalf("job %s", s)
	}
	r := g.row(d2)
	if r.status != StatusFailed || r.code != CodePolicy || !strings.Contains(r.reason, "link-local") {
		t.Fatalf("%+v", r)
	}
	if g.ops.pullN.Load() != 1 {
		t.Errorf("a pull reached Docker after the address check failed: %d pulls", g.ops.pullN.Load())
	}
	if dns.calls <= dnsCalls {
		t.Error("the host was not looked up again for the second pull")
	}
	if strings.Contains(r.reason, "REGISTRY-PASSWORD-1") {
		t.Error("the reason holds the password")
	}

	// A lookup that fails is transient: the deploy retries and ends pull_failed, with no pull sent.
	dns.fail = true
	d3, j3 := g.deploy(g.svc, image)
	g.wait(j3)
	r = g.row(d3)
	if r.status != StatusFailed || r.code != CodePullFailed || !strings.Contains(r.reason, "could not be checked") {
		t.Fatalf("%+v", r)
	}
	if j, _ := g.js.Get(context.Background(), j3); j.Attempt != j.MaxAttempts {
		t.Errorf("a transient failure was not retried: attempt %d of %d", j.Attempt, j.MaxAttempts)
	}
	if g.ops.pullN.Load() != 1 {
		t.Errorf("a pull reached Docker with DNS down: %d", g.ops.pullN.Load())
	}
}

// Another host's credentials are never sent: a pull of an image from a host with no
// entry carries none, whatever else is stored.
func TestPullSendsNoCredentialToAnotherRegistryInARealRun(t *testing.T) {
	g, res, _ := regRunRig(t)
	seedRegistry(t, g, res, "ghcr.io", "gh", "GHCR-PASSWORD-77")
	g.start(false)
	_, j := g.deploy(g.svc, func(sn *Snapshot) { sn.ImageRef = "reg.example/app:1" })
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("job %s", s)
	}
	_, j = g.deploy(g.svc, func(sn *Snapshot) { sn.ImageRef = "ghcr.io/acme/app:1" })
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("job %s", s)
	}
	got := g.ops.auths()
	if len(got) != 2 || got[0] != "" || got[1] == "" {
		t.Fatalf("auths %q", got)
	}
	if u, p, a := decodeAuth(t, got[1]); u != "gh" || p != "GHCR-PASSWORD-77" || a != "ghcr.io" {
		t.Errorf("%q %q %q", u, p, a)
	}
}

// The registry's stored allow_private goes to the agent with each pull: a remote agent checks
// the registry's addresses itself and refuses a private one without it.
func TestPullTellsTheAgentTheRegistrysAllowPrivate(t *testing.T) {
	g, _, dns := regRunRig(t)
	dns.set("reg.lan", "10.0.0.9")
	mustExec(t, g.st, `INSERT INTO registries(host, allow_private, created_at, updated_at) VALUES ('reg.lan', 1, 'x', 'x')`)
	g.start(false)
	for _, ref := range []string{"reg.lan/app:1", "reg.example/app:1"} {
		d, j := g.deploy(g.svc, func(sn *Snapshot) { sn.ImageRef = ref })
		if s := g.wait(j); s != jobs.StateSucceeded {
			t.Fatalf("%s: job %s %+v", ref, s, g.row(d))
		}
	}
	g.ops.mu.Lock()
	defer g.ops.mu.Unlock()
	if got := g.ops.pullPrivate; len(got) != 2 || !got[0] || got[1] {
		t.Fatalf("allow_private sent with the pulls: %v, want [true false]", got)
	}
}

// A rollback whose image is gone pulls it by digest, and the credential used is the
// one stored NOW, not the one that existed when the rollback was queued.
func TestRollbackByDigestUsesTheCurrentCredential(t *testing.T) {
	g, res, _ := regRunRig(t)
	seedRegistry(t, g, res, "reg.example", "olduser", "OLD-PASSWORD-value")
	g.ops.imagesGone.Store(true)
	var pulledRefs []string
	g.ops.pullFn = func(_ context.Context, _ string, _ func(agentops.PullProgress)) (agentops.PullResult, error) {
		g.ops.imagesGone.Store(false) // the pull brings the image back
		return agentops.PullResult{ImageID: testImageID}, nil
	}
	g.start(true) // the gate stays closed: the job is queued, not run
	digest := "reg.example/app@sha256:" + strings.Repeat("b", 64)
	d, j := g.deploy(g.svc, func(sn *Snapshot) {
		sn.V, sn.ImageRef, sn.ImageID, sn.RepoDigest = SnapshotVersion, "reg.example/app:1", testImageID, digest
	})
	// The credential changes after the job was queued.
	seedRegistry(t, g, res, "reg.example", "newuser", "NEW-PASSWORD-value")
	g.sched.OpenGate()
	if s := g.wait(j); s != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", s, g.row(d))
	}
	for _, c := range g.ops.names() {
		if strings.HasPrefix(c, "pull:") {
			pulledRefs = append(pulledRefs, strings.TrimPrefix(c, "pull:"))
		}
	}
	if len(pulledRefs) != 1 || pulledRefs[0] != digest {
		t.Fatalf("pulled %v, want the digest", pulledRefs)
	}
	auths := g.ops.auths()
	if len(auths) != 1 {
		t.Fatalf("auths %q", auths)
	}
	if u, p, _ := decodeAuth(t, auths[0]); u != "newuser" || p != "NEW-PASSWORD-value" {
		t.Errorf("the pull used %q / %q, not the current credential", u, p)
	}
}

// A registry that says the credentials are missing or wrong is not retried (Docker
// reports it inside "status 500", which would otherwise look like a registry fault),
// so a wrong password is one failed login, not three.
func TestPullAuthDeniedIsNotRetried(t *testing.T) {
	for _, msg := range []string{
		`/images/create: status 500: failed to resolve reference "reg.example/a:1": pull access denied, repository does not exist or may require authorization: authorization failed: no basic auth credentials`,
		`/images/create: status 500: Get "https://reg.example/v2/": unauthorized: incorrect username or password`,
		`/images/create: status 500: denied: requested access to the resource is denied`,
	} {
		if transientPull(opErr(agent.CodeDocker, msg)) {
			t.Errorf("retried: %s", msg)
		}
	}
	for _, msg := range []string{"/images/create: status 503: registry unavailable", "toomanyrequests: 429 rate limited", "connection refused"} {
		if !transientPull(opErr(agent.CodeDocker, msg)) {
			t.Errorf("not retried: %s", msg)
		}
	}
	g := newRRig(t)
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		return agentops.PullResult{}, opErr(agent.CodeDocker, "/images/create: status 500: pull access denied: authorization failed: no basic auth credentials")
	}
	g.start(false)
	_, job := g.deploy(g.svc)
	if s := g.wait(job); s != jobs.StateFailed {
		t.Fatal(s)
	}
	if g.ops.pullN.Load() != 1 {
		t.Errorf("a denied pull was retried: %d pulls", g.ops.pullN.Load())
	}
}
