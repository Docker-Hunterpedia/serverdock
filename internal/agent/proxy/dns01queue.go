package proxy

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The DNS check on an enrolled server (plan 0041). The zone's token stays on the hub, and an
// agent cannot call the hub: the records its proxy needs wait here until the hub asks for them
// with dns01_next, and the answer comes back in the hub's next question. The queue belongs to
// the process, so it survives a load of the proxy.

// maxDNSAsked bounds the records that wait for the hub.
const maxDNSAsked = 32

// dnsHubAway is how long a record waits with no hub asking before its order fails; tests
// shorten it.
var dnsHubAway = 5 * time.Minute

type dnsAsked struct {
	req     proxyspec.DNS01Request
	offered bool
	answer  chan proxyspec.DNS01Done // buffered: one answer
}

var dnsQueue struct {
	mu     sync.Mutex
	last   int64
	asked  []*dnsAsked
	added  chan struct{} // closed and replaced when a record is added
	parked int           // questions of the hub that wait now
	seen   time.Time     // when one last began or ended
}

// HubDNS is the DNS01 of an enrolled server: the hub makes the records.
func HubDNS() DNS01 { return hubDNS{} }

type hubDNS struct{}

// PresentTXT implements DNS01.
func (hubDNS) PresentTXT(ctx context.Context, name, value string) error {
	return askHub(ctx, proxyspec.DNS01Present, name, value)
}

// CleanUpTXT implements DNS01.
func (hubDNS) CleanUpTXT(ctx context.Context, name, value string) error {
	return askHub(ctx, proxyspec.DNS01Cleanup, name, value)
}

func dnsErr(code, why string) error {
	return &domains.CheckError{Code: code, Err: errors.New(why)}
}

// askHub queues one record and waits for the hub's answer. The record is offered again until
// it is answered, and withdrawn when ctx ends (the order gave up).
func askHub(ctx context.Context, op, name, value string) error {
	q := &dnsQueue
	q.mu.Lock()
	if len(q.asked) >= maxDNSAsked {
		q.mu.Unlock()
		return dnsErr(domains.CodeDNSAPIDown, "too many DNS records wait for the ServerDock server")
	}
	if q.last == 0 { // from the clock: an answer meant for the process before matches nothing
		q.last = time.Now().UnixMicro()
	}
	q.last++
	a := &dnsAsked{req: proxyspec.DNS01Request{ID: q.last, Op: op, Name: name, Value: value}, answer: make(chan proxyspec.DNS01Done, 1)}
	q.asked = append(q.asked, a)
	if q.added != nil {
		close(q.added)
		q.added = nil
	}
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.asked = slices.DeleteFunc(q.asked, func(x *dnsAsked) bool { return x == a })
		q.mu.Unlock()
	}()
	since := time.Now()
	t := time.NewTimer(dnsHubAway)
	defer t.Stop()
	for {
		select {
		case d := <-a.answer:
			if d.OK {
				return nil
			}
			code := d.Code
			if !domains.IsDNSCheckCode(code) {
				code = domains.CodeDNSAPIDown
			}
			return dnsErr(code, "the ServerDock server did not make the DNS record")
		case <-ctx.Done():
			q.mu.Lock()
			offered := a.offered
			q.mu.Unlock()
			if !offered {
				return dnsErr(domains.CodeDNSHubAway, "the ServerDock server was not reachable")
			}
			return dnsErr(domains.CodeDNSAPIDown, "the DNS record was not made in time")
		case <-t.C:
			q.mu.Lock()
			last := since
			if q.seen.After(last) {
				last = q.seen
			}
			left := dnsHubAway - time.Since(last)
			if q.parked > 0 {
				left = dnsHubAway
			}
			q.mu.Unlock()
			if left <= 0 {
				return dnsErr(domains.CodeDNSHubAway, "the ServerDock server was not reachable")
			}
			t.Reset(left)
		}
	}
}

// DNS01Next answers the hub's dns01_next: it takes the answer to the record before (nil: none)
// and waits at most wait for the oldest one that is not answered yet. A record whose offer was
// lost is offered again. An empty result: there is none.
func (a *Applier) DNS01Next(ctx context.Context, wait time.Duration, done *proxyspec.DNS01Done) (proxyspec.DNS01Request, error) {
	q := &dnsQueue
	q.mu.Lock()
	q.parked++
	q.seen = time.Now()
	defer func() {
		q.mu.Lock()
		q.parked--
		q.seen = time.Now()
		q.mu.Unlock()
	}()
	if done != nil {
		if i := slices.IndexFunc(q.asked, func(x *dnsAsked) bool { return x.req.ID == done.ID && x.offered }); i >= 0 {
			q.asked[i].answer <- *done
			q.asked = slices.Delete(q.asked, i, i+1)
		}
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		if len(q.asked) > 0 {
			q.asked[0].offered = true
			req := q.asked[0].req
			q.mu.Unlock()
			return req, nil
		}
		if q.added == nil {
			q.added = make(chan struct{})
		}
		added := q.added
		q.mu.Unlock()
		select {
		case <-added:
		case <-t.C:
			return proxyspec.DNS01Request{}, nil
		case <-ctx.Done():
			return proxyspec.DNS01Request{}, ctx.Err()
		}
		q.mu.Lock()
	}
}
