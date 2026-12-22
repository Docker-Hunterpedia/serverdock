//go:build integration

package main

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// TestIntegrationRemoteDeployAndDomain (plan 0036 D5): the end-to-end remote path. A server is enrolled,
// a project on it deploys, gets a domain and a certificate from the remote server itself (Pebble) and
// serves HTTPS from it; a blue-green redeploy and a rollback under load drop nothing.
func TestIntegrationRemoteDeployAndDomain(t *testing.T) {
	r := newRemoteRig(t, rigOpts{})
	const server, ref, host = "edge1", "rd/web", "web.rd.example.com"
	a := r.addAgent(server, true)
	r.waitSynced(server, 60*time.Second)

	// 1. Enrollment: the instance, the app subnet and the capabilities the hub learned.
	g := r.serverGet(server)
	if got, _ := g["instance_id"].(string); got != a.instance || a.instance == "" {
		t.Errorf("servers.get instance_id %q, the agent's instance %q", got, a.instance)
	}
	sub, _ := g["app_subnet"].(string)
	if p, err := netip.ParsePrefix(sub); err != nil || !netip.MustParsePrefix("10.250.0.0/16").Contains(p.Addr()) {
		t.Errorf("the agent's app subnet is %q, want one inside 10.250.0.0/16", sub)
	}
	caps := map[string]bool{}
	if cs, ok := g["caps"].([]any); ok {
		for _, c := range cs {
			s, _ := c.(string)
			caps[s] = true
		}
	}
	if !caps[agent.CapDeploy] || !caps[agent.CapProxy] {
		t.Errorf("caps %v lack %s or %s", caps, agent.CapDeploy, agent.CapProxy)
	}

	// 2. Create and deploy.
	r.admin.must("services.create", map[string]any{"project": "rd", "name": "web", "server": server, "image_ref": r.remoteImage,
		"container_port": 8080, "deploy": true, "health": map[string]any{"kind": "tcp", "timeout_s": 30, "passes": 1}, "drain_s": 10, "stop_grace_s": 2})
	d1 := r.waitSucceeded(ref, 1, 180*time.Second)
	c1 := r.containerOfDeploy(a.instance, d1.ID)
	if c1 == "" {
		t.Fatal("deploy 1 has no container on the agent's install")
	}
	if got := r.inspectField(c1, `{{index .Config.Labels "serverdock.instance"}}`); got != a.instance {
		t.Errorf("the container's instance label is %q, want the agent's %q", got, a.instance)
	}
	if nets := r.inspectField(c1, `{{range $k, $v := .NetworkSettings.Networks}}{{$k}} {{end}}`); !strings.Contains(nets, "serverdock-"+a.instance[:8]) {
		t.Errorf("the container's networks %q do not include the agent's app network", nets)
	}
	svcID := r.serviceID(ref)
	for _, c := range r.containers(r.hubInstance, 0) {
		if c.Service == i64s(svcID) {
			t.Errorf("the hub's install has a container for %s: %+v", ref, c)
		}
	}
	image1 := r.inspectField(c1, "{{.Image}}")

	// 3. The domain: a certificate from Pebble, issued by the remote server itself.
	r.admin.must("domains.add", map[string]any{"service": ref, "name": host})
	body, leaf := r.waitAnswer(host, 90*time.Second, appAnswer)
	if body != appOf(c1) {
		t.Errorf("HTTPS answers %q, want %q", body, appOf(c1))
	}
	if leaf == nil || !containsName(leaf, host) {
		t.Errorf("the certificate does not name %s: %v", host, leaf)
	}
	// The handshake already verified the chain against Pebble's issuance root alone (edgeClient).
	cl := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest("GET", "http://"+r.edgeHTTP+"/", nil)
	req.Host = host
	if resp, err := cl.Do(req); err != nil {
		t.Errorf("http on the edge: %v", err)
	} else {
		resp.Body.Close()
		if resp.StatusCode/100 != 3 || !strings.HasPrefix(resp.Header.Get("Location"), "https://"+host) {
			t.Errorf("http on the edge answered %d with Location %q, want a redirect to https://%s", resp.StatusCode, resp.Header.Get("Location"), host)
		}
	}
	r.hubNeverServes(t, host)

	// 4. A blue-green redeploy under load: nothing dropped, never back to the old version.
	stop := r.startLoader(host, 8)
	r.admin.must("services.redeploy", map[string]any{"service": ref})
	d2 := r.waitSucceeded(ref, 2, 180*time.Second)
	c2 := r.containerOfDeploy(a.instance, d2.ID)
	if c2 == "" || c2 == c1 {
		t.Fatalf("deploy 2's container %q (deploy 1's %q)", c2, c1)
	}
	r.waitFor("deploy 1's container removed after the drain", 90*time.Second, func() bool { return r.containerOfDeploy(a.instance, d1.ID) == "" })
	time.Sleep(time.Second)
	res := stop()
	if reqs, bad, errs := res.totals(); reqs < 50 || bad != 0 || errs != 0 {
		t.Errorf("the redeploy under load: %d requests, %d non-2xx, %d errors", reqs, bad, errs)
	}
	saw, err := res.neverBack(func(b string) bool { return b == appOf(c2) }, func(b string) bool { return b == appOf(c1) })
	if err != nil {
		t.Error(err)
	}
	if !saw {
		t.Error("no request was answered by deploy 2's container")
	}

	// 5. Rollback to deploy 1 under load: a new container of the same image.
	stop = r.startLoader(host, 8)
	r.admin.must("services.rollback", map[string]any{"service": ref, "to": 1})
	d3 := r.waitSucceeded(ref, 3, 180*time.Second)
	c3 := r.containerOfDeploy(a.instance, d3.ID)
	if c3 == "" || c3 == c1 || c3 == c2 {
		t.Fatalf("the rollback's container %q (c1 %q, c2 %q)", c3, c1, c2)
	}
	if got := r.inspectField(c3, "{{.Image}}"); got != image1 {
		t.Errorf("the rollback runs image %s, want deploy 1's %s", got, image1)
	}
	r.waitFor("deploy 2's container removed after the drain", 90*time.Second, func() bool { return r.containerOfDeploy(a.instance, d2.ID) == "" })
	time.Sleep(time.Second)
	res = stop()
	if reqs, bad, errs := res.totals(); reqs < 50 || bad != 0 || errs != 0 {
		t.Errorf("the rollback under load: %d requests, %d non-2xx, %d errors", reqs, bad, errs)
	}
	saw, err = res.neverBack(func(b string) bool { return b == appOf(c3) }, func(b string) bool { return b == appOf(c2) })
	if err != nil {
		t.Error(err)
	}
	if !saw {
		t.Error("no request was answered by the rollback's container")
	}

	// 6. The certificate state, and the server the service runs on.
	dl := r.admin.must("domains.list", map[string]any{"service": ref})
	found := false
	if ds, ok := dl["domains"].([]any); ok {
		for _, d := range ds {
			if m, _ := d.(map[string]any); m != nil && m["name"] == host {
				found = true
				// Pebble's root is a test CA, not one browsers trust: "not_public" is the honest word for a served certificate.
				if m["state"] != "not_public" {
					t.Errorf("the domain's state is %v, want not_public", m["state"])
				}
			}
		}
	}
	if !found {
		t.Errorf("domains.list does not show %s", host)
	}
	if sv := r.admin.must("services.get", map[string]any{"service": ref}); sv["server"] != server {
		t.Errorf("services.get server is %v, want %s", sv["server"], server)
	}
}

