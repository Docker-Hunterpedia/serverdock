package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
)

// Plan 0041, track 41-B: the records.

const (
	addr4 = "93.184.216.34"
	addr6 = "2606:4700:4700::9999"
	name1 = "shop.example.com"
)

func newRecordRig(t *testing.T) *dnsRig {
	t.Helper()
	x := newDNSRig(t)
	if _, err := x.set("example.com", zoneToken); err != nil {
		t.Fatal(err)
	}
	x.address("", addr4, "")
	x.inv = x.reg.SystemInvoker()
	return x
}

func (x *dnsRig) address(server, v4, v6 string) AddressSetOut {
	x.t.Helper()
	return x.must(x.user(true), "dns.address_set", AddressSetIn{Server: server, IPv4: v4, IPv6: v6}).(AddressSetOut)
}

// addWith adds name with the DNS part ask.
func (x *dnsRig) addWith(name string, ask DNSAddIn) DomainChangeOut {
	x.t.Helper()
	return x.must(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: name, dnsAddIn: dnsAddIn{DNS: &ask}}).(DomainChangeOut)
}

func (x *dnsRig) remove(name string, keep bool) DomainChangeOut {
	x.t.Helper()
	return x.must(x.user(true), "domains.remove", DomainRemoveIn{DomainRefIn: DomainRefIn{Name: name}, removeDNSIn: removeDNSIn{KeepDNS: keep}}).(DomainChangeOut)
}

func (x *dnsRig) fix(name string) (DNSFixOut, error) {
	out, err := x.invoke(domAdmin, "domains.dns_fix", DomainRefIn{Name: name})
	o, _ := out.(DNSFixOut)
	return o, err
}

// rows are the record rows as "type name state content[ proxied]".
func (x *dnsRig) rows() string {
	x.t.Helper()
	rs, err := domainstore.DNSRecords(context.Background(), x.st.R, "")
	if err != nil {
		x.t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		s := r.Type + " " + r.Name + " " + r.State + " " + r.Content
		if r.Proxied {
			s += " proxied"
		}
		out = append(out, s)
	}
	return strings.Join(out, "; ")
}

// at are the records at Cloudflare as "type name content[ proxied]".
func (x *dnsRig) at() string {
	var out []string
	for _, r := range x.cf.Records("z1") {
		s := r.Type + " " + r.Name + " " + r.Content
		if r.Proxied {
			s += " proxied"
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

func (x *dnsRig) want(rows, at string) {
	x.t.Helper()
	if got := x.rows(); got != rows {
		x.t.Errorf("rows\n got %q\nwant %q", got, rows)
	}
	if got := x.at(); got != at {
		x.t.Errorf("at Cloudflare\n got %q\nwant %q", got, at)
	}
}

func (x *dnsRig) sweepNow() SweepRecordsOut {
	x.t.Helper()
	out, err := x.sys("dns.sweep_records")
	if err != nil {
		x.t.Log("sweep:", err)
	}
	o, _ := out.(SweepRecordsOut)
	return o
}

func (x *dnsRig) writes(from int) []string {
	var out []string
	for _, l := range x.cf.Log()[from:] {
		if !strings.HasPrefix(l, "GET ") {
			out = append(out, l)
		}
	}
	return out
}

func rec(typ, name, content, comment string) cloudflare.Record {
	return cloudflare.Record{Type: typ, Name: name, Content: content, Comment: comment}
}

func (x *dnsRig) change(id string, f func(*cloudflare.Record)) {
	x.t.Helper()
	for _, r := range x.cf.Records("z1") {
		if r.ID == id {
			f(&r)
			x.cf.Put("z1", r) // appended; the old one is removed below
			c, _ := x.dns.api().Client(zoneToken)
			if err := c.DeleteRecord(context.Background(), "z1", id); err != nil {
				x.t.Fatal(err)
			}
			return
		}
	}
	x.t.Fatal("no record", id)
}

func (x *dnsRig) recordID(typ string) string {
	for _, r := range x.cf.Records("z1") {
		if r.Type == typ {
			return r.ID
		}
	}
	return ""
}

func TestDomainsAddMakesTheRecord(t *testing.T) {
	x := newRecordRig(t)
	x.address("", addr4, addr6)
	out := x.must(domAdmin, "domains.add", DomainAddIn{Service: "p/web", Name: name1, dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true}}}).(DomainChangeOut)
	if out.RecordResult == nil || !out.RecordResult.Done || len(out.RecordResult.Records) != 2 || out.Domain.Name != name1 {
		t.Fatalf("%+v %+v", out, out.RecordResult)
	}
	x.want("A shop.example.com ok "+addr4+"; AAAA shop.example.com ok "+addr6, "A shop.example.com "+addr4+"; AAAA shop.example.com "+addr6)
	for _, r := range x.cf.Records("z1") {
		if r.Comment != "serverdock:1a2b3c4d managed, do not edit" {
			t.Error("comment:", r.Comment)
		}
	}
	list := x.must(x.user(false), "domains.list", DomainListIn{}).(DomainsOut)
	if d := list.Domains[0]; d.Zone != "example.com" || len(d.Records) != 2 || d.Records[0].State != "ok" {
		t.Errorf("%+v", d)
	}
}

func TestDomainsAddRefusalsWriteNothing(t *testing.T) {
	x := newRecordRig(t)
	add := func(a actions.Actor, name string, ask DNSAddIn) error {
		_, err := x.invoke(a, "domains.add", DomainAddIn{Service: "p/web", Name: name, dnsAddIn: dnsAddIn{DNS: &ask}})
		return err
	}
	var de *actions.DeniedError
	if err := add(domAdmin, name1, DNSAddIn{Proxied: true}); !errors.As(err, &de) {
		t.Error("a token marked a name proxied:", err)
	}
	if err := add(x.user(false), name1, DNSAddIn{Proxied: true}); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Error("proxied without a fresh sign-in:", err)
	}
	if err := add(domAdmin, "shop.example.net", DNSAddIn{Create: true}); err == nil || !strings.Contains(err.Error(), "no stored Cloudflare zone") {
		t.Error("no zone:", err)
	}
	x.address("", "", "")
	if err := add(domAdmin, name1, DNSAddIn{Create: true}); err == nil || !strings.Contains(err.Error(), "public address") {
		t.Error("no address:", err)
	}
	x.address("", addr4, "")
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', 'x')`)
	if err := add(domAdmin, name1, DNSAddIn{Create: true}); err == nil || !strings.Contains(err.Error(), "restored from a backup") {
		t.Error("hold:", err)
	}
	if x.count(`SELECT count(*) FROM domains`) != 0 || x.count(`SELECT count(*) FROM dns_records`) != 0 {
		t.Error("something was written")
	}
}

