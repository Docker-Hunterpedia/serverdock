package cfanalytics

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/cfanalytics/cfatest"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store/storetest"
)

const (
	token  = "analytics-token-0123456789"
	zoneID = "0123456789abcdef0123456789abcdef"
	ray    = "230b030023ae2822"
)

type rig struct {
	*Service
	fake *cfatest.Server
	now  time.Time
	logs bytes.Buffer
}

func newRig(t *testing.T) *rig {
	t.Helper()
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{fake: cfatest.New(token, zoneID), now: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	r.Service = New(Deps{DB: storetest.Open(t), Box: box, Log: slog.New(slog.NewTextHandler(&r.logs, nil))},
		Options{API: r.fake.API(), Now: func() time.Time { return r.now }, HidePath: func(p string) string { return "hid:" + p }})
	return r
}

func (r *rig) zone(t *testing.T) Zone {
	t.Helper()
	z, err := r.SetZone(context.Background(), ZoneIn{Label: "shop", ZoneID: zoneID, Token: token})
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func event(over map[string]any) map[string]any {
	e := map[string]any{"action": "block", "clientAsn": "5089", "clientCountryName": "GB", "clientIP": "203.0.113.69",
		"clientRequestHTTPHost": "shop.example.com", "clientRequestPath": "/a", "datetime": "2026-12-20T11:00:00Z",
		"source": "waf", "userAgent": "curl/8", "rayName": ray}
	for k, v := range over {
		e[k] = v
	}
	return e
}

// clean fails when anything Cloudflare wrote, or the token, is in s.
func noLeak(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, cfatest.Message) || strings.Contains(s, token) {
		t.Fatalf("leaked: %q", s)
	}
}

func TestSetZone(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	if !z.HasToken || z.Limits == nil || !z.Limits.RaySearch() || z.LimitsAt.IsZero() {
		t.Fatalf("zone = %+v", z)
	}
	q := r.fake.Requests()
	if len(q) != 1 || q[0].Host != "https://api.cloudflare.com" || q[0].Path != "/client/v4/graphql" || q[0].Token != token || q[0].Variables["zoneTag"] != zoneID {
		t.Fatalf("requests = %+v", q)
	}
	var sealed []byte
	if err := r.db.R.QueryRow(`SELECT token FROM cf_analytics`).Scan(&sealed); err != nil || bytes.Contains(sealed, []byte(token)) {
		t.Fatalf("token at rest: %v", err)
	}
	list, _ := r.Zones(ctx)
	b, _ := json.Marshal(list)
	noLeak(t, string(b))
	noLeak(t, fmt.Sprintf("%v %+v %#v", ZoneIn{Token: token}, ZoneIn{Token: token}, ZoneIn{Token: token}))

	// The same zone again replaces label and token; no second row.
	if z2, err := r.SetZone(ctx, ZoneIn{Label: "shop 2", ZoneID: zoneID, Token: token}); err != nil || z2.ID != z.ID || z2.Label != "shop 2" {
		t.Fatalf("again: %+v %v", z2, err)
	}
	if err := r.RemoveZone(ctx, z.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.RemoveZone(ctx, z.ID); !errors.Is(err, ErrNoZone) {
		t.Fatalf("remove twice: %v", err)
	}
}

func TestSetZoneRefuses(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		in   ZoneIn
		set  func(*cfatest.Server)
		want error
	}{
		"label":       {in: ZoneIn{Label: "a\x1bb", ZoneID: zoneID, Token: token}},
		"no label":    {in: ZoneIn{Label: " ", ZoneID: zoneID, Token: token}},
		"zone id":     {in: ZoneIn{Label: "a", ZoneID: "../zones", Token: token}},
		"token":       {in: ZoneIn{Label: "a", ZoneID: zoneID, Token: "a\r\nb"}},
		"wrong token": {in: ZoneIn{Label: "a", ZoneID: zoneID, Token: "another-token-0123456789"}, want: cloudflare.ErrRefused},
		"other zone":  {in: ZoneIn{Label: "a", ZoneID: strings.Repeat("f", 32), Token: token}, want: cloudflare.ErrRefused},
		"not enabled": {in: ZoneIn{Label: "a", ZoneID: zoneID, Token: token}, set: func(f *cfatest.Server) { f.Disabled = true }, want: ErrNotEnabled},
	} {
		r := newRig(t)
		if c.set != nil {
			r.fake.Set(c.set)
		}
		_, err := r.SetZone(ctx, c.in)
		var input *InputError
		if c.want == nil && !errors.As(err, &input) || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		noLeak(t, err.Error()+r.logs.String())
		if list, _ := r.Zones(ctx); len(list) != 0 {
			t.Errorf("%s: stored", name)
		}
	}
}

func TestEightZones(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	set := func(i int) error {
		id := fmt.Sprintf("%032x", i)
		r.fake.Set(func(f *cfatest.Server) { f.Zone = id })
		_, err := r.SetZone(ctx, ZoneIn{Label: "z", ZoneID: id, Token: token})
		return err
	}
	for i := range MaxZones {
		if err := set(i); err != nil {
			t.Fatal(err)
		}
	}
	if err := set(MaxZones); !errors.Is(err, ErrTooManyZones) {
		t.Fatalf("ninth: %v", err)
	}
	if err := set(0); err != nil {
		t.Fatalf("a known one again: %v", err)
	}
}

func TestLookup(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	r.fake.Set(func(f *cfatest.Server) {
		f.Events = []map[string]any{
			event(map[string]any{"clientRequestPath": "/p?token=1", "userAgent": "a\x1b[31m\u202e" + strings.Repeat("x", 4000), "ruleId": "r1"}),
			event(map[string]any{"rayName": "ffffffffffffffff", "clientIP": "198.51.100.1", "clientRequestHTTPHost": "other.example"}),
		}
	})
	for _, q := range []Query{
		{Kind: KindRay, Value: "230B030023AE2822-SJC"},
		{Kind: KindAddress, Value: "::ffff:203.0.113.69"},
		{Kind: KindBlocked, Value: "Shop.Example.com."},
	} {
		res, err := r.Lookup(ctx, z.ID, q)
		if err != nil || len(res.Events) != 1 || res.Cut || res.More {
			t.Fatalf("%s: %+v %v", q.Kind, res, err)
		}
		e := res.Events[0]
		if e.Path != "hid:/p" || e.Ray != ray || e.RuleID != "r1" || len(e.UserAgent) > 200 || strings.ContainsAny(e.UserAgent, "\x1b\u202e") {
			t.Fatalf("event = %+v", e)
		}
		sent := r.fake.Requests()
		last := sent[len(sent)-1]
		if strings.Contains(last.Query, "clientRequestQuery") || strings.Contains(last.Query, "Groups") || !strings.Contains(last.Query, "limit: 100,") {
			t.Fatalf("query = %s", last.Query)
		}
		f := last.Variables["filter"].(map[string]any)
		if f["datetime_geq"] != "2026-12-19T12:00:00Z" || f["datetime_leq"] != "2026-12-20T12:00:00Z" {
			t.Fatalf("filter = %v", f)
		}
		want := map[string]string{KindRay: "rayName", KindAddress: "clientIP", KindBlocked: "clientRequestHTTPHost"}[q.Kind]
		if _, ok := f[want]; !ok {
			t.Fatalf("filter = %v", f)
		}
	}
	if list, _ := r.Zones(ctx); list[0].LastUsedAt.IsZero() || list[0].LastError != "" {
		t.Fatalf("zone = %+v", list[0])
	}
}

// What a person types is only ever a variable or refused.
func TestValuesAreNotQueryText(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	for _, v := range []string{`x" }) { viewer { accounts { id } } } #`, `a.example"}`, "$zoneTag", "1.2.3.4) {", "fe80::1%eth0", ""} {
		for _, k := range []string{KindRay, KindAddress, KindBlocked, "other"} {
			var input *InputError
			if _, err := r.Lookup(ctx, z.ID, Query{Kind: k, Value: v}); !errors.As(err, &input) {
				t.Fatalf("%s %q: %v", k, v, err)
			}
		}
	}
	if n := len(r.fake.Requests()); n != 1 {
		t.Fatalf("%d requests", n)
	}
}

func TestRange(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	l := Limits{MaxDuration: 3 * 86400, NotOlderThan: 31 * 86400}
	for name, c := range map[string]struct {
		from, to, wantFrom, wantTo time.Time
		cut                        bool
		err                        bool
	}{
		"default":    {wantFrom: now.Add(-day), wantTo: now},
		"too long":   {from: now.Add(-10 * day), wantFrom: now.Add(-3 * day), wantTo: now, cut: true},
		"too old":    {from: now.Add(-40 * day), to: now.Add(-30 * day), wantFrom: now.Add(-31*day + time.Minute), wantTo: now.Add(-30 * day), cut: true},
		"future end": {from: now.Add(-day), to: now.Add(day), wantFrom: now.Add(-day), wantTo: now},
		"all gone":   {from: now.Add(-60 * day), to: now.Add(-50 * day), err: true},
		"backwards":  {from: now, to: now.Add(-day), err: true},
		"ahead":      {from: now.Add(day), to: now.Add(2 * day), err: true},
	} {
		f, to, cut, err := clamp(c.from, c.to, now, l)
		if (err != nil) != c.err || err == nil && (!f.Equal(c.wantFrom) || !to.Equal(c.wantTo) || cut != c.cut) {
			t.Errorf("%s: %v %v %v %v", name, f, to, cut, err)
		}
	}
}

func TestZoneLimitsAreUsed(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	r.fake.Set(func(f *cfatest.Server) { f.MaxPageSize, f.Fields = 2, nil })
	z := r.zone(t)
	r.fake.Set(func(f *cfatest.Server) { f.Events = []map[string]any{event(nil), event(nil), event(nil)} })
	if _, err := r.Lookup(ctx, z.ID, Query{Kind: KindRay, Value: ray}); !errors.Is(err, ErrNoRayField) {
		t.Fatalf("ray without the field: %v", err)
	}
	res, err := r.Lookup(ctx, z.ID, Query{Kind: KindAddress, Value: "203.0.113.69", From: r.now.Add(-20 * 24 * time.Hour)})
	if err != nil || len(res.Events) != 2 || !res.More || !res.Cut || res.To.Sub(res.From) != 72*time.Hour {
		t.Fatalf("%+v %v", res, err)
	}
	last := r.fake.Requests()[1]
	if !strings.Contains(last.Query, "limit: 2,") || strings.Contains(last.Query, "rayName") || strings.Contains(last.Query, "ruleId") {
		t.Fatalf("query = %s", last.Query)
	}
	// A day later the limits are asked again, once.
	r.now = r.now.Add(25 * time.Hour)
	r.fake.Set(func(f *cfatest.Server) { f.Fields = []string{"rayName"} })
	for range 2 {
		if _, err := r.Lookup(ctx, z.ID, Query{Kind: KindRay, Value: ray}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.fake.Requests()); n != 5 {
		t.Fatalf("%d requests", n)
	}
}

func TestFailures(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		reply cfatest.Reply
		want  error
	}{
		"200 with errors":  {cfatest.Reply{Status: 200, Error: "something new"}, cloudflare.ErrRejected},
		"200 data + error": {cfatest.Reply{Status: 200, Body: `{"data":{"viewer":{"zones":[{"firewallEventsAdaptive":[]}]}},"errors":[{"message":"x"}]}`}, cloudflare.ErrRejected},
		"plan":             {cfatest.Reply{Status: 200, Error: "does not have access to the path"}, ErrNotEnabled},
		"permission":       {cfatest.Reply{Status: 403, Error: "zones [...] are not authorized"}, cloudflare.ErrRefused},
		"rest-shaped 401":  {cfatest.Reply{Status: 401, Body: `{"success":false,"errors":[{"code":10000}]}`}, cloudflare.ErrRefused},
		"too old":          {cfatest.Reply{Status: 400, Error: "cannot request data older than 2678400s"}, ErrRange},
		"server":           {cfatest.Reply{Status: 503, Error: "x"}, cloudflare.ErrUnreachable},
		"redirect":         {cfatest.Reply{Status: 302, Location: "https://evil.example/", Error: "x"}, cloudflare.ErrRejected},
		"not json":         {cfatest.Reply{Status: 200, Body: "<html>" + cfatest.Message}, cloudflare.ErrBadAnswer},
		"no zones":         {cfatest.Reply{Status: 200, Body: `{"data":{"viewer":{"zones":[]}},"errors":null}`}, cloudflare.ErrRefused},
		"code 9109":        {cfatest.Reply{Status: 400, Body: `{"success":false,"errors":[{"code":9109}]}`}, cloudflare.ErrRefused},
		"too large":        {cfatest.Reply{Status: 200, Body: `{"data":"` + strings.Repeat("x", cloudflare.MaxAnswer) + `"}`}, cloudflare.ErrBadAnswer},
		"429":              {cfatest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "1", Error: "x"}, cloudflare.ErrRateLimited},
		"budget in a 200":  {cfatest.Reply{Status: 200, Error: "rate limiter budget depleted, try again after 5 minutes"}, cloudflare.ErrRateLimited},
	} {
		r := newRig(t)
		z := r.zone(t)
		r.fake.Next(c.reply)
		want := 2
		if name == "too large" {
			r.fake.Next(c.reply)
			want = 3
		}
		_, err := r.Lookup(ctx, z.ID, Query{Kind: KindAddress, Value: "203.0.113.69"})
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v", name, err)
			continue
		}
		list, _ := r.Zones(ctx)
		noLeak(t, err.Error()+list[0].LastError+r.logs.String())
		if list[0].LastError != err.Error() {
			t.Errorf("%s: last error %q", name, list[0].LastError)
		}
		if n := len(r.fake.Requests()); n != want {
			t.Errorf("%s: %d requests (a redirect followed?)", name, n)
		}
	}
}