func i64s(n int64) string { return strconv.FormatInt(n, 10) }

func containsName(c *x509.Certificate, name string) bool {
	for _, n := range c.DNSNames {
		if n == name {
			return true
		}
	}
	return false
}

func (r *remoteRig) waitFor(what string, limit time.Duration, cond func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(limit)
	for !cond() {
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// hubNeverServes: the hub's own proxy falls back to the panel certificate for an unknown name, so a
// handshake to it succeeds; what must not happen is that it presents a certificate for the name or serves
// the app.
func (r *remoteRig) hubNeverServes(t *testing.T, host string) {
	t.Helper()
	conn, err := tls.Dial("tcp", r.hubHTTPS, &tls.Config{ServerName: host, InsecureSkipVerify: true})
	if err != nil {
		t.Errorf("a handshake to the hub: %v", err)
	} else {
		certs := conn.ConnectionState().PeerCertificates
		conn.Close()
		if len(certs) > 0 {
			if containsName(certs[0], host) {
				t.Errorf("the hub presents a certificate that names %s", host)
			}
			inter := x509.NewCertPool()
			for _, c := range certs[1:] {
				inter.AddCert(c)
			}
			if _, err := certs[0].Verify(x509.VerifyOptions{Roots: r.root, Intermediates: inter}); err == nil {
				t.Errorf("the hub's certificate for %s chains to Pebble's issuance root", host)
			}
		}
	}
	for _, u := range []string{"http://" + r.hubListen + "/cgi-bin/id", "https://" + r.hubHTTPS + "/cgi-bin/id"} {
		cl := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{ServerName: host, InsecureSkipVerify: true}},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		req, _ := http.NewRequest("GET", u, nil)
		req.Host = host
		resp, err := cl.Do(req)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if strings.HasPrefix(strings.TrimSpace(string(b)), "app-") {
			t.Errorf("the hub (%s) answered %s with an app body", u, host)
		}
	}
}
