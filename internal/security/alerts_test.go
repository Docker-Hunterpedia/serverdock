package security

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// readsAs makes the reader say what the test wants of the list.
func (r *rig) readsAs(cisa bool, findings ...vuln.Finding) {
	r.d.Read = func(context.Context, vuln.Task) (vuln.Answer, error) {
		return vuln.Answer{Findings: findings, Entries: 100, CISARead: cisa, ListDate: stamp(r.clock)}, nil
	}
}

// days runs the daily check on each of them.
func (r *rig) days(t *testing.T, n int) {
	t.Helper()
	for range n {
		r.clock = r.clock.Add(24 * time.Hour)
		if err := r.d.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE security_sources SET last_modified = '' WHERE source = 'list'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		r.run(t, true)
	}
}

func (r *rig) open(key string) bool {
	for _, e := range r.d.Episodes.Open() {
		if e.Source == SourceVuln && e.Key == key {
			return true
		}
	}
	return false
}

func TestANewProblemUsedInAttacksAlertsAgain(t *testing.T) {
	r := newRig(t)
	r.on(t)
	high := vuln.Finding{ID: "CVE-2026-1", Source: "openssl", Priority: "high", Fixed: "2"}
	first := vuln.Finding{ID: "CVE-2026-2", Source: "linux", Priority: "medium", Used: true}
	r.readsAs(true, high, first)
	r.run(t, true)
	if !r.open("server") || !r.open("used") || len(r.alerts) != 2 {
		t.Fatalf("%+v", r.alerts)
	}
	// Fixed: that alert closes, the other stays.
	r.readsAs(true, high)
	r.days(t, 3)
	if r.open("used") || !r.open("server") {
		t.Fatalf("%+v", r.d.Episodes.Open())
	}
	r.alerts = nil
	r.readsAs(true, high, vuln.Finding{ID: "CVE-2026-3", Source: "openssh", Priority: "low", Used: true})
	r.days(t, 1)
	if len(r.alerts) != 1 || !r.alerts[0].Opened || r.alerts[0].Episode.Key != "used" || !strings.Contains(r.alerts[0].Episode.Title, "openssh") {
		t.Fatalf("%+v", r.alerts)
	}
}

// Without CISA's list nobody knows whether a problem is still used in attacks.
func TestAnUnknownNeverClosesTheAlert(t *testing.T) {
	r := newRig(t)
	r.on(t)
	used := vuln.Finding{ID: "CVE-2026-2", Source: "linux", Priority: "medium", Used: true}
	r.readsAs(true, used)
	r.run(t, true)
	if !r.open("used") {
		t.Fatalf("%+v", r.d.Episodes.Open())
	}
	used.Used = false
	r.readsAs(false, used)
	r.days(t, 4)
	if !r.open("used") {
		t.Fatal("closed without knowing")
	}
}

