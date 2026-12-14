package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

type upRig struct {
	*resolverEnv
	args atomic.Value // the raw agent_upgrade request
	up   *AgentUpgrader
	now  atomic.Pointer[time.Time]
	// agent is the first client for web1 (Stop it before Reconnect, or it redials and the two
	// replace each other's session).
	agent interface{ Stop() }
	// upHandler, when set, answers agent_upgrade in place of the default "accepted".
	upHandler atomic.Pointer[func(ctx context.Context, raw json.RawMessage) (any, error)]
}

func newUpRig(t *testing.T, agentVersion string, caps ...string) (*upRig, *hub.Session) {
	t.Helper()
	r := &upRig{resolverEnv: newResolverEnv(t)}
	t0 := time.Now()
	r.now.Store(&t0)
	r.res.cfg.Now = func() time.Time { return *r.now.Load() }
	ops := listOps(nil, "", caps...)
	ops[agent.OpServerInfo] = infoFor(caps...)
	ops[agent.OpAgentUpgrade] = func(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
		r.args.Store(string(raw))
		if h := r.upHandler.Load(); h != nil {
			return (*h)(ctx, raw)
		}
		return agent.UpgradeResult{Accepted: true, From: agentVersion, To: "0.2.0"}, nil
	}
	r.agent = r.EnrolledAgent(t, "web1", ops, func(c *agent.ClientConfig) { c.Version = agentVersion })
	s := r.WaitSession(t, "web1", 0)
	<-s.HelloDone()
	f := goodFacts()
	f.Caps = caps
	s.SetFacts(f)
	s.MarkSynced()
	r.up = &AgentUpgrader{Resolver: r.res, HubVersion: "0.2.0", Disconnect: r.Hub.Disconnect}
	return r, s
}

func infoFor(caps ...string) agent.Handler {
	return func(context.Context, json.RawMessage, *agent.Out) (any, error) {
		var i agent.ServerInfoResult
		i.Instance, i.Caps, i.NowMS, i.Agent, i.DockerRootFreeBytes = goodFacts().Instance, caps, time.Now().UnixMilli(), "x", agent.FreeUnknown
		i.ProxyState.Saved = true
		return i, nil
	}
}

func TestUpgradeAgentSendsOnlyHubVersionAndMarksUpgrading(t *testing.T) {
	r, s := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	// An open log stream (ForStream holds no gate slot) must end with the call: the session is closed.
	out, err := r.up.Upgrade(context.Background(), "web1")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.args.Load(); got != `{"version":"0.2.0"}` {
		t.Errorf("the agent was sent %v", got)
	}
	if out.From != "0.1.0" || out.To != "0.2.0" || out.UpgradingUntil == "" || !out.Accepted || out.Note != "" {
		t.Errorf("%+v", out)
	}
	select {
	case <-s.Closed():
	case <-time.After(5 * time.Second):
		t.Fatal("the session was not closed, so open log streams would outlive the upgrade")
	}
	// Until a new session is synced: busy, transient, with its own words, for For, ForRead, ForStream and Check.
	ctx := context.Background()
	for name, f := range map[string]func() error{
		"For":       func() error { _, err := r.res.For(ctx, RemoteServer("web1")); return err },
		"ForRead":   func() error { _, err := r.res.ForRead(ctx, RemoteServer("web1")); return err },
		"ForStream": func() error { _, err := r.res.ForStream(ctx, RemoteServer("web1")); return err },
		"Check":     func() error { return r.res.Check(ctx, RemoteServer("web1")) },
	} {
		err := f()
		if !errors.Is(err, ErrServerBusy) || !errors.Is(err, ErrServerUpgrading) || !Transient(err) || !strings.Contains(err.Error(), "upgrading its agent") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The gate is free again: the exclusive hold was for the call only.
	if rel, ok := r.res.TryExclusive("web1"); !ok {
		t.Error("the gate stayed held")
	} else {
		rel()
	}
}

func TestServerBusyUntilNewSessionSyncedOrEightMinutes(t *testing.T) {
	r, s := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	r.res.MarkUpgrading("web1", s.Seq)
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Fatal("not marked")
	}
	// The old session being synced does not end it (it is the same Seq).
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Error("the old session ended the mark")
	}
	// A new session that has not finished its sync does not either. The first agent is stopped,
	// so the reconnected one is the only client and its session stays the hub's current one.
	r.agent.Stop()
	r.Hub.Disconnect("web1")
	<-s.Closed()
	ops := listOps(nil, "", agent.CapDeploy, agent.CapUpgrade)
	r.Reconnect(t, "web1", ops)
	s2 := r.WaitSession(t, "web1", s.Seq)
	<-s2.HelloDone()
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Error("an unsynced new session ended the mark")
	}
	s2.SetFacts(goodFacts())
	s2.MarkSynced()
	if _, ok := r.res.Upgrading("web1"); ok {
		t.Error("a synced new session did not end the mark")
	}
	// Or eight minutes pass.
	r.res.MarkUpgrading("web1", s2.Seq)
	t1 := r.now.Load().Add(UpgradeWindow - time.Second)
	r.now.Store(&t1)
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Error("ended early")
	}
	t2 := t1.Add(2 * time.Second)
	r.now.Store(&t2)
	if _, ok := r.res.Upgrading("web1"); ok {
		t.Error("still upgrading after the window")
	}
	if UpgradeWindow != 8*time.Minute {
		t.Error("the window is 8 minutes (Y3)")
	}
}