// Each row of the plan's table "what a read can find".
func TestWhatAReadCanFind(t *testing.T) {
	ok := "A shop.example.com ok " + addr4
	at := "A shop.example.com " + addr4
	setup := func(t *testing.T) *dnsRig {
		x := newRecordRig(t)
		x.addWith(name1, DNSAddIn{Create: true})
		return x
	}
	t.Run("as written", func(t *testing.T) {
		x := setup(t)
		n := x.cf.Writes()
		out, err := x.fix(name1)
		if err != nil || !out.RecordResult.Done || x.cf.Writes() != n {
			t.Fatalf("%+v %v", out, err)
		}
		x.want(ok, at)
	})
	for what, edit := range map[string]func(*cloudflare.Record){
		"other content":             func(r *cloudflare.Record) { r.Content = "93.184.216.99" },
		"other comment":             func(r *cloudflare.Record) { r.Comment = "mine now" },
		"another install's comment": func(r *cloudflare.Record) { r.Comment = "serverdock:ffffffff managed, do not edit" },
		"other type":                func(r *cloudflare.Record) { r.Type, r.Content = "CNAME", "elsewhere.example.net" },
	} {
		t.Run(what, func(t *testing.T) {
			x := setup(t)
			x.change(x.recordID("A"), edit)
			before, n := x.at(), x.cf.Writes()
			out, err := x.fix(name1)
			if err != nil || out.RecordResult.Done || !strings.Contains(out.RecordResult.Message, "Somebody changed") {
				t.Fatalf("%+v %v", out.RecordResult, err)
			}
			x.want("A shop.example.com changed_outside "+addr4, before)
			res := x.remove(name1, false)
			if x.cf.Writes() != n || x.at() != before {
				t.Error("a changed record was written to:", x.writes(0))
			}
			if x.rows() != "" || res.RecordResult == nil || len(res.RecordResult.Left) != 1 {
				t.Errorf("rows %q, %+v", x.rows(), res.RecordResult)
			}
		})
	}
	t.Run("404", func(t *testing.T) {
		x := setup(t)
		c, _ := x.dns.api().Client(zoneToken)
		if err := c.DeleteRecord(context.Background(), "z1", x.recordID("A")); err != nil {
			t.Fatal(err)
		}
		cfAnswers(x, domaincheck.VerdictElsewhere)
		x.must(domAdmin, "domains.check", DomainCheckIn{Name: name1})
		x.want("A shop.example.com missing "+addr4, "")
		if _, err := x.fix(name1); err != nil {
			t.Fatal(err)
		}
		x.want(ok, at)
		if err := c.DeleteRecord(context.Background(), "z1", x.recordID("A")); err != nil {
			t.Fatal(err)
		}
		x.remove(name1, false)
		x.want("", "")
	})
	t.Run("adopted without a row", func(t *testing.T) {
		x := setup(t)
		mustExec(t, x.st, `DELETE FROM dns_records`)
		n := x.cf.Writes()
		if out, err := x.fix(name1); err != nil || !out.RecordResult.Done {
			t.Fatal(out, err)
		}
		if x.cf.Writes() != n {
			t.Error("written:", x.writes(0))
		}
		x.want(ok, at)
	})
	t.Run("delete_pending without an id, not there", func(t *testing.T) {
		x := setup(t)
		c, _ := x.dns.api().Client(zoneToken)
		if err := c.DeleteRecord(context.Background(), "z1", x.recordID("A")); err != nil {
			t.Fatal(err)
		}
		mustExec(t, x.st, `UPDATE dns_records SET state = 'delete_pending', cf_record_id = NULL`)
		mustExec(t, x.st, `DELETE FROM domains`)
		x.cf.Fail(cftest.Failure{Method: "GET", Path: "/dns_records", Status: 500, Once: true})
		x.sweepNow()
		x.want("A shop.example.com delete_pending "+addr4, "")
		x.sweepNow()
		x.want("", "")
	})
	t.Run("foreign", func(t *testing.T) {
		for _, typ := range []string{"A", "AAAA", "CNAME"} {
			x := newRecordRig(t)
			content := map[string]string{"A": "93.184.216.99", "AAAA": addr6, "CNAME": "elsewhere.example.net"}[typ]
			x.cf.Put("z1", rec(typ, name1, content, ""))
			before, n := x.at(), x.cf.Writes()
			out := x.addWith(name1, DNSAddIn{Create: true})
			if out.RecordResult.Done || !strings.Contains(out.RecordResult.Message, "already points to "+content) {
				t.Errorf("%s: %+v", typ, out.RecordResult)
			}
			if fx, err := x.fix(name1); err != nil || fx.RecordResult.Done {
				t.Error(fx, err)
			}
			if x.cf.Writes() != n {
				t.Error("written:", x.writes(0))
			}
			x.remove(name1, false)
			x.want("", before)
		}
	})
}

// A crash, or an answer lost, at each call of a create and a delete.
func TestRecordCrashAndLostAnswers(t *testing.T) {
	lost := func(method string) cftest.Failure {
		return cftest.Failure{Method: method, Path: "/dns_records", Status: 502, Once: true, After: true}
	}
	t.Run("create answer lost, then fixed", func(t *testing.T) {
		x := newRecordRig(t)
		x.cf.Fail(lost("POST"))
		out := x.addWith(name1, DNSAddIn{Create: true})
		if out.RecordResult.Done || !strings.Contains(out.RecordResult.Message, "not created") {
			t.Errorf("%+v", out.RecordResult)
		}
		x.want("A shop.example.com creating "+addr4, "A shop.example.com "+addr4)
		n := x.cf.Writes()
		x.fix(name1)
		if x.cf.Writes() != n {
			t.Error("made twice:", x.writes(0))
		}
		x.want("A shop.example.com ok "+addr4, "A shop.example.com "+addr4)
	})
	t.Run("create answer lost, then removed", func(t *testing.T) {
		x := newRecordRig(t)
		x.cf.Fail(lost("POST"))
		x.addWith(name1, DNSAddIn{Create: true})
		// The zone cannot be read: the row stays.
		x.cf.Fail(cftest.Failure{Method: "GET", Path: "/dns_records", Status: 500})
		x.remove(name1, false)
		x.want("A shop.example.com delete_pending "+addr4, "A shop.example.com "+addr4)
		x.cf.Heal()
		x.sweepNow()
		x.want("", "")
	})
	t.Run("create refused", func(t *testing.T) {
		x := newRecordRig(t)
		x.cf.Fail(cftest.Failure{Method: "POST", Path: "/dns_records", Status: 400, Once: true})
		x.addWith(name1, DNSAddIn{Create: true})
		x.want("", "")
	})
	t.Run("delete fails, then answer lost", func(t *testing.T) {
		x := newRecordRig(t)
		x.addWith(name1, DNSAddIn{Create: true})
		x.cf.Fail(cftest.Failure{Method: "DELETE", Path: "/dns_records", Status: 500, Once: true})
		out := x.remove(name1, false)
		if out.RecordResult.Done || !strings.Contains(out.RecordResult.Message, "still in Cloudflare") {
			t.Errorf("%+v", out.RecordResult)
		}
		x.want("A shop.example.com delete_pending "+addr4, "A shop.example.com "+addr4)
		x.cf.Fail(lost("DELETE"))
		x.sweepNow()
		x.want("A shop.example.com delete_pending "+addr4, "")
		x.sweepNow()
		x.want("", "")
	})
	// The answer is lost but the record is read again, so the change is confirmed.
	t.Run("update answer lost", func(t *testing.T) {
		x := newRecordRig(t)
		x.addWith(name1, DNSAddIn{Create: true})
		x.cf.Fail(lost("PUT"))
		x.address("", "93.184.216.35", "")
		if out, err := x.fix(name1); err != nil || !out.RecordResult.Done {
			t.Fatal(out, err)
		}
		x.want("A shop.example.com ok 93.184.216.35", "A shop.example.com 93.184.216.35")
	})
	// Neither the change nor the read after it is answered: the record is ServerDock's with
	// either address, whether or not the change was made.
	for _, made := range []bool{true, false} {
		for _, then := range []string{"fix", "remove", "fix after a new address"} {
			t.Run(fmt.Sprintf("update and read lost, made %t, then %s", made, then), func(t *testing.T) {
				x := newRecordRig(t)
				x.addWith(name1, DNSAddIn{Create: true})
				x.afterPutNoReads(made)
				x.address("", "93.184.216.35", "")
				if _, err := x.fix(name1); err == nil {
					t.Fatal("a lost answer was reported as done")
				}
				x.dns.API = x.cf.API()
				x.want("A shop.example.com creating 93.184.216.34 93.184.216.35", x.at())
				switch then {
				case "remove":
					x.remove(name1, false)
					x.want("", "")
				default:
					want := "93.184.216.35"
					if then != "fix" {
						want = "93.184.216.36"
						x.address("", want, "")
					}
					if out, err := x.fix(name1); err != nil || !out.RecordResult.Done {
						t.Fatal(out, err)
					}
					x.want("A shop.example.com ok "+want, "A shop.example.com "+want)
				}
			})
		}
	}
}

