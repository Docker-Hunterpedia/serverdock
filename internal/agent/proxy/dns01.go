package proxy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/certmagic"
	"github.com/libdns/libdns"
)

// The DNS check (plan 0041): certmagic asks dns.providers.serverdock for a TXT record, and it
// passes the name and the value to a function in this process. No token and no address of a
// DNS provider is ever in Caddy's configuration.

// DNS01 sets and removes one TXT record of a DNS check. name is absolute, without the final dot.
type DNS01 interface {
	PresentTXT(ctx context.Context, name, value string) error
	CleanUpTXT(ctx context.Context, name, value string) error
}

var dns01 atomic.Pointer[DNS01]

// SetDNS01 says who makes the records of this process's DNS checks.
func SetDNS01(d DNS01) { dns01.Store(&d) }

// dns01Resolvers replaces the zone's own name servers in certmagic's checks; only tests set it.
var dns01Resolvers []string

const dnsModuleName = "serverdock"

// DNSProvider is dns.providers.serverdock.
type DNSProvider struct{}

// CaddyModule implements caddy.Module.
func (DNSProvider) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "dns.providers." + dnsModuleName, New: func() caddy.Module { return new(DNSProvider) }}
}

// AppendRecords implements libdns.RecordAppender.
func (DNSProvider) AppendRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	return eachTXT(zone, recs, func(d DNS01, name, value string) error {
		err := d.PresentTXT(ctx, name, value)
		notePresent(name, err)
		return err
	})
}

// DeleteRecords implements libdns.RecordDeleter.
func (DNSProvider) DeleteRecords(ctx context.Context, zone string, recs []libdns.Record) ([]libdns.Record, error) {
	return eachTXT(zone, recs, func(d DNS01, name, value string) error { return d.CleanUpTXT(ctx, name, value) })
}

func eachTXT(zone string, recs []libdns.Record, do func(d DNS01, name, value string) error) ([]libdns.Record, error) {
	d := dns01.Load()
	if d == nil || *d == nil {
		return nil, errors.New("this server makes no DNS checks")
	}
	for i, r := range recs {
		rr := r.RR()
		if rr.Type != "TXT" {
			return recs[:i], fmt.Errorf("a DNS check writes TXT records only")
		}
		if err := do(*d, strings.TrimSuffix(libdns.AbsoluteName(rr.Name, zone), "."), rr.Data); err != nil {
			return recs[:i], err
		}
	}
	return recs, nil
}

var _ certmagic.DNSProvider = DNSProvider{}
