package deploy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare/cftest"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Plan 0041, through the real delete job: the records go or stay as asked, and Cloudflare is
// never called while the route lock is held.
func TestDeleteJobAndItsDNSRecords(t *testing.T) {
	for _, keep := range []bool{false, true} {
		g := newRRig(t)
		g.liveViaStore()
		g.start(false)
		cf := cftest.New(t)
		cf.AddZone(cftest.Zone{ID: "z1", Name: "example.com"})
		cf.SetToken(zoneToken, cftest.Token{Zones: []string{"z1"}})
		box, err := secretbox.New(bytes.Repeat([]byte{3}, 32))
		if err != nil {
			t.Fatal(err)
		}
		deletes, held := 0, false
		tr := roundTrip(func(r *http.Request) (*http.Response, error) {
			if r.Method == http.MethodDelete {
				deletes++
				free := make(chan struct{})
				go func() {
					_ = g.routes.ApplyRoutes(context.Background(), func() error { return nil })
					close(free)
				}()
				select {
				case <-free:
				case <-time.After(2 * time.Second):
					held = true
				}
			}
			return cf.Transport().RoundTrip(r)
		})
		dns := &DNS{DB: g.st, Box: box, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now, API: &cloudflare.API{Transport: tr}, Install: "1a2b3c4d5e6f7a8b"}
		RegisterServiceActions(g.reg, ServiceDeps{DB: g.st, Routes: g.routes, Jobs: g.sched, Box: g.runner.cfg.Box, DNS: dns, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		id := cf.Put("z1", cloudflare.Record{Type: "A", Name: name1, Content: addr4, Comment: dns.RecordComment()})
		if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			zone, err := domainstore.SaveZoneTx(context.Background(), tx, domainstore.Zone{Name: "example.com", CFZoneID: "z1", AccountID: "acc1"},
				func(aad string) ([]byte, error) { return box.Seal(aad, []byte(zoneToken)) }, time.Now())
			if err != nil {
				return err
			}
			res, err := tx.Exec(`INSERT INTO domains(name, kind, service_id, cert_source, created_at) VALUES (?, 'app', ?, 'acme', 'x')`, name1, g.svc)
			if err != nil {
				return err
			}
			domain, _ := res.LastInsertId()
			return domainstore.SaveDNSRecordTx(context.Background(), tx, &domainstore.DNSRecord{ZoneID: zone, DomainID: domain, Kind: domainstore.RecordAddress,
				CFID: id, Type: "A", Name: name1, Content: addr4, State: domainstore.RecordOK}, time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(ServiceDeleteIn{Service: "p/web", KeepDNS: keep})
		res, err := g.reg.Invoke(context.Background(), g.adminSession("sess-d", time.Now().Add(time.Hour)), "services.delete", raw, actions.Options{Confirm: "p/web"})
		if err != nil {
			t.Fatal(err)
		}
		job := res.Out.(DeleteOut).Job
		if s := g.wait(job); s != jobs.StateSucceeded {
			t.Fatalf("delete job %s: %s", s, g.jobError(job))
		}
		if held {
			t.Error("Cloudflare was called under the route lock")
		}
		want := 0
		if keep {
			want = 1
		}
		if len(cf.Records("z1")) != want || deletes != 1-want || g.rows(`SELECT count(*) FROM dns_records`) != 0 || g.rows(`SELECT count(*) FROM meta WHERE key LIKE 'dns_keep%'`) != 0 {
			t.Errorf("keep %t: %d records, %d deletes", keep, len(cf.Records("z1")), deletes)
		}
	}
}