// afterPut answers nothing once a record was changed: made says whether the change reached
// Cloudflare.
type afterPut struct {
	next       http.RoundTripper
	made, lost bool
}

func (a *afterPut) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == http.MethodPut {
		a.lost = true
		if a.made {
			if res, err := a.next.RoundTrip(r); err == nil {
				res.Body.Close()
			}
		}
	}
	if a.lost {
		return nil, errors.New("lost")
	}
	return a.next.RoundTrip(r)
}

func (x *dnsRig) afterPutNoReads(made bool) {
	x.dns.API = &cloudflare.API{Transport: &afterPut{next: x.cf.Transport(), made: made}}
}

// An answer to a create that is not what was asked is not stored; "identical record" keeps
// the row.
func TestCreateAnswerThatDoesNotMatch(t *testing.T) {
	x := newRecordRig(t)
	x.cf.Fail(cftest.Failure{Method: "POST", Path: "/dns_records", Status: 200, Once: true,
		Body: `{"success":true,"result":{"id":"other1","type":"A","name":"evil.example.com","content":"93.184.216.99"}}`})
	out := x.addWith(name1, DNSAddIn{Create: true})
	if out.RecordResult.Done || x.rows() != "A shop.example.com creating "+addr4 || x.count(`SELECT count(*) FROM dns_records WHERE cf_record_id IS NOT NULL`) != 0 {
		t.Fatalf("%+v %s", out.RecordResult, x.rows())
	}
	x.cf.Fail(cftest.Failure{Method: "POST", Path: "/dns_records", Status: 400, Code: 81058, Once: true})
	x.addWith("b.example.com", DNSAddIn{Create: true})
	if !strings.Contains(x.rows(), "A b.example.com creating") {
		t.Error("the row was dropped:", x.rows())
	}
}

func TestReAddTakesTheRecordBack(t *testing.T) {
	for _, withID := range []bool{true, false} {
		x := newRecordRig(t)
		x.addWith(name1, DNSAddIn{Create: true})
		x.cf.Fail(cftest.Failure{Method: "DELETE", Path: "/dns_records", Status: 500, Once: true})
		x.remove(name1, false)
		if !withID {
			mustExec(t, x.st, `UPDATE dns_records SET cf_record_id = NULL`)
		}
		x.add(name1) // no DNS part asked
		n := x.cf.Writes()
		x.sweepNow()
		if x.cf.Writes() != n || x.at() != "A shop.example.com "+addr4 {
			t.Error(withID, "the record of a name that is back was touched:", x.at())
		}
		if _, err := x.fix(name1); err != nil {
			t.Fatal(err)
		}
		x.want("A shop.example.com ok "+addr4, "A shop.example.com "+addr4)
	}
	// Added between the queueing and the sweep by a way that takes nothing back.
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	mustExec(t, x.st, `UPDATE dns_records SET state = 'delete_pending', domain_id = NULL`)
	mustExec(t, x.st, `DELETE FROM domains`)
	mustExec(t, x.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'acme', 'x')`, name1, x.svc)
	n := x.cf.Writes()
	x.sweepNow()
	if x.cf.Writes() != n {
		t.Error("deleted:", x.writes(0))
	}
	x.want("A shop.example.com ok "+addr4, "A shop.example.com "+addr4)
}

func TestKeepDNSAndTheHold(t *testing.T) {
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	out := x.remove(name1, true)
	x.want("", "A shop.example.com "+addr4)
	if out.RecordResult == nil || len(out.RecordResult.Left) != 1 {
		t.Errorf("%+v", out.RecordResult)
	}
	x.addWith("b.example.com", DNSAddIn{Create: true})
	mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', 'x')`)
	n := x.cf.Writes()
	res := x.remove("b.example.com", false)
	x.sweepNow()
	if _, err := x.fix("b.example.com"); err == nil {
		t.Error("fixed under the hold")
	}
	if x.cf.Writes() != n || !strings.Contains(res.RecordResult.Message, "restored") {
		t.Error("written under the hold:", x.writes(0), res.RecordResult.Message)
	}
	mustExec(t, x.st, `DELETE FROM meta WHERE key = 'cloudflare_hold'`)
	// "Delete now" for a removed name.
	if _, err := x.fix("b.example.com"); err != nil {
		t.Fatal(err)
	}
	x.want("", "A shop.example.com "+addr4)
}

func TestSweepRecordsDailyRunAndRateLimit(t *testing.T) {
	x := newRecordRig(t)
	h := &Housekeeping{DB: x.st, DNS: x.dns, Run: x.inv}
	if _, err := h.DNSRecordsTask(context.Background()); !errors.Is(err, housekeeping.ErrSkipped) {
		t.Error(err)
	}
	pend := func() {
		for _, n := range []string{"a.example.com", "b.example.com"} {
			x.addWith(n, DNSAddIn{Create: true})
		}
		x.cf.Fail(cftest.Failure{Method: "DELETE", Path: "/dns_records", Status: 500})
		x.remove("a.example.com", false)
		x.remove("b.example.com", false)
		x.cf.Heal()
	}
	pend()
	x.cf.Fail(cftest.Failure{Path: "/dns_records", Status: 429, RetryAfter: "0", Once: true})
	n := len(x.cf.Log())
	if o := x.sweepNow(); o.Deleted != 0 {
		t.Errorf("%+v", o)
	}
	if got := len(x.cf.Log()) - n; got != 1 {
		t.Errorf("%d calls after the first 429", got)
	}
	sum, err := h.DNSRecordsTask(context.Background())
	if err != nil || sum != "DNS records: 2 deleted, 0 still pending." {
		t.Error(sum, err)
	}
	x.want("", "")
	var audited int
	if audited = x.count(`SELECT count(*) FROM audit_log WHERE action = 'dns.sweep_records' AND actor_kind = 'system'`); audited == 0 {
		t.Error("not audited")
	}
	for _, a := range []actions.Actor{x.user(true), domAdmin, domMCP} {
		if _, err := x.invoke(a, "dns.sweep_records", actions.None{}); err == nil {
			t.Error("somebody ran the sweep")
		}
	}
}

