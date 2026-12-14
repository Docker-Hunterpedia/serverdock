package agentops

import (
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

type fakeIdentity struct {
	csr        string
	installErr error
	installed  []string
}

func (f *fakeIdentity) NewCSR() (string, error) { return f.csr, nil }
func (f *fakeIdentity) Install(c, ca string) error {
	f.installed = append(f.installed, c, ca)
	return f.installErr
}

func TestIdentityOpsOnlyOnARemoteAgentWithAnIdentity(t *testing.T) {
	r := newRig(t, func(d *Deps) { d.Identity = &fakeIdentity{csr: "x"} })
	if _, err := r.rawCall(agent.OpIdentityCSR, nil); err == nil {
		t.Error("the local agent served identity_csr")
	}
	r = newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote = true })
	infoDocker(r.fd)
	if _, err := r.rawCall(agent.OpIdentityCSR, nil); err == nil {
		t.Error("served without an identity")
	}
	raw, _ := r.rawCall(agent.OpServerInfo, nil)
	if info, _ := agent.DecodeServerInfo(raw); info.HasCap(agent.CapIdentity) {
		t.Error("identity/1 listed without an identity")
	}
}

func TestIdentityOps(t *testing.T) {
	f := &fakeIdentity{csr: "-----BEGIN CERTIFICATE REQUEST-----\nAAAA\n-----END CERTIFICATE REQUEST-----\n"}
	r := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote = true; d.Identity = f })
	infoDocker(r.fd)
	raw, err := r.rawCall(agent.OpServerInfo, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := agent.DecodeServerInfo(raw); err != nil || !info.HasCap(agent.CapIdentity) {
		t.Fatalf("identity/1 not listed: %v", err)
	}
	raw, err = r.rawCall(agent.OpIdentityCSR, nil)
	if err != nil {
		t.Fatal(err)
	}
	var res agent.IdentityCSRResult
	if err := agent.DecodeArgs(raw, &res); err != nil || res.CSR != f.csr {
		t.Fatalf("csr: %q %v", res.CSR, err)
	}
	if _, err := r.rawCall(agent.OpIdentityInstall, agent.IdentityInstallArgs{Certificate: "c", CA: "ca"}); err != nil {
		t.Fatal(err)
	}
	if len(f.installed) != 2 || f.installed[0] != "c" {
		t.Fatalf("installed %v", f.installed)
	}
	// A refusal is "invalid" with the reason.
	f.installErr = errors.Join(agent.ErrInvalidInstall, errors.New("signed by a CA other than the pinned one"))
	_, err = r.rawCall(agent.OpIdentityInstall, agent.IdentityInstallArgs{Certificate: "c", CA: "ca"})
	var oe *agent.OpError
	if !errors.As(err, &oe) || oe.Code != agent.CodeInvalid || !strings.Contains(oe.Msg, "pinned") {
		t.Fatalf("refusal: %v", err)
	}
	// An oversized or empty request is refused before the identity sees it.
	f.installed = nil
	for _, a := range []agent.IdentityInstallArgs{{}, {Certificate: strings.Repeat("A", agent.MaxIdentityInstall+1), CA: "ca"}} {
		if _, err := r.rawCall(agent.OpIdentityInstall, a); err == nil {
			t.Errorf("accepted %d bytes", len(a.Certificate))
		}
	}
	if len(f.installed) != 0 {
		t.Fatal("the identity saw a refused request")
	}
}
