package adopt

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// A single file is mounted so that it cannot run: what the app runs is refused before the
// stop, everything else that changes is ticked.
func TestAdoptSingleFileModes(t *testing.T) {
	for name, c := range map[string]struct {
		entry, cmd, health []string
		target             string
		want               bool
	}{
		"the entrypoint":       {entry: []string{"/e.sh"}, target: "/e.sh", want: true},
		"by its name":          {entry: []string{"e.sh"}, target: "/usr/local/bin/e.sh", want: true},
		"a name elsewhere":     {entry: []string{"e.sh"}, target: "/opt/e.sh"},
		"the command":          {cmd: []string{"/e.sh", "x"}, target: "/e.sh", want: true},
		"an argument":          {entry: []string{"sh", "/e.sh"}, target: "/e.sh"},
		"the check's program":  {health: []string{"CMD", "/e.sh"}, target: "/e.sh", want: true},
		"the check's line":     {health: []string{"CMD-SHELL", "/e.sh || exit 1"}, target: "/e.sh", want: true},
		"the check's argument": {health: []string{"CMD", "sh", "/e.sh"}, target: "/e.sh"},
	} {
		raw := &agentops.AdoptRaw{Entrypoint: c.entry, Command: c.cmd, Health: c.health}
		if got := runs(raw, c.health != nil, c.target); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for perm, want := range map[int]int{0o400: 0o400, 0o600: 0o600, 0o700: 0o600, 0o755: 0o644, 0o777: 0o644, 0o660: 0o640, 0o444: 0o444, 0o604: 0o444, 0: 0o444} {
		if got := policy.KeptFileMode(perm); got != want {
			t.Errorf("%04o is kept as %04o", perm, got)
		}
	}

	g := newStarter(t)
	g.w.edit("a", func(c *agentops.AdoptContainer) { c.Mounts[1].FileMode = 0o755 })
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, d := range service(t, p, "shop-web-1").Confirm {
		keys = append(keys, d.Key)
	}
	if !p.Ready || !slices.Contains(keys, "file_mode") || !slices.Contains(keys, "file_writes") {
		t.Fatalf("%v %v %s", p.Ready, keys, reasons(p))
	}
	raw := g.w.raw[id("a")]
	raw.Entrypoint = []string{"/etc/web.conf"}
	g.w.raw[id("a")] = raw
	p, err = g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Ready || !strings.Contains(reasons(p), "cannot be run") {
		t.Errorf("an entrypoint that cannot run: %v %s", p.Ready, reasons(p))
	}
}

// The mode of the old file goes to the new one.
func TestAdoptRunKeepsTheFileMode(t *testing.T) {
	g := newStarter(t)
	g.w.edit("a", func(c *agentops.AdoptContainer) { c.Mounts[1].FileMode = 0o600 })
	g.queued()
	_ = g.run.Run(context.Background(), g.job())
	var service, version int64
	var sealed []byte
	if err := g.st.R.QueryRow(`SELECT v.service_id, v.version, v.ciphertext FROM service_file_versions v JOIN services s ON s.file_version_id = v.id WHERE s.name = 'web'`).
		Scan(&service, &version, &sealed); err != nil {
		t.Fatal(err)
	}
	got, err := g.d.Box.Open(fmt.Sprintf("service_file_versions/%d/v%d", service, version), sealed)
	if err != nil || !strings.Contains(string(got), `"mode":384`) { // 0600
		t.Errorf("the files: %v %v", err, strings.Contains(string(got), `"mode":292`))
	}
}

// A check that the reader leaves out is not set, so nothing is asked and the start works.
func TestAdoptLeftOutHealthCheck(t *testing.T) {
	g := newStarter(t)
	g.w.edit("a", func(c *agentops.AdoptContainer) {
		c.Health = &agentops.AdoptHealth{Command: []string{"ok"}, IntervalNS: 600e9, TimeoutNS: 30e9, Retries: 3}
	})
	raw := g.w.raw[id("a")]
	raw.Health = []string{"CMD", "ok"}
	g.w.raw[id("a")] = raw
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	web := service(t, p, "shop-web-1")
	if slices.ContainsFunc(web.Commands, func(c PlanCommand) bool { return c.Field == "healthcheck" }) {
		t.Fatalf("it is asked about: %+v", web.Commands)
	}
	g.queued()
}

// A hidden part becomes a variable, so the dry run counts it.
func TestAdoptPlanCountsHiddenPartsAsVariables(t *testing.T) {
	g := newStarter(t)
	raw := g.w.raw[id("a")]
	g.w.edit("a", func(c *agentops.AdoptContainer) {
		for i := range policy.MaxEnvVars - 2 {
			name := "V" + strings.Repeat("A", i+1)
			c.Env = append(c.Env, agentops.AdoptEnv{Name: name})
			raw.Env = append(raw.Env, agentops.AdoptValue{Name: name, Value: "a-long-value-" + name})
		}
	})
	g.w.raw[id("a")] = raw
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Ready || !strings.Contains(reasons(p), "variables") {
		t.Errorf("%v %s", p.Ready, reasons(p))
	}
}

func TestAdoptFileThatCannotBeRead(t *testing.T) {
	g := newStarter(t)
	g.w.edit("a", func(c *agentops.AdoptContainer) {})
	in := g.input()
	reads := 0
	g.w.on = func(_ context.Context, call string) error {
		if call == "read" {
			if reads++; reads == 2 { // the start's own second read
				delete(g.w.files, "/etc/web.conf")
				g.w.unreadable = true
			}
		}
		return nil
	}
	if _, err := g.start(fresh(), in, "shop"); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("start: %v", err)
	}
	g.w.on = nil
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Ready || !strings.Contains(reasons(p), "the file cannot be read") {
		t.Errorf("plan: %v %s", p.Ready, reasons(p))
	}
}