func TestAddressSet(t *testing.T) {
	x := newRecordRig(t)
	x.address("", addr4, addr6)
	x.addWith(name1, DNSAddIn{Create: true})
	n := x.cf.Writes()
	out := x.address("", "93.184.216.35", "")
	if len(out.Records) != 2 || out.Records[0].Updated || x.cf.Writes() != n {
		t.Fatalf("%+v %v", out, x.writes(0))
	}
	out = x.must(x.user(true), "dns.address_set", AddressSetIn{IPv4: "93.184.216.35", UpdateRecords: true}).(AddressSetOut)
	if len(out.Records) != 2 || !out.Records[0].Updated || !out.Records[1].Updated {
		t.Fatalf("%+v", out)
	}
	x.want("A shop.example.com ok 93.184.216.35", "A shop.example.com 93.184.216.35")
	// A record somebody changed is listed and left.
	x.change(x.recordID("A"), func(r *cloudflare.Record) { r.Content = "93.184.216.99" })
	n = x.cf.Writes()
	out = x.must(x.user(true), "dns.address_set", AddressSetIn{IPv4: addr4, UpdateRecords: true}).(AddressSetOut)
	if out.Records[0].Updated || x.cf.Writes() != n {
		t.Errorf("%+v", out)
	}
	for _, bad := range []AddressSetIn{{IPv4: "10.0.0.1"}, {IPv4: addr6}, {Server: "nobody", IPv4: addr4}} {
		if _, err := x.invoke(x.user(true), "dns.address_set", bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	var de *actions.DeniedError
	if _, err := x.invoke(domAdmin, "dns.address_set", AddressSetIn{IPv4: addr4}); !errors.As(err, &de) {
		t.Error("a token set the address:", err)
	}
}

func (x *dnsRig) dnsSet(name string, on bool) (DomainChangeOut, error) {
	out, err := x.invoke(x.user(true), "domains.dns_set", DNSSetIn{Name: name, Proxied: on})
	o, _ := out.(DomainChangeOut)
	return o, err
}

func (x *dnsRig) way(name string) string {
	x.t.Helper()
	w, _, err := domainstore.Way(context.Background(), x.st.R, name)
	if err != nil {
		x.t.Fatal(err)
	}
	return fmt.Sprintf("%t %s", w.Proxied, w.Challenge)
}

// marked is what the last proxy_apply said about name.
func (x *dnsRig) marked(name string) bool {
	calls := x.px.calls()
	for _, d := range calls[len(calls)-1].Domains {
		if d.Host == name {
			return d.Proxied
		}
	}
	x.t.Fatal("not sent:", name)
	return false
}

func dns01On(t *testing.T) {
	old := dns01Allowed
	dns01Allowed = func(string) bool { return true }
	t.Cleanup(func() { dns01Allowed = old })
}

// The order: the proxy has the mark before the record is proxied, and keeps it until the
// record no longer is.
func TestProxiedOnAndOffWithARecord(t *testing.T) {
	dns01On(t)
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	var atApply []string
	x.px.enterHook = func(agentops.ApplyArgs) { atApply = append(atApply, x.at()) }
	out, err := x.dnsSet(name1, true)
	if err != nil || !out.Applied || out.RecordResult == nil || !out.RecordResult.Done {
		t.Fatalf("%+v %v", out, err)
	}
	if len(atApply) == 0 || strings.Contains(atApply[0], "proxied") {
		t.Error("the record was proxied before the apply:", atApply)
	}
	x.want("A shop.example.com ok "+addr4+" proxied", "A shop.example.com "+addr4+" proxied")
	if x.way(name1) != "true dns" || !x.marked(name1) || !out.Domain.Proxied {
		t.Error(x.way(name1), x.marked(name1))
	}
	atApply = nil
	if _, err := x.dnsSet(name1, false); err != nil {
		t.Fatal(err)
	}
	if len(atApply) == 0 || strings.Contains(atApply[0], "proxied") {
		t.Error("the mark went while the record was proxied:", atApply)
	}
	if x.way(name1) != "false http" || x.marked(name1) {
		t.Error(x.way(name1))
	}
	// The record cannot be switched off: the mark stays.
	if _, err := x.dnsSet(name1, true); err != nil {
		t.Fatal(err)
	}
	x.cf.Fail(cftest.Failure{Method: "PUT", Status: 500, Once: true})
	if _, err := x.dnsSet(name1, false); err == nil {
		t.Error("no error")
	}
	if !strings.HasPrefix(x.way(name1), "true") {
		t.Error("unmarked:", x.way(name1))
	}
}

func TestProxiedRefusals(t *testing.T) {
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	x.addWith("a.b.example.com", DNSAddIn{Create: true})
	n := x.cf.Writes()
	for _, mode := range []string{cloudflare.SSLFlexible, cloudflare.SSLOff} {
		x.cf.SetSSL("z1", mode)
		if _, err := x.dnsSet(name1, true); err == nil || !strings.Contains(err.Error(), "redirect loop") {
			t.Error(mode, err)
		}
	}
	x.cf.SetSSL("z1", cloudflare.SSLFull)
	if _, err := x.dnsSet("a.b.example.com", true); err == nil || !strings.Contains(err.Error(), "accept_deep_name") {
		t.Error(err)
	}
	var de *actions.DeniedError
	for _, a := range []actions.Actor{domAdmin, x.user(false)} {
		if _, err := x.invoke(a, "domains.dns_set", DNSSetIn{Name: name1, Proxied: true}); !errors.As(err, &de) {
			t.Error("not denied:", err)
		}
	}
	if x.cf.Writes() != n || x.way(name1) != "false http" {
		t.Error("changed:", x.writes(0), x.way(name1))
	}
	out := x.must(x.user(true), "domains.dns_set", DNSSetIn{Name: "a.b.example.com", Proxied: true, AcceptDeepName: true}).(DomainChangeOut)
	if len(out.Warnings) != 2 || x.way("a.b.example.com") != "true dns" {
		t.Errorf("%v %s", out.Warnings, x.way("a.b.example.com"))
	}
}

func cfAnswers(x *dnsRig, verdict string) {
	x.chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		return domaincheck.Result{Name: in.Name, Addrs: []domaincheck.AddrResult{{Addr: "104.16.0.1", Verdict: verdict}}}, nil
	})
}

func TestMarkingWithoutAZone(t *testing.T) {
	x := newRecordRig(t)
	const name = "shop.example.net"
	x.add(name)
	n := x.cf.Writes()
	cfAnswers(x, domaincheck.VerdictElsewhere)
	if _, err := x.dnsSet(name, true); err == nil || !strings.Contains(err.Error(), "Cloudflare's addresses") {
		t.Error(err)
	}
	if x.way(name) != "false http" {
		t.Error("marked")
	}
	cfAnswers(x, domaincheck.VerdictCloudflare)
	out, err := x.dnsSet(name, true)
	if err != nil || len(out.Warnings) == 0 || x.way(name) != "true http" || !x.marked(name) {
		t.Fatal(out, err, x.way(name))
	}
	if _, err := x.dnsSet(name, false); err != nil || x.way(name) != "false http" {
		t.Fatal(err)
	}
	if x.cf.Writes() != n {
		t.Error("written:", x.writes(0))
	}
}

// CheckEdgeChange is asked inside the transaction, and its refusal leaves nothing changed.
func TestEdgeCheckRefuses(t *testing.T) {
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	var asked []string
	edgeCheckTest = func(ctx context.Context, tx *sql.Tx, _ int64, host string, to EdgeKind) error {
		var proxied bool
		if err := tx.QueryRowContext(ctx, `SELECT proxied FROM domains WHERE name = ?`, host).Scan(&proxied); err != nil {
			return err
		}
		asked = append(asked, fmt.Sprint(host, " ", to, " ", proxied))
		return actions.Conflict("an allowlist protects this service")
	}
	t.Cleanup(func() { edgeCheckTest = nil })
	n, rows := x.cf.Writes(), x.rows()
	if _, err := x.dnsSet(name1, true); err == nil {
		t.Error("set")
	}
	_, err := x.invoke(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: "b.example.com", dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true, Proxied: true}}})
	if err == nil {
		t.Error("added")
	}
	mustExec(t, x.st, `UPDATE domains SET proxied = 1 WHERE name = ?`, name1)
	if _, err := x.invoke(domAdmin, "domains.move", DomainMoveIn{Name: name1, Service: "p/api"}); err == nil {
		t.Error("moved")
	}
	want := []string{"shop.example.com 1 true", "b.example.com 1 true", "shop.example.com 1 true"}
	if !slices.Equal(asked, want) {
		t.Error(asked)
	}
	if x.cf.Writes() != n || x.rows() != rows || x.count(`SELECT count(*) FROM domains`) != 1 || x.count(`SELECT count(*) FROM domains WHERE service_id = ?`, x.svc) != 1 {
		t.Error("something changed:", x.writes(0), x.rows())
	}
}

