package volumes

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

const remoteInstance = "fedcba9876543210"

// onServer moves the rig's app to an enrolled server with its own agent.
func (g *rig) onServer(several bool, refuse error) (far *fakeAgent, released *int) {
	g.t.Helper()
	for _, q := range []string{
		`INSERT INTO servers(name, state, instance_id, created_at, updated_at) VALUES ('web1', 'pending', '` + remoteInstance + `', 'x', 'x')`,
		// A project never changes server: it is made again on this one.
		`DELETE FROM service_volumes`, `DELETE FROM services`, `DELETE FROM projects`,
		`INSERT INTO projects(id, name, created_at, server_name) VALUES (1, 'shop', 'x', 'web1')`,
		`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at) VALUES (1, 1, 'web', 'nginx:1', 'tcp', 60, 3, 'blue_green', 10, 10, 'x', 'x')`,
		`INSERT INTO service_volumes(service_id, kind, name, target, created_at) VALUES (1, 'volume', 'data', '/data', 'x')`,
	} {
		if _, err := g.d.DB.W.Exec(q); err != nil {
			g.t.Fatal(err)
		}
	}
	far, released = &fakeAgent{files: map[string]string{"far": "away"}}, new(int)
	g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) {
		if refuse != nil {
			return nil, false, nil, refuse
		}
		return far, several, func() { *released++ }, nil
	}
	return far, released
}

// A volume of an app on an enrolled server is copied, restored and removed by that server's
// agent, under the names of its own install.
func TestVolumeOfAnEnrolledServer(t *testing.T) {
	g := newRig(t)
	g.target()
	far, released := g.onServer(true, nil)
	if err := g.copyNow(ModeStop); err != nil {
		t.Fatal(err)
	}
	if len(g.agent.args) != 0 {
		t.Fatalf("this server's agent was asked for the copy: %+v", g.agent.args)
	}
	want := "sd-" + remoteInstance[:8] + "-s1-data"
	if len(far.args) != 1 || far.args[0].Volume != want {
		t.Fatalf("the copy asked for %+v, want the volume %s", far.args, want)
	}
	b := g.copies()[0]
	if b.State != "verified" {
		t.Fatalf("copy %+v", b)
	}
	job := g.must(admin(), "volumes.restore", map[string]any{"service": svc, "backup": b.ID}).(QueuedOut).Job
	if err := g.run(job); err != nil {
		t.Fatal(err)
	}
	if len(g.agent.in) != 0 || len(far.in) != 1 || !strings.HasPrefix(far.in[0].Volume, "sd-"+remoteInstance[:8]+"-s1-data") {
		t.Fatalf("restored by %+v here and %+v there", g.agent.in, far.in)
	}
	if *released != 2 {
		t.Errorf("the server's use was released %d times, want once per job", *released)
	}
}

// An agent that cannot copy volumes is refused before the app is touched.
func TestVolumeCopyRefusedByTheServer(t *testing.T) {
	g := newRig(t)
	g.target()
	held := 0
	hold := g.d.Hold
	g.d.Hold = func(ctx context.Context, id int64) (*deploy.AppHold, error) { held++; return hold(ctx, id) }
	g.onServer(false, actions.Conflict("update the agent of web1 first: it cannot copy or restore volumes"))
	err := g.copyNow(ModeStop)
	if err == nil || !strings.Contains(err.Error(), "update the agent of web1 first") || held != 0 {
		t.Fatalf("err %v, held %d", err, held)
	}
	if len(g.problems) == 0 || !strings.Contains(g.problems[len(g.problems)-1], "update the agent") {
		t.Errorf("needs attention: %v", g.problems)
	}
}

