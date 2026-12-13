package proxy

import (
	"os"
	"testing"
)

// The program's main registers the certificate check (no init() in this package); tests do it here.
func TestMain(m *testing.M) {
	RegisterCertCheck()
	os.Exit(m.Run())
}