// Folders have no size: the disk is still looked at.
func TestAdoptPlanAsksForSpaceWithUnknownSizes(t *testing.T) {
	g := newStarter(t)
	g.w.edit("a", func(c *agentops.AdoptContainer) { c.Mounts = c.Mounts[:1] })
	g.w.edit("b", func(c *agentops.AdoptContainer) {
		c.Mounts = []agentops.AdoptMount{{Target: "/var/lib/postgresql", Kind: "folder", Source: "/opt/shop/db"}}
	})
	g.d.Free = func(context.Context) (uint64, error) { return 10 << 20, nil }
	g.register()
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Ready || !strings.Contains(reasons(p), "at least 0 MiB") {
		t.Errorf("%v %s", p.Ready, reasons(p))
	}
}

// What changed between the plan and the job stops it before anything of the old app is.
func TestAdoptRunAsksAgainBeforeTheStop(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*starter)
		want   string
	}{
		"the disk filled": {func(g *starter) {
			g.d.Free = func(context.Context) (uint64, error) { return 1 << 20, nil }
			g.register()
		}, "are free on Docker's disk"},
		"the image cannot be read": {func(g *starter) { delete(g.w.images, digestOf("a")) }, "its image cannot be read"},
	} {
		g := newStarter(t)
		g.queued()
		j := g.job()
		c.change(g)
		if err := g.run.Run(context.Background(), j); err == nil {
			t.Fatalf("%s: ran", name)
		}
		if got := g.text(`SELECT reason FROM adoptions`); !strings.Contains(got, c.want) || len(g.w.calls) != 0 {
			t.Errorf("%s: %q, calls %v", name, got, g.w.calls)
		}
	}
}

// The reason says what really ended the job.
func TestAdoptRunSaysWhatEndedIt(t *testing.T) {
	for name, c := range map[string]struct {
		cause error
		want  string
	}{
		"a cancel":            {jobs.CancelCause{Reason: "asked by a person"}, "asked by a person"},
		"ServerDock stopping": {jobs.ErrShutdown, "ServerDock was stopped while the adoption ran"},
	} {
		g := newStarter(t)
		g.d.Log = g.slogger()
		g.register()
		g.queued()
		j := g.job()
		ctx, cancel := context.WithCancelCause(context.Background())
		g.w.on = func(call context.Context, n string) error {
			if strings.HasPrefix(n, "copy") {
				cancel(c.cause)
				return errors.Join(errors.New("cut off"), call.Err())
			}
			return nil
		}
		if err := g.run.Run(ctx, j); err == nil {
			t.Fatalf("%s: ran", name)
		}
		if got := g.text(`SELECT reason FROM adoptions`); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
		g.logs.mu.Lock()
		logged := strings.Contains(g.logs.b.String(), byHandDir)
		g.logs.mu.Unlock()
		if logged != errors.Is(c.cause, jobs.ErrShutdown) {
			t.Errorf("%s: the file's path logged: %v", name, logged)
		}
	}
}

// Moving one argument says nothing about the rest of the command (security S1).
func TestAdoptRestOfACommandIsAsked(t *testing.T) {
	g := newStarter(t)
	in := g.input()
	in.NoSecret = nil
	if _, err := g.start(fresh(), in, "shop"); err == nil || !strings.Contains(err.Error(), "stored readable") {
		t.Errorf("started without a word about the rest of the command: %v", err)
	}
}

// A volume that the copy would give up on is refused before the outage (security S2).
func TestAdoptPlanRefusesATooLargeVolume(t *testing.T) {
	g := newStarter(t)
	g.w.sizes["shop_db_data"] = agentops.MaxVolumeBytes + 1
	p, err := g.invoke(admin(), PlanIn{Containers: []string{id("a")}, Project: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Ready || !strings.Contains(reasons(p), "the most that is copied") {
		t.Errorf("%v %s", p.Ready, reasons(p))
	}
}