// Without instances/1 the agent may know only one container of an app: a copy with Stop of an
// app of several is refused, and the app is released.
func TestStopCopyOfSeveralContainersNeedsTheAgentToKnowThem(t *testing.T) {
	for _, several := range []bool{false, true} {
		g := newRig(t)
		g.target()
		far, _ := g.onServer(several, nil)
		g.d.Hold = func(context.Context, int64) (*deploy.AppHold, error) {
			return &deploy.AppHold{Containers: []string{strings.Repeat("a", 64), strings.Repeat("b", 64)}, Grace: 7}, nil
		}
		err := g.copyNow(ModeStop)
		if several {
			if err != nil || len(far.args) != 1 || len(far.args[0].Also) != 1 {
				t.Errorf("with instances/1: %v %+v", err, far.args)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "several containers") || len(far.args) != 0 {
			t.Errorf("without instances/1: %v, asked %+v", err, far.args)
		}
	}
}

type paced struct {
	ctx   context.Context
	every time.Duration
}

func (p paced) Read(b []byte) (int, error) {
	select {
	case <-p.ctx.Done():
		return 0, p.ctx.Err()
	case <-time.After(p.every):
		b[0] = 0
		return 1, nil
	}
}

// trickle is an agent that sends a byte now and then: never silent long enough to count as
// stalled.
type trickle struct{ *fakeAgent }

func (trickle) VolumeOut(ctx context.Context, _ agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	err := consume(paced{ctx, 10 * time.Millisecond})
	return agentops.VolumeStreamResult{}, err
}

// A server that only trickles does not hold the slot for hours: the copy is ended.
func TestTricklingServerIsCutOff(t *testing.T) {
	g := newRig(t)
	g.target()
	far, _ := g.onServer(true, nil)
	g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) { return trickle{far}, true, func() {}, nil }
	g.d.minRate, g.d.rateOver = 10<<10, 200*time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	job := g.must(admin(), "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": ModeStop}).(QueuedOut).Job
	j, err := g.sched.Store().Get(ctx, job)
	if err != nil {
		t.Fatal(err)
	}
	err = g.d.Run(ctx, j)
	if err == nil || !strings.Contains(err.Error(), "averaged under 64 KB/s") {
		t.Fatalf("err %v", err)
	}
	if b := g.copies()[0]; b.State != "failed" || !strings.Contains(b.Error, "averaged under") {
		t.Errorf("the row: %+v", b)
	}
}

// What an enrolled agent says about an error reaches the row without control characters.
func TestEnrolledAgentErrorIsCleaned(t *testing.T) {
	g := newRig(t)
	g.target()
	far, _ := g.onServer(true, nil)
	far.err = &agent.OpError{Code: agent.CodeConflict, Msg: "no\x1b[31m\nfake line" + strings.Repeat("x", 1000)}
	if err := g.copyNow(ModeLive); err == nil {
		t.Fatal("the copy did not fail")
	}
	if e := g.copies()[0].Error; strings.ContainsAny(e, "\x1b\n") || len(e) > 320 {
		t.Errorf("the reason: %q", e)
	}
}

// slow is an agent on a slow link: it sends everything, over several windows of the check.
type slow struct{ *fakeAgent }

type chunked struct{ r io.Reader }

func (c chunked) Read(b []byte) (int, error) {
	time.Sleep(5 * time.Millisecond)
	return c.r.Read(b[:min(len(b), 512)])
}

func (s slow) VolumeOut(ctx context.Context, a agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	return s.fakeAgent.VolumeOut(ctx, a, func(r io.Reader) error { return consume(chunked{r}) })
}

// A slow transfer that stays above the floor is not ended.
func TestSlowServerAboveTheFloorFinishes(t *testing.T) {
	g := newRig(t)
	g.target()
	far, _ := g.onServer(true, nil)
	far.files = map[string]string{"big": strings.Repeat("x", 100<<10)}
	g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) { return slow{far}, true, func() {}, nil }
	g.d.minRate, g.d.rateOver = 4<<10, 200*time.Millisecond
	start := time.Now()
	if err := g.copyNow(ModeStop); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 2*g.d.rateOver {
		t.Error("the copy was too quick to pass a window")
	}
}

