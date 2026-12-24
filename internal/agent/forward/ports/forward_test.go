package ports

import (
	"context"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// A MySQL port passes its start on and asks about its target: no TLS is ended here.
func TestAMySQLPortChecksItsTarget(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	asked := false
	f := agentops.PortForward{Proto: "tcp", Port: 3306, Target: "172.18.0.2:3306", Allow: []string{"192.0.2.0/24"},
		Mode: agentops.PortModeMySQL, Verify: func(context.Context) error { asked = true; return nil }}
	x, why, err := s.forward(f)
	if err != nil || why != "" || !x.Database || x.Greet == nil || x.Handshake != nil || x.Verify == nil {
		t.Fatal(x, why, err)
	}
	if err := x.Verify(context.Background()); err != nil || !asked {
		t.Fatal("not the list's check:", err)
	}
	f.Verify = nil
	if _, _, err := s.forward(f); err == nil {
		t.Error("a target nothing checks was taken")
	}
}
