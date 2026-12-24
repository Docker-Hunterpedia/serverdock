package proxy

import (
	"os"
	"testing"

	"github.com/caddyserver/certmagic"
)

// The program's main registers the certificate check (no init() in this package); tests do it here.
// A site without an ACME directory of its own would order at the real Let's Encrypt: in tests the
// default is a closed port on this machine, so no test can reach a real certificate authority.
func TestMain(m *testing.M) {
	RegisterCertCheck()
	certmagic.DefaultACME.CA = "https://127.0.0.1:1/directory"
	certmagic.DefaultACME.TestCA = certmagic.DefaultACME.CA
	os.Exit(m.Run())
}