// What follows the archive goes to the target too: beyond what Docker's padding can be, the
// copy fails, on this server and on an enrolled one.
func TestDataAfterTheArchiveIsBounded(t *testing.T) {
	for _, remote := range []bool{false, true} {
		g := newRig(t)
		g.target()
		a := g.agent
		if remote {
			a, _ = g.onServer(true, nil)
		}
		a.trail = 2 << 20
		err := g.copyNow(ModeLive)
		if err == nil || !strings.Contains(err.Error(), "after the end of the archive") {
			t.Fatalf("remote %v: %v", remote, err)
		}
		if s := g.states(); len(s) != 1 || s[0] != "failed" {
			t.Errorf("remote %v: %v", remote, s)
		}
		a.trail = 64 << 10
		if err := g.copyNow(ModeLive); err != nil {
			t.Errorf("remote %v: the padding of an archive: %v", remote, err)
		}
	}
}

// silent is an agent that accepts an op and then says nothing: at the start of a copy, before it
// takes a restore's data, or after it took all of it.
type silent struct {
	*fakeAgent
	takes bool
}

func (silent) VolumeOut(ctx context.Context, _ agentops.VolumeOutArgs, _ func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	<-ctx.Done()
	return agentops.VolumeStreamResult{}, ctx.Err()
}

func (s silent) VolumeIn(ctx context.Context, _ agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error) {
	if s.takes {
		if err := produce(io.Discard); err != nil {
			return agentops.VolumeStreamResult{}, err
		}
	}
	<-ctx.Done()
	return agentops.VolumeStreamResult{}, ctx.Err()
}

func TestSilentServerIsCutOff(t *testing.T) {
	for _, c := range []struct {
		name, want string
		restore    bool
		takes      bool
	}{
		{"copy", "sent no data", false, false},
		{"restore, no data taken", "did not take the data", true, false},
		{"restore, no result", "did not say in time", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newRig(t)
			g.target()
			far, _ := g.onServer(true, nil)
			var backup int64
			if c.restore {
				if err := g.copyNow(ModeLive); err != nil {
					t.Fatal(err)
				}
				backup = g.copies()[0].ID
			}
			g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) {
				return silent{far, c.takes}, true, func() {}, nil
			}
			g.d.quiet, g.d.answer = 200*time.Millisecond, 200*time.Millisecond
			var job int64
			if c.restore {
				job = g.must(admin(), "volumes.restore", map[string]any{"service": svc, "backup": backup}).(QueuedOut).Job
			} else {
				job = g.must(admin(), "volumes.backup", map[string]any{"service": svc, "volume": "data", "mode": ModeLive}).(QueuedOut).Job
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			j, err := g.sched.Store().Get(ctx, job)
			if err != nil {
				t.Fatal(err)
			}
			if err = g.d.Run(ctx, j); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

// behind is an agent as the real client shows it: the data is asked for at once, and the
// connection takes some of it in before the agent reads. It then reads after a pause, or never.
type behind struct {
	*fakeAgent
	pause time.Duration // 0: never
}

type gated struct {
	ctx   context.Context
	w     io.Writer
	n     int
	pause time.Duration
	open  bool
}

func (g *gated) Write(p []byte) (int, error) {
	if !g.open && g.n+len(p) > 256<<10 {
		var wake <-chan time.Time
		if g.pause > 0 {
			wake = time.After(g.pause)
		}
		select {
		case <-g.ctx.Done():
			return 0, g.ctx.Err()
		case <-wake:
			g.open = true
		}
	}
	g.n += len(p)
	return g.w.Write(p)
}

func (b behind) VolumeIn(ctx context.Context, a agentops.VolumeInArgs, produce func(io.Writer) error) (agentops.VolumeStreamResult, error) {
	return b.fakeAgent.VolumeIn(ctx, a, func(w io.Writer) error { return produce(&gated{ctx: ctx, w: w, pause: b.pause}) })
}

// An agent that needs longer than the stall limit to start reading, but less than the quiet
// limit, gets its restore; one that never reads ends at the quiet limit.
func TestRestoreWaitsForTheAgentToTakeTheData(t *testing.T) {
	for _, c := range []struct {
		pause, quiet time.Duration
		want         string
	}{
		{600 * time.Millisecond, 20 * time.Second, ""},
		{0, 600 * time.Millisecond, "did not take the data"},
	} {
		g := newRig(t)
		g.target()
		far, _ := g.onServer(true, nil)
		far.files = map[string]string{"big": strings.Repeat("x", 2<<20)}
		if err := g.copyNow(ModeLive); err != nil {
			t.Fatal(err)
		}
		g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) {
			return behind{far, c.pause}, true, func() {}, nil
		}
		g.d.stall, g.d.quiet = 200*time.Millisecond, c.quiet
		err := g.run(g.must(admin(), "volumes.restore", map[string]any{"service": svc, "backup": g.copies()[0].ID}).(QueuedOut).Job)
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("pause %v: %v, want %q", c.pause, err, c.want)
		}
	}
}

type lost struct{ *fakeAgent }

func (lost) VolumeOut(context.Context, agentops.VolumeOutArgs, func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	return agentops.VolumeStreamResult{}, fmt.Errorf("web1 %w", deploy.ErrServerDisconnected)
}

// A copy whose server's connection ended says so, not that the target failed.
func TestCopyOfADisconnectedServerSaysWhy(t *testing.T) {
	g := newRig(t)
	g.target()
	far, _ := g.onServer(true, nil)
	g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) { return lost{far}, true, func() {}, nil }
	if err := g.copyNow(ModeLive); err == nil {
		t.Fatal("the copy did not fail")
	}
	if e := g.copies()[0].Error; !strings.Contains(e, "the server disconnected") {
		t.Errorf("the reason: %q", e)
	}
}

