package cloudflare_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
)

const token = "test-token-aaaaaaaaaaaaaaaaaaaa1234"

func rig(t *testing.T) (*cftest.Server, *cloudflare.API, *cloudflare.Client) {
	t.Helper()
	f := cftest.New(t)
	f.AddZone(cftest.Zone{ID: "z1", Name: "example.com"})
	f.SetToken(token, cftest.Token{Zones: []string{"z1"}})
	api := f.API()
	c, err := api.Client(token)
	if err != nil {
		t.Fatal(err)
	}
	return f, api, c
}

// clean fails when an error shows the token or anything Cloudflare wrote.
func clean(t *testing.T, err error) {
	t.Helper()
	for _, s := range []string{err.Error(), fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		if strings.Contains(s, token) || strings.Contains(s, cftest.Message) || strings.Contains(s, "evil") {
			t.Errorf("the error shows too much: %s", s)
		}
	}
}

func TestRecordsRoundTripOnThePinnedHost(t *testing.T) {
	f, _, c := rig(t)
	ctx := context.Background()
	made, err := c.CreateRecord(ctx, "z1", cloudflare.RecordSpec{Type: "A", Name: "a.example.com", Content: "192.0.2.1", Comment: "serverdock:x"})
	if err != nil || made.ID == "" {
		t.Fatal(made, err)
	}
	made2, err := c.UpdateRecord(ctx, "z1", made.ID, cloudflare.RecordSpec{Type: "A", Name: "a.example.com", Content: "192.0.2.2"})
	if err != nil || made2.Content != "192.0.2.2" {
		t.Fatal(made2, err)
	}
	for i := range 120 {
		f.Put("z1", cloudflare.Record{Type: "TXT", Name: fmt.Sprintf("t%d.example.com", i), Content: `"x"`})
	}
	all, err := c.Records(ctx, "z1", cloudflare.RecordFilter{})
	if err != nil || len(all) != 121 {
		t.Fatalf("%d records, %v", len(all), err)
	}
	if err := c.DeleteRecord(ctx, "z1", made.ID); err != nil {
		t.Fatal(err)
	}
	_, err = c.Record(ctx, "z1", made.ID)
	if !errors.Is(err, cloudflare.ErrNotFound) {
		t.Fatal(err)
	}
	clean(t, err)
	for _, h := range f.Hosts() {
		if h != "https://api.cloudflare.com" {
			t.Errorf("a request went to %s", h)
		}
	}
}

func TestFailuresAreClassifiedAndSayNothingOfCloudflare(t *testing.T) {
	big := `{"success":true,"result":[],"x":"` + strings.Repeat("evil", cloudflare.MaxAnswer/4) + `"}`
	for name, tc := range map[string]struct {
		f    cftest.Failure
		want error
	}{
		"401":          {cftest.Failure{Status: 401}, cloudflare.ErrRefused},
		"403":          {cftest.Failure{Status: 403, Code: 9109}, cloudflare.ErrRefused},
		"400 auth":     {cftest.Failure{Status: 400, Code: 10000}, cloudflare.ErrRefused},
		"400":          {cftest.Failure{Status: 400, Code: 4242}, cloudflare.ErrRejected},
		"404":          {cftest.Failure{Status: 404}, cloudflare.ErrNotFound},
		"429":          {cftest.Failure{Status: 429, RetryAfter: "30"}, cloudflare.ErrRateLimited},
		"500":          {cftest.Failure{Status: 500}, cloudflare.ErrUnreachable},
		"502 html":     {cftest.Failure{Status: 502, Body: "<html>evil</html>"}, cloudflare.ErrUnreachable},
		"redirect":     {cftest.Failure{Status: 302, Location: "https://evil.example/", Body: "evil"}, cloudflare.ErrBadAnswer},
		"oversized":    {cftest.Failure{Status: 200, Body: big}, cloudflare.ErrBadAnswer},
		"not json":     {cftest.Failure{Status: 200, Body: "evil"}, cloudflare.ErrBadAnswer},
		"success no":   {cftest.Failure{Status: 200, Body: `{"success":false,"errors":[{"code":7,"message":"evil"}]}`}, cloudflare.ErrRejected},
		"wrong shape":  {cftest.Failure{Status: 200, Body: `{"success":true,"result":"evil"}`}, cloudflare.ErrBadAnswer},
		"hostile zone": {cftest.Failure{Status: 200, Body: `{"success":true,"result":[{"id":"../evil","name":"a","account":{"id":"b"}}]}`}, cloudflare.ErrBadAnswer},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, c := rig(t)
			var seen []error
			c.Observe = func(_ context.Context, err error) { seen = append(seen, err) }
			f.Fail(tc.f)
			_, _, err := c.Zones(context.Background(), "example.com")
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			clean(t, err)
			if name == "400" && !strings.Contains(err.Error(), "4242") {
				t.Errorf("an unknown code is shown as its number: %v", err)
			}
			if name == "redirect" && len(f.Log()) != 1 {
				t.Errorf("the redirect was followed: %v", f.Log())
			}
		})
	}
}

