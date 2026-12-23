package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/netdata"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// The load test of plan 0040 (make guard-load): a million visitor addresses that a named
// proxy of the admin's own passes on, spread over 60 seconds, while visitors with a pass go
// on. One process per phase: "off" (the app has no protection), "core" (rules, limits, probe
// pack, bans, headers) and "full" (core, a country rule, the browser check and the log). The
// gate is the difference in memory between off and the others. "blocked" is full with a disk
// that takes no write of the log until the end (needs -tags testhooks). The requests are handed to
// the handler in this process, so no connection is measured.
var stallDisk func(*reqlog.Store, <-chan struct{}) // set with -tags testhooks

func TestGuardLoad(t *testing.T) {
	phase := os.Getenv("SERVERDOCK_GUARD_LOAD")
	if phase == "" {
		t.Skip("run by make guard-load")
	}
	const (
		addresses = 1_000_000
		appPerMin = 60_000
		holders   = 20
	)
	duration := time.Minute
	guardMemory.Store(nil)
	a := testApplier(t, Domain{Host: checkedHost, Upstream: "10.0.0.2:80", Guard: 3})
	t.Cleanup(CloseRequestLogs)
	store := RequestLogs(a.base.DataDir)
	blocked := phase == "blocked"
	release := make(chan struct{})
	if blocked {
		if stallDisk == nil {
			t.Fatal("blocked needs -tags testhooks")
		}
		stallDisk(store, release)
		phase = "full"
	}
	on := &edgepolicy.Phase{Mode: edgepolicy.ModeOn}
	p := &edgepolicy.Policy{Version: 1, Proxy: &edgepolicy.OwnProxy{Header: edgepolicy.HeaderForwardedFor, CIDRs: []string{"192.0.2.1/32"}}}
	if phase != "off" {
		p.VisitorPerMin, p.VisitorBurst, p.AppPerMin = 600, 100, appPerMin
		p.Probes, p.Bans = on, on
		p.Headers = &edgepolicy.Headers{NoSniff: true, Referrer: "no-referrer"}
	}
	if phase == "full" {
		p.BrowserCheck = true
		p.Log = &edgepolicy.Log{Mode: edgepolicy.LogAll, Sample: 1, Days: 1, Address: edgepolicy.AddressShort, Country: true}
		p.Rules = []edgepolicy.Rule{{ID: 1, Action: edgepolicy.ActionBlock, Match: edgepolicy.Match{Countries: []string{"AQ"}}}}
	}
	if err := a.SetPolicy(3, p); err != nil {
		t.Fatal(err)
	}
	if phase != "off" {
		guardNow().SetData(netdata.Fake{netdata.Country: {}, netdata.Search: {}, netdata.Tor: {}, netdata.Hosting: {}})
	}
	var reached atomic.Int64 // what the app got: what its limit counts
	request := func(addr netip.Addr, path, cookie string, page bool) int {
		r := httptest.NewRequest("GET", "https://"+checkedHost+path, nil)
		r.RemoteAddr = "192.0.2.1:443"
		r.Header.Set("X-Forwarded-For", addr.String())
		if page {
			r.Header.Set("Accept", "text/html,*/*")
		}
		if cookie != "" {
			r.Header.Set("Cookie", passCookie+"="+cookie)
		}
		r = r.WithContext(context.WithValue(r.Context(), caddyhttp.VarsCtxKey, map[string]any{}))
		w := httptest.NewRecorder()
		if err := serveHost(w, r, caddyhttp.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			reached.Add(1)
			status := http.StatusOK
			if r.URL.Path != "/" {
				status = http.StatusNotFound
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "app")
			return nil
		}), false); err != nil {
			t.Error(err)
		}
		return w.Code
	}
	// The visitors with a pass got it before the flood.
	var passes [holders]string
	if phase == "full" {
		for i := range passes {
			addr := netip.AddrFrom4([4]byte{198, 51, 100, byte(i)})
			w, _ := send(t, "GET", "https://"+checkedHost+"/", "", func(r *http.Request) {
				r.RemoteAddr = "192.0.2.1:443"
				r.Header.Set("X-Forwarded-For", addr.String())
			})
			s := parsePage(t, w.Body.String())
			got := post(t, checkedHost, "t="+s.seed+"&n="+solve(s.puzzle), func(r *http.Request) {
				r.RemoteAddr = "192.0.2.1:443"
				r.Header.Set("X-Forwarded-For", addr.String())
			})
			if passes[i] = passOf(got); passes[i] == "" {
				t.Fatalf("no pass: %d %s", got.Code, got.Body)
			}
		}
	}

	begin := time.Now()
	if blocked {
		time.AfterFunc(duration, func() { close(release) })
	}
	var sent, next atomic.Int64
	var wg sync.WaitGroup
	// More workers than processors, from one counter: the one that the blocked disk holds
	// keeps only its one request.
	for range 4 * runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for {
				i := int(next.Add(1) - 1)
				if i >= addresses {
					return
				}
				// Spread over the whole duration.
				if i%512 == 0 {
					time.Sleep(time.Until(begin.Add(duration * time.Duration(i) / addresses)))
				}
				path := "/"
				if i%10 == 0 {
					path = "/.env"
				} else if i%10 == 1 {
					path = "/gone/" + strconv.Itoa(i)
				}
				sent.Add(1)
				request(netip.AddrFrom4([4]byte{byte(20 + i>>16), byte(i >> 8), byte(i), 1}), path, "", i%2 == 0)
			}
		})
	}
	var asked, answered atomic.Int64
	wg.Go(func() {
		for i := 0; time.Since(begin) < duration; i++ {
			k := i % holders
			asked.Add(1)
			if request(netip.AddrFrom4([4]byte{198, 51, 100, byte(k)}), "/", passes[k], true) == http.StatusOK {
				answered.Add(1)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	wg.Wait()
	took := time.Since(begin)
	live := heap()
	debug.FreeOSMemory() // what is kept, not what the collector had not yet given back
	t.Logf("phase %s: %d requests from new addresses in %s, %d reached the app (its limit allows %d), pass holders answered %d of %d, live heap %d KiB, %s",
		os.Getenv("SERVERDOCK_GUARD_LOAD"), sent.Load(), took.Round(time.Second), reached.Load(), int(float64(appPerMin)*took.Minutes())+min(appPerMin/10, 1<<16-1),
		answered.Load(), asked.Load(), live/1024, memory(t))
	if limit := int64(float64(appPerMin)*took.Minutes()) + appPerMin/10; phase != "off" && (reached.Load() < limit*95/100 || reached.Load() > limit*105/100) {
		t.Errorf("the app's limit: %d reached the app, %d allowed", reached.Load(), limit)
	}
	// A blocked disk may hold the one request that writes; everyone else goes on.
	if phase != "core" && answered.Load() < asked.Load() {
		t.Errorf("visitors with a pass: %d of %d answered", answered.Load(), asked.Load())
	}
}

// memory is what Linux says of this process's resident memory, now and at its peak.
func memory(t *testing.T) string {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Log(err)
		return ""
	}
	var out []string
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.HasPrefix(line, "VmRSS") || strings.HasPrefix(line, "VmHWM") {
			out = append(out, strings.Join(strings.Fields(line), " "))
		}
	}
	return strings.Join(out, ", ")
}