type reset struct{ *fakeAgent }

func (reset) VolumeOut(context.Context, agentops.VolumeOutArgs, func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	return agentops.VolumeStreamResult{}, fmt.Errorf("reading the data: %w", yamux.ErrConnectionReset)
}

// A copy whose stream was reset says that the connection was cut, not that the target failed.
func TestCopyOverAResetStreamSaysWhy(t *testing.T) {
	g := newRig(t)
	g.target()
	far, _ := g.onServer(true, nil)
	g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) { return reset{far}, true, func() {}, nil }
	if err := g.copyNow(ModeLive); err == nil {
		t.Fatal("the copy did not fail")
	}
	if e := g.copies()[0].Error; !strings.Contains(e, "the connection to the server was cut") {
		t.Errorf("the reason: %q", e)
	}
}

// rereading is an agent that reads a changed volume again: for a while it sends no data, only
// signs that it is at work.
type rereading struct{ *fakeAgent }

type quietReader struct {
	r     io.Reader
	alive func()
	done  bool
}

func (q *quietReader) OnAlive(f func()) { q.alive = f }

func (q *quietReader) Read(b []byte) (int, error) {
	if !q.done {
		q.done = true
		n, err := q.r.Read(b[:min(len(b), 512)])
		return n, err
	}
	for range 20 {
		time.Sleep(50 * time.Millisecond)
		if q.alive != nil {
			q.alive()
		}
	}
	return q.r.Read(b)
}

func (s rereading) VolumeOut(ctx context.Context, a agentops.VolumeOutArgs, consume func(io.Reader) error) (agentops.VolumeStreamResult, error) {
	return s.fakeAgent.VolumeOut(ctx, a, func(r io.Reader) error { return consume(&quietReader{r: r}) })
}

// Signs of life count at the floor, so that a healthy live copy of a big volume is not cut.
func TestSignsOfLifeCountAtTheFloor(t *testing.T) {
	g := newRig(t)
	g.target()
	far, _ := g.onServer(true, nil)
	g.d.Server = func(context.Context, int64) (Ops, bool, func(), error) { return rereading{far}, true, func() {}, nil }
	g.d.minRate, g.d.rateOver = 4<<10, 300*time.Millisecond
	if err := g.copyNow(ModeLive); err != nil {
		t.Fatal(err)
	}
}
