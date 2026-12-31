package deploy

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// measured gives the service rows ten-minute figures: n of them, ending age before now, the
// newest holding peakMB and the others half of it.
func (c *cfgRig) measured(n, peakMB int, age time.Duration) {
	c.t.Helper()
	mustExec(c.t, c.st, `DELETE FROM metrics_10m`)
	for i := range n {
		mb := peakMB / 2
		if i == 0 {
			mb = peakMB
		}
		ts := c.runner.cfg.Now().Add(-age - time.Duration(i)*10*time.Minute).Unix()
		mustExec(c.t, c.st, `INSERT INTO metrics_10m (service_id, ts, mem_bytes, mem_peak_bytes, samples) VALUES (?, ?, 1, ?, 40)`, c.svc, ts, int64(mb)<<20+999)
	}
}

func memWarnings(o ServiceOut) []string {
	var out []string
	for _, w := range o.Warnings {
		if w.Code == WarnMemoryBelowUse {
			out = append(out, w.Message)
		}
	}
	return out
}

func TestWarningWhenTheLimitIsBelowRecentUse(t *testing.T) {
	c := newCfgRig(t)
	save := func(mb int) ServiceOut {
		t.Helper()
		in := m{"service": "p/web"}
		if mb > 0 {
			in["memory_mb"] = mb
		}
		out, err := c.setResources(in)
		if err != nil {
			t.Fatal(err)
		}
		return out.Service
	}
	const age = 3 * 24 * time.Hour
	c.measured(6, 412, age)
	day := c.runner.cfg.Now().Add(-age).UTC().Format("2 January")
	want := "The limit is 256 MB, and this app used up to 412 MB on " + day + ". With this limit it may be stopped for using too much memory."
	for name, o := range map[string]ServiceOut{"set_resources": save(256), "get": c.getService()} {
		if got := memWarnings(o); !slices.Equal(got, []string{want}) || o.RecentMemoryMB != 412 || o.MemoryMB != 256 {
			t.Errorf("%s: %q, recent %d, limit %d", name, got, o.RecentMemoryMB, o.MemoryMB)
		}
	}
	// Saving another setting answers with the service too: the page keeps that answer.
	changed, err := c.invoke(adminTok, "services.update", m{"service": "p/web", "drain_s": 11})
	if err != nil {
		t.Fatal(err)
	}
	if o := changed.(ServiceChangeOut).Service; !slices.Equal(memWarnings(o), []string{want}) || o.RecentMemoryMB != 412 {
		t.Errorf("services.update: %q, recent %d", memWarnings(o), o.RecentMemoryMB)
	}
	// The list says nothing of it.
	list := must[ServicesOut](c.svcRig(), "services.list", m{})
	for _, o := range list.Services {
		if len(memWarnings(o)) != 0 || o.RecentMemoryMB != 0 {
			t.Errorf("the list: %+v", o.Warnings)
		}
	}
	for name, mb := range map[string]int{"equal": 412, "higher": 413, "no limit": 0} {
		if got := memWarnings(save(mb)); len(got) != 0 {
			t.Errorf("%s: %q", name, got)
		}
	}
	save(256)
	for name, f := range map[string]func(){
		"five rows are too few": func() { c.measured(5, 412, age) },
		"older than 7 days":     func() { c.measured(6, 412, 7*24*time.Hour+time.Minute) },
		"rows without a figure": func() {
			c.measured(6, 412, age)
			mustExec(t, c.st, `UPDATE metrics_10m SET mem_peak_bytes = NULL WHERE ts < (SELECT max(ts) FROM metrics_10m)`)
		},
		"a static site": func() {
			c.measured(6, 412, age)
			mustExec(t, c.st, `UPDATE services SET static_json = '{"dir":"/srv","spa":false}'`)
		},
	} {
		f()
		if o := c.getService(); len(memWarnings(o)) != 0 || o.RecentMemoryMB != 0 {
			t.Errorf("%s: %q, recent %d", name, memWarnings(o), o.RecentMemoryMB)
		}
		mustExec(t, c.st, `UPDATE services SET static_json = NULL`)
	}
	// An app on another server: nothing, whatever rows there are.
	mustExec(t, c.st, `INSERT INTO servers(name, state, created_at, updated_at) VALUES ('web1', 'pending', 'x', 'x')`)
	mustExec(t, c.st, `INSERT INTO projects (name, server_name, created_at) VALUES ('far', 'web1', 'x')`)
	mustExec(t, c.st, `INSERT INTO services (project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
		SELECT id, 'web', 'nginx:1', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x' FROM projects WHERE name = 'far'`)
	var far int64
	if err := c.st.R.QueryRow(`SELECT max(id) FROM services`).Scan(&far); err != nil {
		t.Fatal(err)
	}
	c.svc, far = far, c.svc
	c.measured(6, 412, age)
	if u, ok := recentMemory(t.Context(), c.st.R, c.svc, c.runner.cfg.Now()); ok {
		t.Errorf("another server: %+v", u)
	}
	c.svc = far
}

