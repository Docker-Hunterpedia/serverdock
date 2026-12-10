package main

import (
	"context"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// allow_private still refuses loopback, link-local (cloud metadata) and the
// unspecified address; without it a private address is refused at the dial.
func TestS3DialerRules(t *testing.T) {
	for addr, ok := range map[string]bool{
		"10.0.0.5:9000": true, "192.168.1.20:443": true, "[fd00::1]:9000": true, "203.0.113.9:443": true,
		"127.0.0.1:9000": false, "[::1]:9000": false, "169.254.169.254:80": false, "0.0.0.0:9000": false, "[fe80::1]:9000": false,
	} {
		if err := privateControl("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("allow_private %s: %v", addr, err)
		}
	}
	if err := privateControl("udp", "10.0.0.5:53", nil); err == nil {
		t.Error("udp accepted")
	}
	st, err := store.Open(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	dial := s3Dialer(st, nil)(false)
	_, err = dial(context.Background(), "tcp", "10.0.0.5:9000")
	if err == nil || !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("a private address was dialed without allow_private: %v", err)
	}
}