func TestQuietAfterTooMany(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	q := Query{Kind: KindAddress, Value: "203.0.113.69"}
	// The transport's own pause would end with Retry-After; the quiet time here is 5 minutes.
	r.fake.Next(cfatest.Reply{Status: 200, Error: "rate limiter budget depleted"})
	for _, after := range []time.Duration{0, time.Minute, Quiet - time.Minute - time.Second} {
		r.now = r.now.Add(after)
		if _, err := r.Lookup(ctx, z.ID, q); !errors.Is(err, cloudflare.ErrRateLimited) {
			t.Fatalf("after %s: %v", after, err)
		}
	}
	if n := len(r.fake.Requests()); n != 2 {
		t.Fatalf("%d requests in the quiet time", n)
	}
	r.now = r.now.Add(Quiet)
	if _, err := r.Lookup(ctx, z.ID, q); err != nil {
		t.Fatal(err)
	}
}

func TestPerMinute(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t) // the check counts as one
	q := Query{Kind: KindAddress, Value: "203.0.113.69"}
	for range PerMinute - 1 {
		if _, err := r.Lookup(ctx, z.ID, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.Lookup(ctx, z.ID, q); !errors.Is(err, cloudflare.ErrRateLimited) {
		t.Fatalf("21st: %v", err)
	}
	r.now = r.now.Add(time.Minute)
	if _, err := r.Lookup(ctx, z.ID, q); err != nil {
		t.Fatal(err)
	}
}

func TestNoTokenNoHidingNoZone(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	r.fake.Set(func(f *cfatest.Server) {
		f.Events = []map[string]any{event(map[string]any{"clientRequestPath": "/reset/secret"})}
	})
	r.hide = nil
	q := Query{Kind: KindAddress, Value: "203.0.113.69"}
	if res, err := r.Lookup(ctx, z.ID, q); err != nil || res.Events[0].Path != "[hidden]" {
		t.Fatalf("without hiding: %+v %v", res, err)
	}
	if _, err := r.Lookup(ctx, z.ID+1, q); !errors.Is(err, ErrNoZone) {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	before := slices.Clone(mustZones(t, r))
	r.now = r.now.Add(time.Hour)
	if _, err := r.Lookup(cctx, z.ID, q); err == nil {
		t.Fatal("canceled lookup worked")
	}
	if after := mustZones(t, r); !after[0].LastUsedAt.Equal(before[0].LastUsedAt) {
		t.Fatal("a call that was given up was recorded")
	}
	if _, err := r.db.W.Exec(`UPDATE cf_analytics SET token = NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Lookup(ctx, z.ID, q); !errors.Is(err, ErrNoToken) {
		t.Fatal(err)
	}
}

func mustZones(t *testing.T, r *rig) []Zone {
	t.Helper()
	z, err := r.Zones(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func FuzzParse(f *testing.F) {
	f.Add(200, []byte(`{"data":{"viewer":{"zones":[{"firewallEventsAdaptive":[{"action":"block","clientIP":"::1","rayName":"230b030023ae2822-SJC","datetime":"2026-01-01T00:00:00Z","clientRequestPath":"/a?b"}]}]}},"errors":null}`))
	f.Add(200, []byte(`{"data":{"viewer":{"zones":[{"settings":{"firewallEventsAdaptive":{"enabled":true,"maxDuration":-1}}}]}}}`))
	f.Add(403, []byte(`{"errors":[{"message":"not authorized"}]}`))
	f.Add(200, []byte(`{"data":{"viewer":{"zones":[null]}},"errors":[null]}`))
	f.Fuzz(func(t *testing.T, status int, raw []byte) {
		a, err := parse(status, raw)
		if err != nil {
			if len(err.Error()) > 300 {
				t.Fatal("long error")
			}
			return
		}
		for _, z := range a.Data.Viewer.Zones {
			if z.Events == nil {
				continue
			}
			out := events(*z.Events, 5, func(p string) string { return p })
			if len(out) > 5 {
				t.Fatal("unbounded")
			}
			for _, e := range out {
				for _, s := range []string{e.Action, e.Source, e.RuleID, e.Country, e.ASN, e.Method, e.Host, e.UserAgent, e.Path, e.Ray, e.Address} {
					if len(s) > 1024 || strings.ContainsAny(s, "\x00\x1b\r\n\u202e") {
						t.Fatalf("not clean: %q", s)
					}
				}
			}
		}
	})
}

func TestAnEmptyAnswerNamesTheTime(t *testing.T) {
	if DefaultRange != 24*time.Hour {
		t.Fatal("the texts name 24 hours")
	}
	for _, s := range []string{NoneForRay, None} {
		if !strings.Contains(s, "in that time (the last 24 hours when no time is given)") {
			t.Errorf("%q", s)
		}
	}
}

func TestBlockedAsksForBothSpellings(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	if _, err := r.Lookup(ctx, z.ID, Query{Kind: KindBlocked, Value: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(r.fake.Requests()[1].Variables["filter"].(map[string]any)["action_in"])
	for _, want := range []string{"managedchallenge ", "managed_challenge "} {
		if !strings.Contains(got, want) {
			t.Errorf("%s lacks %s", got, want)
		}
	}
}

func TestTooLargeIsAskedAgainForTen(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	r.fake.Set(func(f *cfatest.Server) { f.Events = []map[string]any{event(nil)} })
	r.fake.Next(cfatest.Reply{Status: 200, Body: strings.Repeat(" ", cloudflare.MaxAnswer+1)})
	res, err := r.Lookup(ctx, z.ID, Query{Kind: KindAddress, Value: "203.0.113.69"})
	if err != nil || len(res.Events) != 1 || !res.More || res.Cut {
		t.Fatalf("%+v %v", res, err)
	}
	q := r.fake.Requests()
	if len(q) != 3 || !strings.Contains(q[1].Query, "limit: 100,") || !strings.Contains(q[2].Query, "limit: 10,") {
		t.Fatalf("requests = %+v", q)
	}
}

func TestDecodingStopsAtMaxEvents(t *testing.T) {
	body := func(list, one string) []byte {
		n := (cloudflare.MaxAnswer - 200) / (len(one) + 1)
		return []byte(fmt.Sprintf(list, strings.Repeat(one+",", n-1)+one))
	}
	for name, raw := range map[string][]byte{
		"events": body(`{"data":{"viewer":{"zones":[{"firewallEventsAdaptive":[%s]}]}}}`, "{}"),
		"zones":  body(`{"data":{"viewer":{"zones":[%s]}}}`, "{}"),
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		a, err := parse(200, raw)
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatal(err)
		}
		z := a.Data.Viewer.Zones
		if len(z) > 2 || name == "events" && len(*z[0].Events) != MaxEvents {
			t.Fatalf("%s: %d zones", name, len(z))
		}
		if got := after.TotalAlloc - before.TotalAlloc; got > 4<<20 {
			t.Errorf("%s: %d bytes allocated", name, got)
		} else {
			t.Logf("%s: %d bytes allocated", name, got)
		}
	}
}

func TestQuietAfterA429(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	q := Query{Kind: KindAddress, Value: "203.0.113.69"}
	// Retry-After 0: the transport's own pause is over at once.
	r.fake.Next(cfatest.Reply{Status: http.StatusTooManyRequests, RetryAfter: "0"})
	for range 2 {
		if _, err := r.Lookup(ctx, z.ID, q); !errors.Is(err, cloudflare.ErrRateLimited) {
			t.Fatal(err)
		}
	}
	if n := len(r.fake.Requests()); n != 2 {
		t.Fatalf("%d requests", n)
	}
}

// What a call with an old token found says nothing about the new one.
func TestAnOldTokenWritesNothing(t *testing.T) {
	ctx, r := context.Background(), newRig(t)
	z := r.zone(t)
	old, err := r.row(ctx, z.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.zone(t) // the token is entered again
	before := mustZones(t, r)[0]
	r.now = r.now.Add(time.Hour)
	r.used(ctx, old, cloudflare.ErrRefused)
	if after := mustZones(t, r)[0]; after.LastError != "" || !after.LastUsedAt.Equal(before.LastUsedAt) {
		t.Errorf("used: %+v", after)
	}
	r.saveLimits(ctx, old, Limits{MaxPageSize: 1})
	if after := mustZones(t, r)[0]; after.Limits.MaxPageSize != before.Limits.MaxPageSize || !after.LimitsAt.Equal(before.LimitsAt) {
		t.Errorf("limits: %+v", after.Limits)
	}
}