func TestUpgradeRefusedWhileOpsInUse(t *testing.T) {
	r, _ := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	l, err := r.res.For(context.Background(), RemoteServer("web1"), agent.CapDeploy)
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.up.Upgrade(context.Background(), "web1")
	var ref *servers.UpgradeRefusal
	if !errors.As(err, &ref) || !strings.Contains(ref.Msg, "running on web1") {
		t.Fatalf("%v", err)
	}
	if r.args.Load() != nil {
		t.Error("the agent was asked while a job held the gate")
	}
	l.Release()
	if _, err := r.up.Upgrade(context.Background(), "web1"); err != nil {
		t.Errorf("after the job: %v", err)
	}
}

func TestUpgradeRefusals(t *testing.T) {
	// No upgrade/1 capability: an agent from before this release.
	r, _ := newUpRig(t, "0.1.0", agent.CapDeploy)
	if _, err := r.up.Upgrade(context.Background(), "web1"); err == nil || !strings.Contains(err.Error(), "cannot upgrade itself") {
		t.Errorf("no capability: %v", err)
	}
	// The agent is not older than the hub.
	r, _ = newUpRig(t, "0.2.0", agent.CapDeploy, agent.CapUpgrade)
	if _, err := r.up.Upgrade(context.Background(), "web1"); err == nil || !strings.Contains(err.Error(), "not older than this hub") {
		t.Errorf("same version: %v", err)
	}
	// Offline / unknown.
	if _, err := r.up.Upgrade(context.Background(), "ghost"); err == nil {
		t.Error("an unknown server")
	}
}

// Q4/W2: an agent that closes the session instead of answering has an outcome the hub does not know.
// It says so (200, accepted false, a note), keeps the server marked upgrading, and does not claim
// the upgrade happened or that it was refused.
func TestUpgradeUnknownOutcomeIsReportedHonestly(t *testing.T) {
	r, s := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	h := func(ctx context.Context, _ json.RawMessage) (any, error) {
		r.Hub.Disconnect("web1") // the agent's session ends with no answer
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r.upHandler.Store(&h)
	out, err := r.up.Upgrade(context.Background(), "web1")
	if err != nil {
		t.Fatalf("an unknown outcome is not an error: %v", err)
	}
	if out.Accepted || !strings.Contains(out.Note, "not known") || out.UpgradingUntil == "" || out.From != "0.1.0" {
		t.Errorf("%+v", out)
	}
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Error("the mark was cleared although the outcome is unknown")
	}
	select {
	case <-s.Closed():
	default:
		t.Error("the session is still open")
	}
}

// Q4: the mark is made before the op (the agent may be gone before it answers), under the gate, and a
// definite refusal clears it again.
func TestUpgradeMarksBeforeTheOpAndClearsOnADefiniteRefusal(t *testing.T) {
	r, _ := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	var markedDuring atomic.Bool
	h := func(context.Context, json.RawMessage) (any, error) {
		_, ok := r.res.Upgrading("web1")
		markedDuring.Store(ok)
		return nil, &agent.OpError{Code: agent.CodeConflict, Msg: "x is below this agent's security floor"}
	}
	r.upHandler.Store(&h)
	_, err := r.up.Upgrade(context.Background(), "web1")
	var ref *servers.UpgradeRefusal
	if !errors.As(err, &ref) || !strings.Contains(ref.Msg, "security floor") {
		t.Fatalf("%v", err)
	}
	if !markedDuring.Load() {
		t.Error("the server was not marked upgrading while the op ran")
	}
	if _, ok := r.res.Upgrading("web1"); ok {
		t.Error("a definite refusal left the server marked upgrading")
	}
	// Not accepted, no error: the same.
	h2 := func(context.Context, json.RawMessage) (any, error) { return agent.UpgradeResult{Accepted: false}, nil }
	r.upHandler.Store(&h2)
	if _, err := r.up.Upgrade(context.Background(), "web1"); !errors.As(err, &ref) {
		t.Fatalf("%v", err)
	}
	if _, ok := r.res.Upgrading("web1"); ok {
		t.Error("not accepted left the mark")
	}
}