func TestDomainsAddProxied(t *testing.T) {
	dns01On(t)
	x := newRecordRig(t)
	out := x.addWith(name1, DNSAddIn{Create: true, Proxied: true})
	if !slices.ContainsFunc(out.Warnings, func(w string) bool { return strings.Contains(w, "error 526") }) {
		t.Error("the proxied warnings were dropped:", out.Warnings)
	}
	if !out.RecordResult.Done || x.way(name1) != "true dns" || !x.marked(name1) {
		t.Fatalf("%+v %s", out.RecordResult, x.way(name1))
	}
	x.want("A shop.example.com ok "+addr4+" proxied", "A shop.example.com "+addr4+" proxied")
	cfAnswers(x, domaincheck.VerdictCloudflare)
	x.addWith("b.example.net", DNSAddIn{Proxied: true})
	if x.way("b.example.net") != "true http" {
		t.Error(x.way("b.example.net"))
	}
}

// A wildcard keeps its DNS check when the proxy is turned off. Until 41-C1 the actions refuse
// the star, so the DNS layer is called directly.
func TestWildcardRecords(t *testing.T) {
	x := newRecordRig(t)
	z, ok, err := x.dns.ZoneFor(context.Background(), "*.example.com")
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := x.dns.ensure(context.Background(), ensureReq{Zone: z, Name: "*.example.com", Want: addressRecords(addr4, "")}); err != nil {
		t.Fatal(err)
	}
	if err := x.dns.setProxied(context.Background(), z, "*.example.com", true); err != nil {
		t.Fatal(err)
	}
	x.want("A *.example.com ok "+addr4+" proxied", "A *.example.com "+addr4+" proxied")
	if err := x.dns.setProxied(context.Background(), z, "*.example.com", false); err != nil {
		t.Fatal(err)
	}
	x.want("A *.example.com ok "+addr4, "A *.example.com "+addr4)
}

func TestPanelRecord(t *testing.T) {
	x := newRecordRig(t)
	x.must(x.user(true), "panel.set_domain", PanelDomainIn{Domain: "panel.example.com"})
	out := x.must(x.user(true), "panel.dns_set", actions.None{}).(DNSFixOut)
	if !out.RecordResult.Done {
		t.Fatalf("%+v", out)
	}
	if _, err := x.invoke(domAdmin, "domains.dns_fix", DomainRefIn{Name: "panel.example.com"}); err == nil {
		t.Error("a token fixed the panel's record")
	}
	if st := x.must(x.user(false), "panel.status", actions.None{}).(PanelStatusOut); len(st.Records) != 1 {
		t.Errorf("%+v", st.Records)
	}
	moved := x.must(x.user(true), "panel.set_domain", PanelDomainIn{Domain: "admin.example.com"}).(PanelDomainOut)
	// Removing the record does not stand in the way of ending the sessions (41-C1).
	if !strings.Contains(moved.Notice, "signed out") {
		t.Error(moved.Notice)
	}
	if moved.RecordResult == nil || !moved.RecordResult.Done {
		t.Errorf("%+v", moved.RecordResult)
	}
	x.want("", "")
}

func TestServiceDeleteKeepDNS(t *testing.T) {
	for _, keep := range []bool{true, false} {
		x := newRecordRig(t)
		x.addWith(name1, DNSAddIn{Create: true})
		if err := x.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			if keep {
				mustExec2(tx, `INSERT INTO meta(key, value) VALUES (?, '1')`, keepDNSKey(x.svc))
			}
			if err := dropKeptRecords(context.Background(), tx, x.svc); err != nil {
				return err
			}
			_, err := tx.Exec(`DELETE FROM services WHERE id = ?`, x.svc)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		x.sweepNow()
		if keep {
			x.want("", "A shop.example.com "+addr4)
		} else {
			x.want("", "")
		}
		if x.count(`SELECT count(*) FROM meta WHERE key LIKE 'dns_keep%'`) != 0 {
			t.Error("the mark stayed")
		}
	}
}

func mustExec2(tx *sql.Tx, q string, args ...any) {
	if _, err := tx.Exec(q, args...); err != nil {
		panic(err)
	}
}

func TestRevokedServerRecords(t *testing.T) {
	x := farRecord(t)
	raised := func() int { return x.alerted(alerts.KindDNSRevokedServer) }
	list, notice, err := x.dns.RevokedRecords(context.Background(), "web1", false)
	if err != nil || len(list) != 1 || notice == "" || raised() != 1 {
		t.Fatal(list, notice, err, raised())
	}
	x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 500, Once: true})
	if _, notice, err = x.dns.RevokedRecords(context.Background(), "web1", true); err != nil || !strings.Contains(notice, "once a day") || raised() != 2 {
		t.Fatal(notice, err, raised())
	}
	x.resolved = nil
	x.sweepNow() // the domain is still there, on the revoked server
	x.want("", "")
	if !slices.Contains(x.resolved, revokedRecordsKey("web1")) {
		t.Error("the alert stays:", x.resolved)
	}
}

// Random changes, failures and lost answers, then a restored second install: no record that
// ServerDock did not make is ever changed, and the second install changes nothing.
func TestDNSInvariantForeignRecordsNeverChange(t *testing.T) {
	dns01On(t)
	// a, c and d have somebody else's address record; b, e and f are free to be made.
	names := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com"}
	writes := map[string]int{}
	for seed := range uint64(12) {
		rnd := rand.New(rand.NewPCG(seed, 41))
		x := newRecordRig(t)
		cfAnswers(x, domaincheck.VerdictCloudflare)
		foreign := []cloudflare.Record{
			rec("A", "c.example.com", "93.184.216.7", ""),
			rec("A", "d.example.com", addr4, "serverdock:ffffffff managed, do not edit"),
			rec("AAAA", "a.example.com", addr6, "by hand"),
			rec("TXT", "b.example.com", "v=spf1", ""),
		}
		for i := range foreign {
			foreign[i].ID = x.cf.Put("z1", foreign[i])
		}
		untouched := func(step string) {
			t.Helper()
			have := x.cf.Records("z1")
			for _, f := range foreign {
				if !slices.Contains(have, f) {
					t.Fatalf("seed %d, %s: %+v is gone or changed: %s", seed, step, f, x.at())
				}
			}
		}
		for i := range 120 {
			x.cf.Heal()
			if rnd.IntN(5) == 0 {
				x.cf.Fail(cftest.Failure{Method: []string{"GET", "POST", "PUT", "DELETE"}[rnd.IntN(4)], Path: "/dns_records",
					Status: []int{500, http.StatusForbidden, 400}[rnd.IntN(3)], Once: true, After: rnd.IntN(2) == 0})
			}
			name := names[rnd.IntN(len(names))]
			op := rnd.IntN(7)
			ref := DomainRefIn{Name: name}
			switch op {
			case 0:
				_, _ = x.invoke(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: name, dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true, Proxied: rnd.IntN(2) == 0}}})
			case 1:
				_, _ = x.invoke(x.user(true), "domains.remove", DomainRemoveIn{DomainRefIn: ref, removeDNSIn: removeDNSIn{KeepDNS: rnd.IntN(4) == 0}})
			case 2:
				_, _ = x.invoke(domAdmin, "domains.dns_fix", ref)
			case 3:
				_, _ = x.dnsSet(name, rnd.IntN(2) == 0)
			case 4:
				_, _ = x.invoke(x.user(true), "dns.address_set", AddressSetIn{IPv4: []string{addr4, "93.184.216.35"}[rnd.IntN(2)], IPv6: []string{"", addr6}[rnd.IntN(2)], UpdateRecords: true})
			case 5:
				_, _ = x.sys("dns.sweep_records")
			case 6: // a crash lost the ids
				mustExec(t, x.st, `UPDATE dns_records SET cf_record_id = NULL, state = 'creating' WHERE state = 'ok' AND name = ?`, name)
			}
			x.advance(time.Minute)
			untouched(fmt.Sprintf("step %d, op %d on %s", i, op, name))
		}
		for _, l := range x.cf.Log() {
			writes[strings.Fields(l)[0]]++
		}
		// The restored copy: the same database under the hold.
		x.cf.Heal()
		mustExec(t, x.st, `INSERT INTO meta(key, value) VALUES ('cloudflare_hold', 'x')`)
		before, n := x.at(), x.cf.Writes()
		for _, name := range names {
			_, _ = x.invoke(x.user(true), "domains.remove", DomainRemoveIn{DomainRefIn: DomainRefIn{Name: name}})
			_, _ = x.invoke(domAdmin, "domains.dns_fix", DomainRefIn{Name: name})
			_, _ = x.invoke(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: name, dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true}}})
		}
		_, _ = x.invoke(x.user(true), "dns.address_set", AddressSetIn{IPv4: addr4, UpdateRecords: true})
		_, _ = x.sys("dns.sweep_records")
		if x.cf.Writes() != n || x.at() != before {
			t.Fatalf("seed %d: written under the hold: %s", seed, x.at())
		}
	}
	// The run means something only if records were made, changed and deleted.
	if writes["POST"] < 50 || writes["PUT"] < 20 || writes["DELETE"] < 20 {
		t.Error("too little was written to prove anything:", writes)
	}
}

