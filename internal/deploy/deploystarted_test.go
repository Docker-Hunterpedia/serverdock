package deploy

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/notify"
)

type progressSender struct {
	mu   sync.Mutex
	sent []string
}

func (p *progressSender) Enabled(context.Context) ([]notify.Channel, error) {
	return []notify.Channel{{ID: 1, Name: "ops", Kind: notify.KindWebhook, Sealed: true, Deploys: true}}, nil
}

func (p *progressSender) SendTo(_ context.Context, _ notify.Channel, m notify.Message) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sent = append(p.sent, m.Text)
	return nil
}

// Plan 0067: with the runner's own hooks, two real deploys in a row each report their
// start before their end.
func TestARealDeployReportsItsStartThenItsEnd(t *testing.T) {
	g := newRRig(t)
	s := &progressSender{}
	eng := &alerts.Engine{DB: g.st, Sender: s}
	t.Cleanup(eng.Close)
	g.runner.cfg.OnDeployStarted = eng.DeployStarted
	g.runner.cfg.OnFinished = eng.DeployFinished
	g.start(false)
	for range 2 {
		d, job := g.deploy(g.svc)
		if st := g.wait(job); st != jobs.StateSucceeded {
			t.Fatalf("job %s: %+v", st, g.row(d))
		}
		eng.Wait()
	}
	eng.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	want := "Deploy #1 started.|Deploy #1 is live.|Deploy #2 started.|Deploy #2 is live."
	if got := strings.Join(s.sent, "|"); got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
}

// A deploy that is tried again says once that it started.
func TestARetriedDeployStartsOnce(t *testing.T) {
	g := newRRig(t)
	s := &progressSender{}
	eng := &alerts.Engine{DB: g.st, Sender: s}
	t.Cleanup(eng.Close)
	// Each try that begins is reported; the engine says it once. So a deploy whose first
	// try was refused before it began is still told.
	var begun int
	g.runner.cfg.OnDeployStarted = func(service, deploy int64, number int, kind string) {
		begun++
		eng.DeployStarted(service, deploy, number, kind)
	}
	g.runner.cfg.OnFinished = eng.DeployFinished
	var pulls int
	g.ops.pullFn = func(context.Context, string, func(agentops.PullProgress)) (agentops.PullResult, error) {
		if pulls++; pulls == 1 {
			return agentops.PullResult{}, opErr(agent.CodeDocker, "toomanyrequests: 429")
		}
		return agentops.PullResult{ImageID: testImageID}, nil
	}
	g.start(false)
	d, job := g.deploy(g.svc)
	if st := g.wait(job); st != jobs.StateSucceeded {
		t.Fatalf("job %s: %+v", st, g.row(d))
	}
	eng.Wait()
	if j, err := g.js.Get(context.Background(), job); err != nil || j.Attempt != 2 {
		t.Fatalf("the test needs a second try: %+v %v", j, err)
	}
	if begun != 2 {
		t.Fatalf("tries reported: %d", begun)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if got := strings.Join(s.sent, "|"); got != "Deploy #1 started.|Deploy #1 is live." {
		t.Fatalf("sent %q", got)
	}
}
