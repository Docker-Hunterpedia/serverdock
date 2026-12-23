package cloudflare

import (
	"context"
	"net"
	"net/http"
	"testing"
)

// The transport of a real API dials public addresses only and takes no proxy.
func TestThePinnedTransportReachesOnlyPublicAddresses(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	a := &API{}
	a.init()
	tr, ok := a.rt.(*http.Transport)
	if !ok || tr.Proxy != nil || tr.DialContext == nil {
		t.Fatalf("transport = %#v", a.rt)
	}
	c, err := tr.DialContext(context.Background(), "tcp", l.Addr().String())
	if err == nil {
		c.Close()
		t.Fatal("a loopback address was reached")
	}
}