// Enrolled servers: the mark needs an agent that can be told, with and without a zone, and the
// certificate stays on HTTP-01 unless the admin accepts the DNS check there.
func TestProxiedOnAnEnrolledServer(t *testing.T) {
	dns01On(t)
	g := newRemoteDomRig(t)
	x := newDNSRig(t)
	side := &DNS{DB: g.DB, Box: x.dns.Box, Log: x.dns.Log, API: x.cf.API(), Install: x.dns.Install, Now: time.Now}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	al, err := audit.New(g.DB, log)
	if err != nil {
		t.Fatal(err)
	}
	g.reg = actions.New(al, log)
	routes := NewRoutes(g.DB, g.local, log)
	if err := routes.SetDomains(DomainConfig{Store: g.ds, PanelHosts: func() []string { return nil }}); err != nil {
		t.Fatal(err)
	}
	chk := &switchableCheck{}
	RegisterServiceActions(g.reg, ServiceDeps{DB: g.DB, Routes: routes, DomainStore: g.ds, Servers: g.ss, Gate: g.res, Log: log, DNS: side, Check: chk})
	g.start(t, "web1")
	must := func(name string, in any) any {
		t.Helper()
		out, err := g.call(name, in)
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	must("dns.zone_set", ZoneSetIn{Zone: "example.com", Token: zoneToken})
	must("dns.address_set", AddressSetIn{Server: "web1", IPv4: addr4})
	mustExec(t, g.DB, `UPDATE servers SET info_json = '{"caps":[]}' WHERE name = 'web1'`)
	add := must("domains.add", DomainAddIn{Service: "shop/api", Name: name1, dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true}}}).(DomainChangeOut)
	if !add.RecordResult.Done || x.at() != "A shop.example.com "+addr4 {
		t.Fatal(add.RecordResult, x.at())
	}
	if _, err := g.call("domains.dns_set", DNSSetIn{Name: name1, Proxied: true}); err == nil || !strings.Contains(err.Error(), "update it first") {
		t.Fatal(err)
	}
	mustExec(t, g.DB, `UPDATE servers SET info_json = '{"caps":["dns01/1"]}' WHERE name = 'web1'`)
	must("domains.dns_set", DNSSetIn{Name: name1, Proxied: true})
	way := func() string {
		w, _, err := domainstore.Way(context.Background(), g.DB.R, name1)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%t %s", w.Proxied, w.Challenge)
	}
	if way() != "true http" || x.at() != "A shop.example.com "+addr4+" proxied" {
		t.Error(way(), x.at())
	}
	must("domains.dns_set", DNSSetIn{Name: name1, Proxied: true, DNS01: true})
	if way() != "true dns" {
		t.Error(way())
	}
	must("domains.dns_set", DNSSetIn{Name: name1})
	if way() != "false http" || x.at() != "A shop.example.com "+addr4 {
		t.Error(way(), x.at())
	}
	// Without a zone.
	must("domains.add", DomainAddIn{Service: "shop/api", Name: "far.example.net"})
	chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		if in.Remote == nil {
			t.Errorf("%+v", in)
		}
		return domaincheck.Result{Name: in.Name, Addrs: []domaincheck.AddrResult{{Verdict: domaincheck.VerdictCloudflare}}}, nil
	})
	n := x.cf.Writes()
	must("domains.dns_set", DNSSetIn{Name: "far.example.net", Proxied: true})
	must("domains.dns_set", DNSSetIn{Name: "far.example.net"})
	if x.cf.Writes() != n {
		t.Error("written")
	}
	// The check of a remote app asks for its server's address.
	chk.set(func(_ context.Context, in domaincheck.Input) (domaincheck.Result, error) {
		if in.Remote == nil || in.Remote.IPv4 != addr4 || in.Cloudflare == nil || in.Cloudflare.SSLMode != "strict" {
			t.Errorf("%+v", in)
		}
		return domaincheck.Result{Name: in.Name}, nil
	})
	must("domains.check", DomainCheckIn{Name: name1})
}

// farRecord is a name of a service on web1 with ServerDock's record for web1's address.
func farRecord(t *testing.T) *dnsRig {
	t.Helper()
	x := newRecordRig(t)
	mustExec(t, x.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'revoked', 'x', 'x')`)
	mustExec(t, x.st, `INSERT INTO projects(id, name, server_name, created_at) VALUES (7, 'far', 'web1', 'x')`)
	svc := addServiceTo(t, x.st, 7, "app")
	mustExec(t, x.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'acme', 'x')`, name1, svc)
	x.address("", addr4, "")
	mustExec(t, x.st, `INSERT INTO server_addresses(server_name, ipv4, updated_at) VALUES ('web1', '93.184.216.50', 'x')`)
	id := x.cf.Put("z1", rec("A", name1, "93.184.216.50", "serverdock:1a2b3c4d managed, do not edit"))
	mustExec(t, x.st, `INSERT INTO dns_records(zone_id, domain_id, kind, server_name, cf_record_id, type, name, content, proxied, state, created_at, updated_at)
		SELECT z.id, d.id, 'address', 'web1', ?, 'A', d.name, '93.184.216.50', 0, 'ok', 'x', 'x' FROM dns_zones z, domains d`, id)
	return x
}

func TestFixRefusesARevokedServer(t *testing.T) {
	x := farRecord(t)
	if _, _, err := x.dns.RevokedRecords(context.Background(), "web1", true); err != nil {
		t.Fatal(err)
	}
	x.want("", "")
	n := x.cf.Writes()
	if _, err := x.fix(name1); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Error(err)
	}
	if x.cf.Writes() != n {
		t.Error("made again:", x.writes(0))
	}
}