// deployLimit runs a deploy by a token whose snapshot holds limitMB, and returns the check
// stage's detail and the deploy's recorded warnings.
func (c *cfgRig) deployLimit(limitMB int, mods ...snapMod) (string, string) {
	c.t.Helper()
	mods = append([]snapMod{func(s *Snapshot) { s.V, s.MemoryMB = SnapshotVersion, limitMB }}, mods...)
	d, job := c.deploy(c.svc, mods...)
	if s := c.wait(job); s != jobs.StateSucceeded {
		c.t.Fatalf("%s: %+v", s, c.row(d))
	}
	var detail string
	if err := c.st.R.QueryRow(`SELECT detail FROM deploy_stages WHERE deploy_id = ? AND stage = ?`, d, StageCheck).Scan(&detail); err != nil {
		c.t.Fatal(err)
	}
	return detail, c.row(d).reason
}

func TestDeployBelowRecentUseRunsAndSaysSo(t *testing.T) {
	c := newCfgRig(t)
	c.sched.OpenGate()
	const age = time.Hour
	c.measured(6, 412, age)
	short := fmt.Sprintf("limit 256 MB, used up to 412 MB on %s; address", c.runner.cfg.Now().Add(-age).UTC().Format("2 January"))
	// The panel's saved limit is higher than what the app used, and the frozen one is lower, as
	// with a serverdock.toml that asks for less: the dialog is silent, the deploy warns.
	if _, err := c.setResources(m{"service": "p/web", "memory_mb": 512}); err != nil {
		t.Fatal(err)
	}
	if got := memWarnings(c.getService()); len(got) != 0 {
		t.Fatalf("the dialog: %q", got)
	}
	detail, warnings := c.deployLimit(256)
	if !strings.HasPrefix(detail, short) || !strings.Contains(warnings, "The limit is 256 MB, and this app used up to 412 MB on ") {
		t.Errorf("detail %q, warnings %q", detail, warnings)
	}
	for name, mb := range map[string]int{"equal": 412, "no limit": 0} {
		if detail, warnings := c.deployLimit(mb); strings.Contains(detail+warnings, "used up to") {
			t.Errorf("%s: detail %q, warnings %q", name, detail, warnings)
		}
	}
	// Ten addresses and the warning about all containers' limits: both numbers of the app's use
	// still stand, because the line is first, and the other warning is still recorded.
	detail, warnings = c.deployLimit(256, func(s *Snapshot) { s.Replicas = 10 })
	if !strings.HasPrefix(detail, short) || !strings.Contains(warnings, "the memory limits of the 10 containers") || !strings.Contains(warnings, "used up to 412 MB") {
		t.Errorf("detail %q, warnings %q", detail, warnings)
	}
	// A query that fails says nothing and fails nothing.
	mustExec(t, c.st, `ALTER TABLE metrics_10m RENAME COLUMN mem_peak_bytes TO gone`)
	if detail, warnings := c.deployLimit(256); strings.Contains(detail+warnings, "used up to") {
		t.Errorf("detail %q, warnings %q", detail, warnings)
	}
	if got := c.getService(); len(memWarnings(got)) != 0 {
		t.Errorf("get: %q", memWarnings(got))
	}
}

// The numbers are written as the form and the card write them.
func TestMegabytesAsThePanelWritesThem(t *testing.T) {
	for n, want := range map[int]string{32: "32 MB", 999: "999 MB", 1000: "1,000 MB", 1412: "1,412 MB", 1048576: "1,048,576 MB"} {
		if got := megabytes(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
	u := memoryUse{mb: 2048, day: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)}
	if got := u.short(1024); got != "limit 1,024 MB, used up to 2,048 MB on 28 December" {
		t.Error(got)
	}
}