// Many databases of one version are one alert: the alerts have 64 places for everything.
func TestOneEndOfSupportAlertForAProductAndVersion(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`); err != nil {
			return err
		}
		for i := 1; i <= 70; i++ {
			version := "14"
			if i > 68 {
				version = "14.5" // the same line of releases
			}
			if _, err := tx.Exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (?, 1, ?, 'x', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`, i, fmt.Sprintf("db%d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO databases(service_id, engine, db_name, db_user, engine_version, created_at) VALUES (?, 'postgres', 'a', 'a', ?, 'x')`, i, version); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.clock = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) // PostgreSQL 14 ended in November 2026
	if _, err := r.d.Task(ctx); err != nil {
		t.Fatal(err)
	}
	var databases []string
	for _, e := range r.d.Episodes.Open() {
		if strings.HasPrefix(e.Key, "database:") {
			databases = append(databases, e.Title)
		}
	}
	if len(databases) != 1 || databases[0] != "PostgreSQL 14: support has ended (70 databases)" {
		t.Fatalf("%q", databases)
	}
	// Gone with the last of them.
	if err := r.d.DB.WriteTx(ctx, func(tx *sql.Tx) error { _, err := tx.Exec(`DELETE FROM databases`); return err }); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r.clock = r.clock.Add(24 * time.Hour)
		if _, err := r.d.Task(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := r.episodes(SourceEOL); n > 2 { // the system and Docker may have ended too
		t.Fatal(r.d.Episodes.Open())
	}
	for _, e := range r.d.Episodes.Open() {
		if strings.HasPrefix(e.Key, "database:") {
			t.Fatal(e.Key)
		}
	}
}

// A check that stopped working says so once, quietly, after three days.
func TestACheckThatStoppedWorkingSaysSo(t *testing.T) {
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	r.alerts = nil
	daily := func(n int) {
		for range n {
			r.clock = r.clock.Add(24 * time.Hour)
			if _, err := r.d.Task(context.Background()); err != nil {
				t.Fatal(err)
			}
			r.run(t, true)
		}
	}
	delete(r.files, "/noble") // the publisher is gone
	// Three days the list is still current, and three more are waited.
	daily(6)
	if r.open("stale") {
		t.Fatalf("too early: %+v", r.d.Episodes.Open())
	}
	daily(2)
	var told []string
	for _, a := range r.alerts {
		if a.Episode.Key == "stale" {
			told = append(told, a.Episode.Title)
			if !a.Episode.Quiet {
				t.Error("loud")
			}
		}
	}
	if len(told) != 1 || told[0] != "The daily check for known problems has had no current answer since 1 January 2027" {
		t.Fatalf("%q", told)
	}
	// Off closes it.
	if _, err := r.d.set(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	daily(2)
	if r.open("stale") {
		t.Fatal("still open")
	}
}

func TestACheckThatWorksAgainClosesItsAlert(t *testing.T) {
	r := newRig(t)
	r.on(t)
	// Nothing was ever downloaded: counted from the day it was switched on.
	list := r.files["/noble"]
	delete(r.files, "/noble")
	for range 5 {
		r.clock = r.clock.Add(24 * time.Hour)
		r.run(t, true)
	}
	if !r.open("stale") {
		t.Fatalf("%+v", r.d.Episodes.Open())
	}
	r.files["/noble"] = list
	r.d.Read = func(context.Context, vuln.Task) (vuln.Answer, error) {
		return vuln.Answer{Entries: 100, ListDate: stamp(r.clock)}, nil
	}
	r.days(t, 3)
	if r.open("stale") {
		t.Fatal("still open")
	}
}

// A source that cannot be renewed is said with the state, with the date of the one in use:
// the old list still counts, and the state may well be "ok".
func TestASourceThatCannotBeRenewedIsSaid(t *testing.T) {
	r := newRig(t)
	r.on(t)
	if v := r.run(t, true); len(v.SourceErrors) != 0 {
		t.Fatal(v.SourceErrors)
	}
	if err := r.d.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE security_sources SET entries = 1000, last_modified = '' WHERE source = 'cisa'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.clock = r.clock.Add(24 * time.Hour)
	v := r.run(t, true)
	want := "CISA's list of problems used in attacks could not be renewed: " + whyShorter + ". The one in use is from 28 December 2026."
	if v.State != StateOK || len(v.SourceErrors) != 1 || v.SourceErrors[0] != want {
		t.Fatalf("%s %q", v.State, v.SourceErrors)
	}
	if !strings.Contains(whyShorter, "off and on") {
		t.Error("no remedy")
	}
	// The distribution's error is in the reason already, and is not said twice.
	delete(r.files, "/noble")
	r.clock = r.clock.Add(24 * time.Hour)
	if v = r.run(t, true); len(v.SourceErrors) != 1 || !strings.Contains(v.Reason, "The last download failed") {
		t.Fatalf("%q %q", v.Reason, v.SourceErrors)
	}
}

// A Docker that hangs costs one short wait, not one for each image.
func TestAHungDockerDoesNotHoldTheStatus(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`); err != nil {
			return err
		}
		for i := 1; i <= 5; i++ {
			if _, err := tx.Exec(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
				VALUES (?, 1, ?, 'x', 'tcp', 60, 3, 'stop_first', 10, 10, 'x', 'x')`, i, fmt.Sprintf("web%d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO deploys(id, service_id, number, kind, snapshot_json, status, image_id, actor_kind, actor_id, created_at) VALUES (?, ?, 1, 'deploy', '{}', 'succeeded', ?, 'user', '1', 'x')`, i, i, fmt.Sprintf("sha256:%d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE services SET active_deploy_id = ? WHERE id = ?`, i, i); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	asked := 0
	r.d.ImageWait = 50 * time.Millisecond
	r.d.Image = func(ctx context.Context, _ string) (map[string]string, error) {
		asked++
		if _, has := ctx.Deadline(); !has {
			return nil, errors.New("no limit")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := r.status(t)
	apps := 0
	for _, x := range s.Support {
		if x.Kind == "app" {
			apps++
			if x.Reason != "Docker did not answer." {
				t.Errorf("%+v", x)
			}
		}
	}
	if apps != 5 || asked != 1 {
		t.Fatal(apps, asked)
	}
}

// A clock that was ahead once must not make what it stamped fresh until it catches up.
func TestATimeAheadOfTheClockIsOld(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	if !older(stamp(now.Add(60*24*time.Hour)), now, maxFetchAge) || older(stamp(now.Add(time.Hour)), now, maxFetchAge) {
		t.Fatal("a time more than a day ahead counts as old")
	}
	r := newRig(t)
	r.on(t)
	r.run(t, true)
	if err := r.d.DB.WriteTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE security_sources SET last_good = '2027-06-01T00:00:00Z', last_modified = '' WHERE source = 'eol'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.hits = nil
	r.run(t, true)
	if !slices.Contains(r.hits, "/eol") {
		t.Fatal("the dates were not fetched again", r.hits)
	}
}

// A list that cannot be stored is said, and does not stop the others.
func TestAListThatCannotBeStoredIsSaid(t *testing.T) {
	r := newRig(t)
	r.on(t)
	if err := os.MkdirAll(filepath.Join(r.d.path(fileCISA), "in the way"), 0o700); err != nil {
		t.Fatal(err)
	}
	v := r.run(t, true)
	s, err := r.d.source(context.Background(), sourceCISA)
	if err != nil || s.err != whyNotStored || v.State != StateOK {
		t.Fatalf("%q %v %s %s", s.err, err, v.State, v.Reason)
	}
}