// A name that moves to another server does not adopt the record that waits to be deleted.
func TestPendingRecordOfAnotherServerIsDeleted(t *testing.T) {
	for _, create := range []bool{false, true} {
		x := farRecord(t)
		mustExec(t, x.st, `DELETE FROM domains`) // queues the record
		if create {
			x.addWith(name1, DNSAddIn{Create: true})
			x.want("A shop.example.com ok "+addr4, "A shop.example.com "+addr4)
			continue
		}
		x.add(name1)
		x.want("A shop.example.com delete_pending 93.184.216.50", "A shop.example.com 93.184.216.50")
		x.sweepNow()
		x.want("", "")
	}
	// Added without a record, then Fix it: the old one goes and a new one is made.
	x := farRecord(t)
	mustExec(t, x.st, `DELETE FROM domains`)
	x.add(name1)
	if out, err := x.fix(name1); err != nil || !out.RecordResult.Done {
		t.Fatal(out, err)
	}
	x.want("A shop.example.com ok "+addr4, "A shop.example.com "+addr4)
	// The old record cannot be deleted: nothing is added with a record.
	y := farRecord(t)
	mustExec(t, y.st, `DELETE FROM domains`)
	y.cf.Fail(cftest.Failure{Method: "DELETE", Status: 500})
	if _, err := y.invoke(y.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: name1, dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true}}}); err == nil {
		t.Error("added")
	}
}

func TestEditedCommentKeepsTheRevokedAlert(t *testing.T) {
	x := farRecord(t)
	x.change(x.recordID("A"), func(r *cloudflare.Record) { r.Comment = "mine now" })
	n := x.cf.Writes()
	x.resolved = nil
	if _, _, err := x.dns.RevokedRecords(context.Background(), "web1", true); err != nil {
		t.Fatal(err)
	}
	if x.cf.Writes() != n {
		t.Error("a changed record was written to")
	}
	x.want("A shop.example.com changed_outside 93.184.216.50", "A shop.example.com 93.184.216.50")
	if slices.Contains(x.resolved, revokedRecordsKey("web1")) {
		t.Error("the alert ended")
	}
	// Once the record is gone, revoking again ends it.
	c, _ := x.dns.api().Client(zoneToken)
	if err := c.DeleteRecord(context.Background(), "z1", x.recordID("A")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := x.dns.RevokedRecords(context.Background(), "web1", true); err != nil {
		t.Fatal(err)
	}
	x.want("", "")
	if !slices.Contains(x.resolved, revokedRecordsKey("web1")) {
		t.Error("the alert stays")
	}
}

// pending makes n names with a record and leaves every one waiting to be deleted.
func (x *dnsRig) pending(names ...string) {
	x.t.Helper()
	for _, n := range names {
		x.addWith(n, DNSAddIn{Create: true})
		x.advance(time.Second)
	}
	mustExec(x.t, x.st, `UPDATE dns_records SET state = 'delete_pending', domain_id = NULL`)
	mustExec(x.t, x.st, `DELETE FROM domains`)
}

func TestSweepRecordsLimits(t *testing.T) {
	three := []string{"a.example.com", "b.example.com", "c.example.com"}
	deletes := func(x *dnsRig, from int) (n int) {
		for _, l := range x.cf.Log()[from:] {
			if strings.HasPrefix(l, "DELETE ") {
				n++
			}
		}
		return n
	}
	// One refused delete holds back only its own record.
	x := newRecordRig(t)
	x.pending(three...)
	x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 400, Once: true})
	x.sweepNow()
	left := func() int { return x.count(`SELECT count(*) FROM dns_records`) }
	if left() != 1 {
		t.Error("rejected: rows left", left())
	}
	// Cloudflare away: one call is enough to know.
	x = newRecordRig(t)
	x.pending(three...)
	x.cf.Fail(cftest.Failure{Path: "/dns_records", Status: 500})
	n := len(x.cf.Log())
	x.sweepNow()
	if left() != 3 || len(x.cf.Log())-n != 1 {
		t.Errorf("away: %d rows, %d calls", left(), len(x.cf.Log())-n)
	}
	// A call that hangs ends with the budget.
	x.cf.Heal()
	old := sweepBudget
	sweepBudget = 200 * time.Millisecond
	defer func() { sweepBudget = old }()
	x.cf.Fail(cftest.Failure{Path: "/dns_records", Hang: true, Once: true})
	start := time.Now()
	x.sweepNow()
	if left() != 3 || time.Since(start) > 5*time.Second {
		t.Errorf("hang: %d rows after %s", left(), time.Since(start))
	}
	sweepBudget = old
	// Fifty at most in one pass.
	x = newRecordRig(t)
	x.pending(three[0])
	for i := range sweepMax + 4 {
		mustExec(t, x.st, `INSERT INTO dns_records(zone_id, kind, type, name, content, state, created_at, updated_at)
			SELECT zone_id, 'address', 'A', ?, '93.184.216.34', 'delete_pending', 'x', 'x' FROM dns_records LIMIT 1`, fmt.Sprintf("n%d.example.com", i))
	}
	n = len(x.cf.Log())
	if o := x.sweepNow(); o.Deleted != sweepMax || o.Pending != 5 || deletes(x, n) > sweepMax {
		t.Errorf("cap: %+v", o)
	}
}

// "created" only when every record was confirmed.
func TestDoneOnlyWhenConfirmed(t *testing.T) {
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 500, Once: true})
	x.remove(name1, false)
	x.change(x.recordID("A"), func(r *cloudflare.Record) { r.Content = "93.184.216.99" })
	out := x.addWith(name1, DNSAddIn{Create: true})
	if out.RecordResult.Done || !strings.Contains(out.RecordResult.Message, "not created") {
		t.Errorf("%+v", out.RecordResult)
	}
}

