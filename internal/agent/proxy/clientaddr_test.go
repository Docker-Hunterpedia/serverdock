package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Plan 0041 step 41-S: Visitor answers with the connection's own address, StripForged changes
// nothing, and a direct request costs no allocation.
func TestVisitorIsThePeerForNow(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "[::ffff:192.0.2.7]:4711"
	r.Header.Set("Cf-Connecting-Ip", "203.0.113.1")
	r.Header.Set("X-Forwarded-For", "203.0.113.2")
	v := Visitor(r, ClientEdge{Proxied: true})
	if v.Addr.String() != "192.0.2.7" || v.Peer != v.Addr || v.Via != ViaDirect || v.Facts != (EdgeFacts{}) {
		t.Errorf("%+v", v)
	}
	before := r.Header.Clone()
	StripForged(r, v)
	if len(r.Header) != len(before) || r.Header.Get("X-Forwarded-For") != "203.0.113.2" {
		t.Errorf("headers changed: %v", r.Header)
	}
	if n := testing.AllocsPerRun(100, func() { Visitor(r, ClientEdge{}) }); n != 0 {
		t.Errorf("%v allocations a request", n)
	}
	if v := Visitor(&http.Request{RemoteAddr: "@"}, ClientEdge{}); v.Via != ViaUnknown || v.Addr.IsValid() {
		t.Errorf("no address: %+v", v)
	}
	if s := (Config{}).tunnelServer(nil); s != nil {
		t.Errorf("a tunnel server: %v", s)
	}
}