func TestTimeoutAndTheCallersContext(t *testing.T) {
	f, _, c := rig(t)
	f.Fail(cftest.Failure{Hang: true})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, _, err := c.Zones(ctx, "")
	if !errors.Is(err, cloudflare.ErrUnreachable) {
		t.Fatal(err)
	}
	clean(t, err)
}

func TestRetryAfterAndTheBudgetStopCallsWithoutSending(t *testing.T) {
	f, api, c := rig(t)
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	api.Now = func() time.Time { return now }
	ctx := context.Background()
	f.Fail(cftest.Failure{Status: 429, RetryAfter: "60", Once: true})
	for range 3 {
		if _, _, err := c.Zones(ctx, ""); !errors.Is(err, cloudflare.ErrRateLimited) {
			t.Fatal(err)
		}
	}
	if n := len(f.Log()); n != 1 {
		t.Fatalf("%d requests during the pause", n)
	}
	now = now.Add(61 * time.Second)
	if _, _, err := c.Zones(ctx, ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(cloudflare.RateWindow)
	before := len(f.Log())
	for i := range cloudflare.MaxCalls + 5 {
		_, _, err := c.Zones(ctx, "")
		if (i >= cloudflare.MaxCalls) != errors.Is(err, cloudflare.ErrRateLimited) {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if n := len(f.Log()) - before; n != cloudflare.MaxCalls {
		t.Errorf("%d requests sent", n)
	}
}

func TestTheGuardStopsWritesAndNotReads(t *testing.T) {
	f, _, c := rig(t)
	held := errors.New("held")
	c.Guard = func(context.Context) error { return held }
	ctx := context.Background()
	_, e1 := c.CreateRecord(ctx, "z1", cloudflare.RecordSpec{Type: "A", Name: "a.example.com", Content: "192.0.2.1"})
	_, e2 := c.UpdateRecord(ctx, "z1", "r", cloudflare.RecordSpec{})
	e3 := c.DeleteRecord(ctx, "z1", "r")
	_, e4 := c.Batch(ctx, "z1", []string{"r"}, nil)
	_, e5 := c.CreateTunnel(ctx, "acc1", "n", "s")
	e6 := c.DeleteTunnel(ctx, "acc1", "t")
	for i, err := range []error{e1, e2, e3, e4, e5, e6} {
		if !errors.Is(err, held) {
			t.Errorf("write %d: %v", i, err)
		}
	}
	if f.Writes() != 0 {
		t.Errorf("writes reached Cloudflare: %v", f.Log())
	}
	if _, err := c.Records(ctx, "z1", cloudflare.RecordFilter{}); err != nil {
		t.Error("a read is refused:", err)
	}
}

func TestTokenIsNeverFormattedOrSentWithOddCharacters(t *testing.T) {
	_, api, c := rig(t)
	for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", *c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", c)} {
		if strings.Contains(s, token) {
			t.Error(s)
		}
	}
	if b, _ := json.Marshal(c); strings.Contains(string(b), token) {
		t.Error("marshalled")
	}
	for _, bad := range []string{"", "short", token + "\r\nX-Evil: 1", token + " ", strings.Repeat("a", 201)} {
		if _, err := api.Client(bad); !errors.Is(err, cloudflare.ErrBadToken) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestExpiryBatchTunnelsAndTXT(t *testing.T) {
	f, _, c := rig(t)
	ctx := context.Background()
	for _, owned := range []bool{false, true} {
		f.SetToken(token, cftest.Token{Zones: []string{"z1"}, ExpiresOn: "2027-01-01T00:00:00Z", AccountOwned: owned})
		if at, known := c.TokenExpiry(ctx, "acc1"); !known || at.Format("2006-01-02") != "2027-01-01" {
			t.Errorf("account owned %v: %v %v", owned, at, known)
		}
	}
	id := f.Put("z1", cloudflare.Record{Type: "A", Name: "a.example.com", Content: "192.0.2.1"})
	bad := []cloudflare.RecordSpec{{Type: "CNAME", Name: "a.example.com", Content: "x.cfargotunnel.com"}}
	if _, err := c.Batch(ctx, "z1", nil, bad); err == nil {
		t.Fatal("a CNAME beside an A")
	}
	out, err := c.Batch(ctx, "z1", []string{id}, bad)
	if err != nil || len(out) != 1 || len(f.Records("z1")) != 1 {
		t.Fatal(out, err)
	}
	tun, err := c.CreateTunnel(ctx, "acc1", "srv", strings.Repeat("A", 44))
	if err != nil || f.Tunnels()[tun.ID] != "srv" {
		t.Fatal(err)
	}
	if err := c.DeleteTunnel(ctx, "acc1", tun.ID); err != nil || len(f.Tunnels()) != 0 {
		t.Fatal(err)
	}
	long := strings.Repeat(`a"\`, 200)
	q := cloudflare.QuoteTXT(long)
	if cloudflare.UnquoteTXT(q) != long || !strings.Contains(q, `" "`) || cloudflare.UnquoteTXT("plain") != "plain" {
		t.Error("TXT quoting")
	}
	if !slices.Contains(f.Log(), "POST /zones/z1/dns_records/batch") {
		t.Error(f.Log())
	}
}

func TestAFailureAfterTheChangeLosesOnlyTheAnswer(t *testing.T) {
	f, _, c := rig(t)
	f.Fail(cftest.Failure{Method: "POST", Status: 502, After: true, Once: true})
	_, err := c.CreateRecord(context.Background(), "z1", cloudflare.RecordSpec{Type: "A", Name: "a.example.com", Content: "192.0.2.1"})
	if !errors.Is(err, cloudflare.ErrUnreachable) || len(f.Records("z1")) != 1 {
		t.Fatal(err, f.Records("z1"))
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type counted struct {
	left, read int
}

func (c *counted) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), c.left)
	for i := range p[:n] {
		p[i] = ' '
	}
	c.left -= n
	c.read += n
	return n, nil
}

func TestNoMoreThanMaxAnswerIsReadAndEveryCallHasADeadline(t *testing.T) {
	body := &counted{left: 4 * cloudflare.MaxAnswer}
	var deadline time.Time
	var has bool
	api := &cloudflare.API{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, has = r.Context().Deadline()
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(body), Request: r}, nil
	})}
	c, err := api.Client("0123456789012345678901234567890123456789")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.GraphQL(context.Background(), "{}", nil); !errors.Is(err, cloudflare.ErrBadAnswer) || !errors.Is(err, cloudflare.ErrTooLarge) {
		t.Fatal(err)
	}
	if body.read > cloudflare.MaxAnswer+1 {
		t.Errorf("%d bytes read", body.read)
	}
	if !has || time.Until(deadline) > cloudflare.CallTimeout {
		t.Errorf("deadline %v %v", has, deadline)
	}
}
