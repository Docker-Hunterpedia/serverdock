package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

type discardResponse struct{ h http.Header }

func (d discardResponse) Header() http.Header       { return d.h }
func (discardResponse) Write(b []byte) (int, error) { return len(b), nil }
func (discardResponse) WriteHeader(int)             {}

// BenchmarkHostLookup is one request of the host table's handler on :443, answered with a
// static page, among 200 names: an exact name, a name nobody has, and (plan 0041) a name a
// wildcard serves.
func BenchmarkHostLookup(b *testing.B) {
	ds := make([]Domain, 0, 200)
	for i := range 199 {
		ds = append(ds, Domain{Host: fmt.Sprintf("app%d.example.net", i)})
	}
	ds = append(ds, Domain{Host: "*.example.com"})
	old := hosts.Load()
	hosts.Store(newHostTable(ds, "", false))
	b.Cleanup(func() { hosts.Store(old) })
	for _, c := range []struct{ name, host string }{{"exact", "app100.example.net"}, {"unknown", "nobody.example.org"}, {"wildcard", "shop.example.com"}} {
		b.Run(c.name, func(b *testing.B) {
			r := httptest.NewRequest("GET", "https://"+c.host+"/", nil)
			w := discardResponse{h: http.Header{}}
			b.ReportAllocs()
			for b.Loop() {
				_ = serveHost(w, r, nil, false)
			}
		})
	}
}