// A record kept because its name is in use is counted and named, not counted as deleted.
func TestKeptRecordsAreNamed(t *testing.T) {
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	mustExec(t, x.st, `UPDATE dns_records SET state = 'delete_pending', domain_id = NULL`)
	mustExec(t, x.st, `DELETE FROM domains`)
	mustExec(t, x.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'acme', 'x')`, name1, x.svc)
	o := x.sweepNow()
	if o.Deleted != 0 || len(o.Kept) != 1 || o.Kept[0].Name != name1 {
		t.Errorf("%+v", o)
	}
	got := sweepResult{Deleted: 1, Kept: o.Kept, Left: []RecordOut{{Type: "A", Name: "b.example.com"}}}.summary()
	for _, want := range []string{"Records deleted: 1.", "Kept because a domain uses the name: 1 (A shop.example.com).", "1 (A b.example.com)"} {
		if !strings.Contains(got, want) {
			t.Error(got)
		}
	}
	if (sweepResult{Deleted: 2}).summary() != "The records were deleted." {
		t.Error("all deleted")
	}
}

// The mark is on, but a record ServerDock cannot switch is not said to be proxied.
func TestProxiedOnNotConfirmed(t *testing.T) {
	dns01On(t)
	x := newRecordRig(t)
	x.addWith(name1, DNSAddIn{Create: true})
	x.px.enterHook = func(agentops.ApplyArgs) {
		x.change(x.recordID("A"), func(r *cloudflare.Record) { r.Content = "93.184.216.99" })
		x.px.enterHook = nil
	}
	out, err := x.dnsSet(name1, true)
	if err != nil || out.RecordResult == nil || out.RecordResult.Done {
		t.Fatalf("%+v %v", out.RecordResult, err)
	}
}

// dns.address_set stops at the first answer that says Cloudflare is away, or when its time is
// up, and says which records it did not try.
func TestAddressSetStops(t *testing.T) {
	for _, c := range []struct {
		what string
		f    cftest.Failure
	}{
		{"500", cftest.Failure{Path: "/dns_records", Status: 500}},
		{"429", cftest.Failure{Path: "/dns_records", Status: 429, RetryAfter: "0"}},
		{"hang", cftest.Failure{Path: "/dns_records", Hang: true}},
	} {
		t.Run(c.what, func(t *testing.T) {
			x := newRecordRig(t)
			for _, n := range []string{"a.example.com", "b.example.com", "c.example.com"} {
				x.addWith(n, DNSAddIn{Create: true})
			}
			if c.f.Hang {
				old := sweepBudget
				sweepBudget = 200 * time.Millisecond
				t.Cleanup(func() { sweepBudget = old })
			}
			x.cf.Fail(c.f)
			n, start := len(x.cf.Log()), time.Now()
			out := x.must(x.user(true), "dns.address_set", AddressSetIn{IPv4: "93.184.216.35", UpdateRecords: true}).(AddressSetOut)
			if got := len(x.cf.Log()) - n; got != 1 || time.Since(start) > 5*time.Second {
				t.Errorf("%d calls in %s", got, time.Since(start))
			}
			if len(out.Records) != 3 || out.Records[0].Updated || out.Records[1].Note != notTried || out.Records[2].Note != notTried {
				t.Errorf("%+v", out.Records)
			}
			// Saving again goes on.
			x.cf.Heal()
			x.advance(10 * time.Minute)
			x.dns.API = x.cf.API()
			out = x.must(x.user(true), "dns.address_set", AddressSetIn{IPv4: "93.184.216.35", UpdateRecords: true}).(AddressSetOut)
			if len(out.Records) != 3 || !out.Records[2].Updated {
				t.Errorf("again: %+v", out.Records)
			}
		})
	}
}

// Forgetting the service does not end the alert while a changed record still names the revoked
// server's address, and the answer says so.
func TestForgetKeepsTheRevokedAlert(t *testing.T) {
	x := farRecord(t)
	x.change(x.recordID("A"), func(r *cloudflare.Record) { r.Comment = "mine now" })
	if _, _, err := x.dns.RevokedRecords(context.Background(), "web1", true); err != nil {
		t.Fatal(err)
	}
	var svc int64
	if err := x.st.R.QueryRow(`SELECT service_id FROM domains WHERE name = ?`, name1).Scan(&svc); err != nil {
		t.Fatal(err)
	}
	x.resolved = nil
	d := &svcDeps{ServiceDeps: ServiceDeps{DB: x.st, DNS: x.dns}}
	out, err := d.forget(context.Background(), svcRow{id: svc}, "far/app", ErrServerRevoked, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Status, "still point to the revoked server's address") || !strings.Contains(out.Status, "A "+name1+" 93.184.216.50") {
		t.Error(out.Status)
	}
	x.sweepNow()
	x.want("A shop.example.com changed_outside 93.184.216.50", "A shop.example.com 93.184.216.50")
	if slices.Contains(x.resolved, revokedRecordsKey("web1")) {
		t.Error("the alert ended")
	}
}

// The address changed while the deletion was pending: a plain add takes the record back, does
// not call it ok and changes nothing; Fix it brings it up to date.
func TestReAddAfterTheAddressChanged(t *testing.T) {
	for _, create := range []bool{false, true} {
		x := newRecordRig(t)
		x.addWith(name1, DNSAddIn{Create: true})
		x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 500, Once: true})
		x.remove(name1, false)
		x.address("", "93.184.216.35", "")
		n := x.cf.Writes()
		if create {
			x.addWith(name1, DNSAddIn{Create: true})
		} else {
			x.add(name1)
			if x.cf.Writes() != n {
				t.Error("a plain add wrote:", x.writes(0))
			}
			x.want("A shop.example.com creating 93.184.216.34", "A shop.example.com 93.184.216.34")
			if out, err := x.fix(name1); err != nil || !out.RecordResult.Done {
				t.Fatal(out, err)
			}
		}
		x.want("A shop.example.com ok 93.184.216.35", "A shop.example.com 93.184.216.35")
	}
}

// A name whose revoked server's record cannot be removed is not taken over by another server,
// with a record or by a plain add and Fix it: the row and the alert stay that server's.
func TestAKeptRecordIsNotTakenOver(t *testing.T) {
	for _, what := range []string{"changed", "unreachable", "refused"} {
		for _, way := range []string{"add with record", "add then fix"} {
			t.Run(what+", "+way, func(t *testing.T) {
				x := farRecord(t)
				switch what {
				case "changed":
					x.change(x.recordID("A"), func(r *cloudflare.Record) { r.Comment = "mine now" })
				case "unreachable":
					x.cf.Fail(cftest.Failure{Path: "/dns_records", Status: 500})
				case "refused":
					x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 400})
					x.cf.Fail(cftest.Failure{Method: "PUT", Status: 400})
				}
				if _, _, err := x.dns.RevokedRecords(context.Background(), "web1", true); err != nil {
					t.Fatal(err)
				}
				mustExec(t, x.st, `DELETE FROM domains`)
				x.resolved = nil
				var err error
				if way == "add then fix" {
					x.add(name1)
					_, err = x.fix(name1)
				} else {
					_, err = x.invoke(x.user(true), "domains.add", DomainAddIn{Service: "p/web", Name: name1, dnsAddIn: dnsAddIn{DNS: &DNSAddIn{Create: true}}})
				}
				if err == nil || !strings.Contains(err.Error(), "delete it in Cloudflare first") {
					t.Error("not refused:", err)
				}
				x.cf.Heal()
				if x.count(`SELECT count(*) FROM dns_records WHERE server_name = 'web1'`) != 1 || x.at() != "A shop.example.com 93.184.216.50" {
					t.Error(x.rows(), x.at())
				}
				if err := x.dns.syncRevokedAlerts(context.Background()); err != nil {
					t.Fatal(err)
				}
				if slices.Contains(x.resolved, revokedRecordsKey("web1")) {
					t.Error("the alert ended")
				}
			})
		}
	}
}

// A name moved off a revoked server whose record still says ok: a refused write must not hand
// the row to the new server either.
func TestAnOkRecordOfARevokedServerIsNotTakenOver(t *testing.T) {
	x := farRecord(t)
	mustExec(t, x.st, `UPDATE domains SET service_id = ? WHERE name = ?`, x.svc, name1)
	x.cf.Fail(cftest.Failure{Method: "DELETE", Status: 400})
	x.cf.Fail(cftest.Failure{Method: "PUT", Status: 400})
	if _, err := x.fix(name1); err == nil {
		t.Error("not refused")
	}
	if x.count(`SELECT count(*) FROM dns_records WHERE server_name = 'web1'`) != 1 {
		t.Error("taken over:", x.rows())
	}
}

// Plan 0041 41-F: "Delete now" sends delete_only, which never creates or corrects a record. It
// deletes what waits and is still ServerDock's, and nothing while a domain has the name.
func TestDNSFixDeleteOnly(t *testing.T) {
	x := newRecordRig(t)
	x.pending(name1)
	mustExec(t, x.st, `INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'acme', 'x')`, name1, x.svc)
	del := func() (DNSFixOut, error) {
		out, err := x.invoke(domAdmin, "domains.dns_fix", DNSFixIn{DomainRefIn: DomainRefIn{Name: name1}, DeleteOnly: true})
		o, _ := out.(DNSFixOut)
		return o, err
	}
	n := x.cf.Writes()
	if _, err := del(); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "is a domain again, so nothing was deleted") {
		t.Fatal("with a domain:", err)
	}
	if x.cf.Writes() != n {
		t.Fatal("written with a domain:", x.writes(0))
	}
	x.want("A shop.example.com delete_pending "+addr4, "A shop.example.com "+addr4)
	mustExec(t, x.st, `DELETE FROM domains`)
	out, err := del()
	if err != nil || !out.RecordResult.Done {
		t.Fatal(out, err)
	}
	x.want("", "")
	if _, err := del(); !errors.Is(err, actions.ErrNotFound) {
		t.Error("nothing waits:", err)
	}
}