// Q4: the call does not die with the caller's context (a closed browser tab): it runs to its own
// bound.
func TestUpgradeCallSurvivesTheCallersContext(t *testing.T) {
	r, _ := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	h := func(hctx context.Context, _ json.RawMessage) (any, error) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		if hctx.Err() != nil {
			return nil, hctx.Err()
		}
		return agent.UpgradeResult{Accepted: true, From: "0.1.0", To: "0.2.0"}, nil
	}
	r.upHandler.Store(&h)
	go func() { <-started; cancel() }()
	out, err := r.up.Upgrade(ctx, "web1")
	if err != nil || !out.Accepted {
		t.Fatalf("%+v %v", out, err)
	}
}

// Y3: the op may take longer than UpgradeWindow; the window runs from the answer (the swap), so the
// mark is still on and upgrading_until is ahead, in the accepted and the unknown-outcome case.
func TestUpgradeWindowStartsFromTheAnswerNotTheRequest(t *testing.T) {
	r, _ := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	h := func(context.Context, json.RawMessage) (any, error) {
		late := r.now.Load().Add(UpgradeWindow + time.Minute) // the download took longer than the window
		r.now.Store(&late)
		return agent.UpgradeResult{Accepted: true, From: "0.1.0", To: "0.2.0"}, nil
	}
	r.upHandler.Store(&h)
	out, err := r.up.Upgrade(context.Background(), "web1")
	if err != nil || !out.Accepted {
		t.Fatalf("%+v %v", out, err)
	}
	until, err := time.Parse("2006-01-02T15:04:05Z", out.UpgradingUntil)
	if err != nil || !until.After(*r.now.Load()) {
		t.Errorf("upgrading_until %q is not in the future (now %v)", out.UpgradingUntil, *r.now.Load())
	}
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Error("the mark ended before the window that follows the swap")
	}
}

func TestUpgradeUnknownOutcomeWindowStartsFromTheEnd(t *testing.T) {
	r, _ := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	h := func(ctx context.Context, _ json.RawMessage) (any, error) {
		late := r.now.Load().Add(UpgradeWindow + time.Minute)
		r.now.Store(&late)
		r.Hub.Disconnect("web1")
		<-ctx.Done()
		return nil, ctx.Err()
	}
	r.upHandler.Store(&h)
	out, err := r.up.Upgrade(context.Background(), "web1")
	if err != nil {
		t.Fatal(err)
	}
	until, perr := time.Parse("2006-01-02T15:04:05Z", out.UpgradingUntil)
	if perr != nil || !until.After(*r.now.Load()) {
		t.Errorf("upgrading_until %q is not in the future", out.UpgradingUntil)
	}
	if _, ok := r.res.Upgrading("web1"); !ok {
		t.Error("the mark ended although the outcome is unknown")
	}
}

// A session that ended before the request went out: nothing was sent, the mark is cleared, and the
// refusal says so (ErrNotSent is still an ErrServerDisconnected for every other caller).
func TestUpgradeSessionGoneBeforeSendClearsTheMark(t *testing.T) {
	r, s := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	var sent atomic.Bool
	h := func(context.Context, json.RawMessage) (any, error) { sent.Store(true); return nil, nil }
	r.upHandler.Store(&h)
	bc := &boundCaller{r: r.res, s: s, name: "web1"}
	r.Hub.Disconnect("web1")
	<-s.Closed()
	_, err := bc.Call(context.Background(), agent.OpAgentUpgrade, nil, nil)
	if !errors.Is(err, ErrNotSent) || !errors.Is(err, ErrServerDisconnected) || !Transient(err) {
		t.Fatalf("%v", err)
	}
	// The same through Upgrade: the session closes between the checks and the call.
	r2, s2 := newUpRig(t, "0.1.0", agent.CapDeploy, agent.CapUpgrade)
	r2.up.Resolver.cfg.Now = func() time.Time {
		r2.Hub.Disconnect("web1") // the first r.now() call is MarkUpgrading's, before the op
		<-s2.Closed()
		return time.Now()
	}
	_, uerr := r2.up.Upgrade(context.Background(), "web1")
	var ref *servers.UpgradeRefusal
	if !errors.As(uerr, &ref) || !strings.Contains(ref.Msg, "nothing was sent") {
		t.Fatalf("%v", uerr)
	}
	if _, ok := r2.res.Upgrading("web1"); ok {
		t.Error("the mark stayed although nothing was sent")
	}
	if sent.Load() {
		t.Error("the agent was asked")
	}
}
