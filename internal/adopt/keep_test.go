package adopt

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// ServerDock may keep a new volume too long, and never removes one too early.

func (g *starter) removed() (out []string) {
	for _, c := range g.w.calls {
		if strings.HasPrefix(c, "remove ") {
			out = append(out, c)
		}
	}
	return out
}

func (g *starter) goBack() error {
	_, err := g.reg.Invoke(context.Background(), fresh(), "adopt.go_back", []byte(`{"project":"shop"}`), actions.Options{Confirm: "shop"})
	return err
}

// An archive from before the end of an adoption knows nothing of what came after: the deploys,
// the new app's week of data. It is restored and a person goes back.
func TestAdoptGoBackAfterARestoreKeepsTheVolumes(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil || g.state() != jobs.AdoptionAdopted {
		t.Fatal(err, g.state())
	}
	// As state restore leaves it.
	g.exec(`DELETE FROM deploys`)
	g.exec(`UPDATE adoptions SET state = 'attention', step_job_id = NULL, reason_code = 'restored', reason = 'r'`)
	g.w.calls = nil
	if err := g.st.WriteTx(context.Background(), func(tx *sql.Tx) error { return jobs.ReturnWorkingTx(context.Background(), tx, time.Now()) }); err != nil {
		t.Fatal(err)
	}
	if g.state() != jobs.AdoptionAttention || g.count("jobs WHERE state = 'queued'") != 0 || len(g.w.calls) != 0 {
		t.Fatalf("something starts by itself: %s %q", g.state(), g.w.calls)
	}
	if err := g.goBack(); err != nil {
		t.Fatal(err)
	}
	if err := g.run.Run(context.Background(), g.returnJob()); err != nil || g.state() != jobs.AdoptionReturned {
		t.Fatal(err, g.state())
	}
	if r := g.removed(); len(r) != 0 {
		t.Errorf("removed %q", r)
	}
	if got := g.text(`SELECT reason FROM adoptions`); !strings.Contains(got, "volumes are kept") || !strings.Contains(got, "sd-aaaaaaaa-") {
		t.Errorf("reason %q", got)
	}
}

// The old container went while the adoption ran (docker compose down -v): the copy is the only
// one left, and the reason and an alert say what was not started.
func TestAdoptGoneOldKeepsTheCopy(t *testing.T) {
	g, j := returned(t)
	g.w.edit("b", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Fatal(err, g.state())
	}
	if r := g.removed(); len(r) != 0 {
		t.Errorf("removed %q", r)
	}
	name := g.text(`SELECT container_name FROM adoption_containers WHERE gone = 1`)
	for _, got := range []string{g.text(`SELECT reason FROM adoptions`), g.text(`SELECT detail FROM alerts WHERE key LIKE '%:gone' AND send_state IS NULL`)} {
		if !strings.Contains(got, "are gone") || !strings.Contains(got, name) || !strings.Contains(got, "volumes are kept") {
			t.Errorf("%q does not say it", got)
		}
	}
}

// One whose image was removed is there, and is started like any other.
func TestAdoptContainerWithoutItsImageIsStarted(t *testing.T) {
	g, j := returned(t)
	g.w.edit("b", func(c *agentops.AdoptContainer) { c.ImageID = "" })
	_ = g.run.Run(context.Background(), j)
	if !strings.Contains(strings.Join(g.w.calls, "\n"), "start b") || g.count("adoption_containers WHERE gone = 1") != 0 {
		t.Errorf("%q", g.w.calls)
	}
}

// The old app does not run again: its copy stays.
func TestAdoptFailedStartKeepsTheCopy(t *testing.T) {
	g, j := returned(t)
	g.w.on = func(_ context.Context, call string) error {
		if call == "start b" {
			return errors.New("no")
		}
		return nil
	}
	err := g.run.Run(context.Background(), j)
	if r := g.removed(); err == nil || len(r) != 0 {
		t.Errorf("err %v: removed %q", err, r)
	}
}

// A long first reason must not make what the way back adds fail the column's limit.
func TestAdoptLongReason(t *testing.T) {
	g, j := returned(t)
	g.exec(`UPDATE adoptions SET reason = ?`, strings.Repeat("a", 500))
	g.apps.clear = errors.New("WHY")
	_ = g.run.Run(context.Background(), j)
	if got := g.text(`SELECT reason FROM adoptions`); !strings.Contains(got, "way back") || !strings.Contains(got, "WHY") {
		t.Errorf("why the way back failed is not kept: %q", got)
	}
	g.apps.clear, g.apps.left = nil, []string{strings.Repeat("a stopped container of the new app could not be removed ", 9)}
	if err := g.run.Run(context.Background(), j); err != nil || g.state() != jobs.AdoptionReturned {
		t.Errorf("the old app runs, but: %v, %s", err, g.state())
	}
}

// After a failed way back or a restore the new app may run: what is gone is said first.
func TestAdoptGoBackFromAttentionSaysWhatIsGone(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil {
		t.Fatal(err)
	}
	g.exec(`UPDATE adoptions SET state = 'attention'`)
	g.w.edit("a", func(c *agentops.AdoptContainer) { c.ImageID, c.Gone = "", true })
	if err := g.goBack(); err == nil || !strings.Contains(err.Error(), "accept_gone") {
		t.Errorf("went back without a word about the container that is gone: %v", err)
	}
}

// A container that was started and stopped again at once is not a way back.
func TestAdoptReturnLooksAgainAtWhatItStarted(t *testing.T) {
	g, j := returned(t)
	started := false
	g.w.on = func(_ context.Context, call string) error {
		if call == "start b" {
			started = true
		}
		if call == "read" && started {
			g.w.edit("b", func(c *agentops.AdoptContainer) { c.Running = false })
		}
		return nil
	}
	if err := g.run.Run(context.Background(), j); err == nil || !strings.Contains(err.Error(), "was started and does not run") {
		t.Errorf("err = %v, state %s", err, g.state())
	}
}

// M2: a stop that was sent goes on in Docker, so one that still runs as it did is given its
// stop time before it is looked at and started.
func TestAdoptReturnWaitsForAStopThatWasSent(t *testing.T) {
	g, j := returned(t)
	g.exec(`UPDATE adoption_containers SET stop_touched = 1, started_at = '2026-12-01T10:00:00Z' WHERE container_id = ?`, id("b"))
	g.w.edit("b", func(c *agentops.AdoptContainer) {
		c.Running, c.StartedAt, c.StopGraceS = true, "2026-12-01T10:00:00Z", 1
	})
	begin := time.Now()
	_ = g.run.Run(context.Background(), j)
	if d := time.Since(begin); d < time.Second {
		t.Errorf("waited %v", d)
	}
}

// What could not be removed of the new app is named.
func TestAdoptReturnNamesWhatIsLeft(t *testing.T) {
	g, j := returned(t)
	g.apps.left = []string{"a stopped container of the new app could not be removed: 0123456789ab"}
	if err := g.run.Run(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if got := g.text(`SELECT reason FROM adoptions`); !strings.Contains(got, "0123456789ab") {
		t.Errorf("reason %q", got)
	}
}

// The job adopt and a running deploy that go_back cancelled are closed at once.
func TestAdoptGoBackClosesWhatItCancelled(t *testing.T) {
	g, err := ran(t, succeed)
	if err != nil {
		t.Fatal(err)
	}
	flagged := 0
	g.d.Flagged = func() { flagged++ }
	g.register()
	if err := g.goBack(); err != nil || flagged != 1 {
		t.Errorf("%v, flagged %d", err, flagged)
	}
}
