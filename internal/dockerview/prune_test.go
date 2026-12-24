package dockerview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func (f *fullOps) RemoveForeign(ctx context.Context, a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
	f.mu.Lock()
	f.removed = append(f.removed, a)
	fn := f.removeFn
	f.mu.Unlock()
	if fn != nil {
		return fn(a)
	}
	return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
}

func (f *fullOps) removeCalls() []agentops.RemoveForeignArgs {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agentops.RemoveForeignArgs(nil), f.removed...)
}

type pruneRig struct {
	*rig
	fo  *fullOps
	reg *actions.Registry
}

func newPruneRig(t *testing.T) *pruneRig {
	g, fo := newFullRig(t)
	reg := actions.New(g.al, quiet())
	Register(reg, g.v)
	RegisterReads(reg, g.v)
	RegisterPrune(reg, g.v)
	return &pruneRig{rig: g, fo: fo, reg: reg}
}

func (p *pruneRig) admin(fresh bool) actions.Actor {
	until := time.Time{}
	if fresh {
		until = time.Now().Add(5 * time.Minute)
	}
	return actions.UserActor("1", actions.RoleAdmin, actions.ScopeAdmin, until)
}

func (p *pruneRig) run(a actions.Actor, in PruneIn, confirm string) (actions.Result, error) {
	raw, _ := json.Marshal(in)
	return p.reg.Invoke(context.Background(), a, "docker.prune", raw, actions.Options{Confirm: confirm})
}

func items(kind string, n int) []PruneItem {
	var out []PruneItem
	for i := 1; i <= n; i++ {
		switch kind {
		case "images":
			out = append(out, PruneItem{Ref: fmt.Sprintf("sha256:%064x", i), Fingerprint: strings.Repeat("a", 64)})
		case "volumes":
			out = append(out, PruneItem{Ref: fmt.Sprintf("vol%d", i), Fingerprint: created})
		default:
			out = append(out, PruneItem{Ref: hid(i), Fingerprint: created})
		}
	}
	return out
}

func TestPruneTargets(t *testing.T) {
	for _, c := range []struct {
		in   PruneIn
		want string
	}{
		{PruneIn{Kind: "containers", Items: items("containers", 3)}, "prune 3 containers"},
		{PruneIn{Kind: "images", Items: items("images", 1)}, "prune 1 images"},
		{PruneIn{Kind: "networks", Items: items("networks", 2)}, "prune 2 networks"},
		{PruneIn{Kind: "volumes", Items: items("volumes", 1)}, "vol1"},
		{PruneIn{Kind: "volumes", Items: items("volumes", 2)}, "delete 2 volumes"},
		{PruneIn{Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: created}}, Cutoff: created}, "prune build cache"},
	} {
		if got := pruneTarget(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", c.in.Kind, got, c.want)
		}
	}
}

func TestPrunePolicy(t *testing.T) {
	p := newPruneRig(t)
	in := PruneIn{Kind: "containers", Items: items("containers", 3)}
	const confirm = "prune 3 containers"
	if _, err := p.run(p.admin(true), in, confirm); err != nil {
		t.Fatalf("admin session with fresh 2FA: %v", err)
	}
	// Every token (admin included), MCP and webhook is denied.
	for name, a := range map[string]actions.Actor{
		"admin token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeAdmin), "write token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeWrite),
		"read token": actions.TokenActor("t", actions.RoleAdmin, actions.ScopeRead), "mcp": actions.MCPActor("t", actions.RoleAdmin), "webhook": actions.WebhookActor("h", confirm),
	} {
		if _, err := p.run(a, in, confirm); !errors.Is(err, actions.ErrDenied) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A session without fresh 2FA gets mfa_required; a wrong Confirm gets confirm.
	var de *actions.DeniedError
	if _, err := p.run(p.admin(false), in, confirm); !errors.As(err, &de) || de.Code != "mfa_required" {
		t.Errorf("no fresh 2FA: %v", err)
	}
	if _, err := p.run(p.admin(true), in, "prune 2 containers"); !errors.As(err, &de) || de.Code != "confirm" {
		t.Errorf("wrong confirm: %v", err)
	}
	// A member (write scope) is not an admin.
	if _, err := p.run(actions.UserActor("2", actions.RoleAdmin, actions.ScopeWrite, time.Now().Add(time.Minute)), in, confirm); !errors.Is(err, actions.ErrDenied) {
		t.Errorf("write scope session: %v", err)
	}
}

func TestPruneIsNeverUnattended(t *testing.T) {
	p := newPruneRig(t)
	for _, a := range p.reg.List() {
		if a.Name == "docker.prune" && (a.System != "" || a.Risk != actions.RiskDestructive) {
			t.Fatalf("docker.prune: risk %v, System %q", a.Risk, a.System)
		}
	}
	// The SystemInvoker is denied: there is no System reason.
	sys := p.reg.SystemInvoker()
	raw, _ := json.Marshal(PruneIn{Kind: "containers", Items: items("containers", 1)})
	if _, err := sys.Invoke(t.Context(), "docker.prune", raw, actions.Options{}); !errors.Is(err, actions.ErrDenied) {
		t.Fatalf("the system actor ran docker.prune: %v", err)
	}
	if n := len(p.fo.removeCalls()); n != 0 {
		t.Fatalf("%d agent calls", n)
	}
	// The security model names it, as deliberately not unattended.
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "security-unattended.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(doc), "`docker.prune` (plan 0022, ADR 0025) is **deliberately not here**") {
		t.Fatal("docs/security-unattended.md does not say that docker.prune is deliberately not in the unattended list")
	}
	if missing := actions.UnlistedUnattendedDestructive(p.reg.List(), string(doc)); len(missing) != 0 {
		t.Fatalf("unlisted unattended destructive actions: %v", missing)
	}
}

func TestPruneValidate(t *testing.T) {
	good := func(kind string, n int) PruneIn { return PruneIn{Kind: kind, Items: items(kind, n)} }
	bad := map[string]PruneIn{
		"no items":           {Kind: "containers"},
		"unknown kind":       {Kind: "everything", Items: items("containers", 1)},
		"201 items":          good("containers", 201),
		"21 volumes":         good("volumes", 21),
		"short container":    {Kind: "containers", Items: []PruneItem{{Ref: "abc", Fingerprint: created}}},
		"image by name":      {Kind: "images", Items: []PruneItem{{Ref: "nginx:1", Fingerprint: strings.Repeat("a", 64)}}},
		"image bad hash":     {Kind: "images", Items: []PruneItem{{Ref: imgid("a"), Fingerprint: "xyz"}}},
		"volume path":        {Kind: "volumes", Items: []PruneItem{{Ref: "../x", Fingerprint: created}}},
		"bad time":           {Kind: "networks", Items: []PruneItem{{Ref: hid(1), Fingerprint: "yesterday"}}},
		"duplicates":         {Kind: "containers", Items: []PruneItem{{Ref: hid(1), Fingerprint: created}, {Ref: hid(1), Fingerprint: created}}},
		"cutoff elsewhere":   {Kind: "containers", Items: items("containers", 1), Cutoff: created},
		"cache no cutoff":    {Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: created}}},
		"cache bad ref":      {Kind: "build_cache", Items: []PruneItem{{Ref: "x", Fingerprint: created}}, Cutoff: created},
		"cache two items":    {Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: created}, {Ref: "build_cache", Fingerprint: created}}, Cutoff: created},
		"cache fp != cutoff": {Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: "2026-01-01T00:00:00Z"}}, Cutoff: created},
	}
	for name, in := range bad {
		if err := in.Validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, in := range []PruneIn{good("containers", 200), good("images", 200), good("volumes", 20), good("networks", 1),
		{Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: created}}, Cutoff: created}} {
		if err := in.Validate(); err != nil {
			t.Errorf("%s: %v", in.Kind, err)
		}
	}
}

// The largest items of each kind: 200 of them fit the registry's 64 KiB input cap.
func TestPruneInputAtTheCapsFitsMaxInputBytes(t *testing.T) {
	long := strings.Repeat("v", 128)
	for kind, mk := range map[string]func(i int) PruneItem{
		"containers": func(i int) PruneItem { return PruneItem{Ref: hid(i), Fingerprint: "2026-01-02T03:04:05.123456789Z"} },
		"images":     func(i int) PruneItem { return PruneItem{Ref: imgid("a"), Fingerprint: strings.Repeat("f", 64)} },
		"networks":   func(i int) PruneItem { return PruneItem{Ref: hid(i), Fingerprint: "2026-01-02T03:04:05.123456789Z"} },
	} {
		in := PruneIn{Kind: kind}
		for i := 0; i < 200; i++ {
			it := mk(i + 1)
			if kind == "images" {
				it.Ref = imgid(fmt.Sprintf("%x", i%16))[:7+64-4] + fmt.Sprintf("%04x", i)
			}
			in.Items = append(in.Items, it)
		}
		raw, _ := json.Marshal(in)
		if len(raw) >= 64<<10 {
			t.Errorf("%s: %d bytes", kind, len(raw))
		}
	}
	// 20 volumes of 128 bytes, and 200 container items, are far under it.
	in := PruneIn{Kind: "volumes"}
	for i := 0; i < 20; i++ {
		in.Items = append(in.Items, PruneItem{Ref: long[:120] + fmt.Sprintf("%08d", i), Fingerprint: "2026-01-02T03:04:05.123456789Z"})
	}
	if raw, _ := json.Marshal(in); len(raw) >= 64<<10 || in.Validate() != nil {
		t.Errorf("volumes: %d bytes, %v", len(raw), in.Validate())
	}
	if actions.MaxInputBytes < 64<<10 {
		t.Errorf("MaxInputBytes is %d", actions.MaxInputBytes)
	}
}

func TestTheConfirmedCountIsWhatIsProcessed(t *testing.T) {
	p := newPruneRig(t)
	p.exec(`INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'nginx:1', 1)`, imgid("1"))
	in := PruneIn{Kind: "images", Items: []PruneItem{
		{Ref: imgid("2"), Fingerprint: strings.Repeat("a", 64)},
		{Ref: imgid("1"), Fingerprint: strings.Repeat("a", 64)}, // ServerDock's, by the database
		{Ref: imgid("3"), Fingerprint: strings.Repeat("a", 64)},
	}}
	if _, err := p.run(p.admin(true), in, "prune 2 images"); err == nil {
		t.Fatal("prune 2 images was accepted for 3 items")
	}
	res, err := p.run(p.admin(true), in, "prune 3 images")
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(PruneOut)
	if len(out.Outcomes) != 3 || out.Removed+out.Kept+out.NotTried+out.Unknown != 3 || out.Removed != 2 || out.Kept != 1 {
		t.Fatalf("%+v", out)
	}
	if o := out.Outcomes[1]; o.Ref != imgid("1") || o.Status != StatusKept || o.Reason != "it is ServerDock's" {
		t.Fatalf("the dropped item: %+v", o)
	}
	calls := p.fo.removeCalls()
	if len(calls) != 2 || calls[0].Ref != imgid("2") || calls[1].Ref != imgid("3") {
		t.Fatalf("agent calls %+v: the agent got a call for a ServerDock item, or an item was added", calls)
	}
	for _, c := range calls {
		if c.InstanceID != install || c.Kind != "images" {
			t.Fatalf("%+v", c)
		}
	}
	// A volume of this install, by name.
	p.fo.removed = nil
	vin := PruneIn{Kind: "volumes", Items: []PruneItem{{Ref: "sd-" + install[:8] + "-s7-data", Fingerprint: created}, {Ref: "free", Fingerprint: created}}}
	res, err = p.run(p.admin(true), vin, "delete 2 volumes")
	if err != nil {
		t.Fatal(err)
	}
	if o := res.Out.(PruneOut); o.Kept != 1 || len(p.fo.removeCalls()) != 1 || p.fo.removeCalls()[0].Ref != "free" {
		t.Fatalf("%+v %+v", o, p.fo.removeCalls())
	}
}

func TestPruneOutcomesAndSummaries(t *testing.T) {
	p := newPruneRig(t)
	p.fo.stopped = list[dockerapi.InvContainer]()
	for i := 1; i <= 4; i++ {
		c := ctr(i, fmt.Sprintf("c%d", i), "exited", imgid("a"), dockerapi.SDFacts{}, nil, nil)
		c.SizeRw, c.Created = 100<<20, 1700000000
		p.fo.stopped.Items = append(p.fo.stopped.Items, c)
	}
	p.fo.stopped.Total = len(p.fo.stopped.Items)
	pv, err := p.v.Preview(t.Context(), "containers")
	if err != nil || len(pv.Items) != 4 {
		t.Fatalf("%+v %v", pv, err)
	}
	in := PruneIn{Kind: "containers"}
	for _, it := range pv.Items {
		in.Items = append(in.Items, PruneItem{Ref: it.Ref, Fingerprint: it.Fingerprint})
	}
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		switch a.Ref {
		case hid(2):
			return agentops.RemoveForeignResult{Outcome: agentops.OutcomeKept, Reason: "running now"}, nil
		case hid(3):
			return agentops.RemoveForeignResult{Outcome: agentops.OutcomeGone}, nil
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	res, err := p.run(p.admin(true), in, "prune 4 containers")
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(PruneOut)
	if out.Removed != 3 || out.Kept != 1 || out.FreedEstimate == nil || *out.FreedEstimate != 200<<20 {
		t.Fatalf("%+v", out)
	}
	if out.Summary != "Done: 3 containers removed (about 200 MB). 1 kept: running now." {
		t.Fatalf("summary %q", out.Summary)
	}

	// Docker stops answering at the second item: the loop stops, the rest are not tried.
	p.v.invalidatePreviews()
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if a.Ref == hid(2) {
			return agentops.RemoveForeignResult{Outcome: agentops.OutcomeStopped, Reason: "Docker did not answer"}, nil
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	res, err = p.run(p.admin(true), in, "prune 4 containers")
	if err != nil {
		t.Fatal(err)
	}
	out = res.Out.(PruneOut)
	if out.Removed != 1 || out.Unknown != 1 || out.NotTried != 2 || !strings.Contains(out.Stopped, "Stopped: 1 removed before it; the rest were not tried.") {
		t.Fatalf("%+v", out)
	}
	if !strings.Contains(out.Summary, "Stopped: 1 removed before it") || !strings.Contains(out.Summary, "unknown outcome") {
		t.Fatalf("summary %q", out.Summary)
	}

	// An agent that is gone is the same: unknown, never "removed".
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		return agentops.RemoveForeignResult{}, errors.New("session closed")
	}
	res, err = p.run(p.admin(true), in, "prune 4 containers")
	if out = res.Out.(PruneOut); err != nil || out.Removed != 0 || out.Unknown != 1 || out.NotTried != 3 {
		t.Fatalf("%+v %v", out, err)
	}

	// The 10-minute bound (a fake clock): the rest are "not tried (time limit)".
	p.fo.removed = nil
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		p.clk.Add(11 * time.Minute)
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	res, err = p.run(p.admin(true), in, "prune 4 containers")
	if out = res.Out.(PruneOut); err != nil || out.Removed != 1 || out.NotTried != 3 || len(p.fo.removeCalls()) != 1 ||
		out.Outcomes[1].Reason != "not tried (time limit)" || !strings.Contains(out.Summary, "3 not tried (time limit)") {
		t.Fatalf("%+v %v", out, err)
	}
}

func TestBuildCachePrune(t *testing.T) {
	p := newPruneRig(t)
	cutoff := p.clk.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	in := PruneIn{Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: cutoff}}, Cutoff: cutoff}
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if a.Cutoff != cutoff {
			t.Errorf("the cutoff did not reach the agent: %q", a.Cutoff)
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved, Reclaimed: 3_400_000_000}, nil
	}
	res, err := p.run(p.admin(true), in, "prune build cache")
	if err != nil {
		t.Fatal(err)
	}
	out := res.Out.(PruneOut)
	if out.SpaceReclaimed == nil || *out.SpaceReclaimed != 3_400_000_000 || !strings.Contains(out.Summary, "3.2 GB freed (Docker's figure)") {
		t.Fatalf("%+v", out)
	}
	// A cutoff older than an hour, or in the future, is refused before the agent is asked.
	p.fo.removed = nil
	for _, c := range []string{p.clk.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano), p.clk.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)} {
		bin := PruneIn{Kind: "build_cache", Items: []PruneItem{{Ref: "build_cache", Fingerprint: c}}, Cutoff: c}
		if _, err := p.run(p.admin(true), bin, "prune build cache"); !errors.Is(err, actions.ErrInvalidInput) {
			t.Errorf("cutoff %s: %v", c, err)
		}
	}
	if len(p.fo.removeCalls()) != 0 {
		t.Fatal("the agent was asked with a bad cutoff")
	}
}

func TestPruneDropsTheInventoryCache(t *testing.T) {
	p := newPruneRig(t)
	if _, err := p.v.Read(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	before := p.ops.calls.Load()
	if _, err := p.run(p.admin(true), PruneIn{Kind: "containers", Items: items("containers", 1)}, "prune 1 containers"); err != nil {
		t.Fatal(err)
	}
	if p.tm.count() != 0 {
		t.Fatal("the cache timer survived the prune")
	}
	if _, err := p.v.Read(t.Context(), false); err != nil || p.ops.calls.Load() != before+1 {
		t.Fatalf("the read after a prune used the cache: %d calls", p.ops.calls.Load())
	}
}

func TestPruneSerialisesOnTheRemovalSlot(t *testing.T) {
	p := newPruneRig(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		once.Do(func() { close(entered) })
		<-release
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	done := make(chan error, 1)
	go func() {
		_, err := p.run(p.admin(true), PruneIn{Kind: "containers", Items: items("containers", 1)}, "prune 1 containers")
		done <- err
	}()
	<-entered
	// A second prune gets 409 at once, with the text the other holders use.
	_, err := p.run(p.admin(true), PruneIn{Kind: "containers", Items: items("containers", 2)}, "prune 2 containers")
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), deploy.RemovalBusy) {
		t.Fatalf("second prune: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := p.run(p.admin(true), PruneIn{Kind: "containers", Items: items("containers", 2)}, "prune 2 containers"); err != nil {
		t.Fatalf("after the first ended: %v", err)
	}
}

func TestPruneAuditsIntentAndPerItemOutcomes(t *testing.T) {
	p := newPruneRig(t)
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if a.Ref == hid(2) {
			return agentops.RemoveForeignResult{Outcome: agentops.OutcomeKept, Reason: "running now"}, nil
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	if _, err := p.run(p.admin(true), PruneIn{Kind: "containers", Items: items("containers", 3)}, "prune 3 containers"); err != nil {
		t.Fatal(err)
	}
	rows, err := p.st.R.Query(`SELECT action, phase, result, args_json FROM audit_log WHERE action LIKE 'docker.prune%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	var itemsRow string
	for rows.Next() {
		var a, ph, res, args string
		if err := rows.Scan(&a, &ph, &res, &args); err != nil {
			t.Fatal(err)
		}
		got = append(got, a+"/"+ph+"/"+res)
		if a == "docker.prune" && ph == "intent" && !strings.Contains(args, hid(1)) {
			t.Errorf("the intent row does not carry the exact list: %s", args)
		}
		if a == "docker.prune.items" && ph == "outcome" {
			itemsRow = args
		}
	}
	want := "docker.prune/intent/pending docker.prune.items/intent/pending docker.prune.items/outcome/ok docker.prune/outcome/ok"
	if strings.Join(got, " ") != want {
		t.Fatalf("audit rows %v", got)
	}
	if !strings.Contains(itemsRow, `"status":"kept"`) || !strings.Contains(itemsRow, "running now") {
		t.Fatalf("per-item outcomes: %s", itemsRow)
	}
}

// ---- the reviews of plan 0022 ----

func (p *pruneRig) auditRows(like string) []string {
	rows, err := p.st.R.Query(`SELECT action, phase, result FROM audit_log WHERE action LIKE ? ORDER BY id`, like)
	if err != nil {
		p.t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var a, ph, r string
		_ = rows.Scan(&a, &ph, &r)
		got = append(got, a+"/"+ph+"/"+r)
	}
	return got
}

// Sys 2: a closed connection after the confirmation does not stop the removal or lose the record.
func TestPruneSurvivesADisconnect(t *testing.T) {
	p := newPruneRig(t)
	req, cancelReq := context.WithCancel(t.Context())
	n := 0
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if n++; n == 1 {
			cancelReq() // the browser went away after the first item
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	in := PruneIn{Kind: "containers", Items: items("containers", 4)}
	out, err := p.v.prune(req, actions.Call{Actor: p.admin(true), RequestID: "r1"}, in)
	if err != nil || out.Removed != 4 || len(p.fo.removeCalls()) != 4 {
		t.Fatalf("%+v %v", out, err)
	}
	if got := p.auditRows("docker.prune.items"); strings.Join(got, " ") != "docker.prune.items/intent/pending docker.prune.items/outcome/ok" {
		t.Fatalf("audit %v", got)
	}
}

// A shutdown stops the loop between items and says so (not "time limit"); an unknown outcome makes
// the audit result an error.
func TestPruneShutdownStopsBetweenItems(t *testing.T) {
	p := newPruneRig(t)
	life, shutdown := context.WithCancel(context.Background())
	p.v.Life = life
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if a.Ref == hid(2) {
			shutdown()
			return agentops.RemoveForeignResult{}, context.Canceled // in flight: not known
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	out, err := p.v.prune(t.Context(), actions.Call{Actor: p.admin(true)}, PruneIn{Kind: "containers", Items: items("containers", 4)})
	if err != nil || out.Removed != 1 || out.Unknown != 1 || out.NotTried != 2 {
		t.Fatalf("%+v %v", out, err)
	}
	if r := out.Outcomes[2].Reason; r != "not tried (the server is shutting down)" {
		t.Fatalf("reason %q", r)
	}
	if got := p.auditRows("docker.prune.items"); got[len(got)-1] != "docker.prune.items/outcome/error" {
		t.Fatalf("audit %v", got)
	}
}

// Sys 3: before each image, a queued deploy ends the loop; a removed image's deploy rows are marked.
func TestPruneImagesStopWhenADeployStartsAndMarkRemovedImages(t *testing.T) {
	p := newPruneRig(t)
	p.service(7, "shop", "api")
	in := PruneIn{Kind: "images", Items: items("images", 3)}
	removedID := in.Items[0].Ref
	p.exec(`INSERT INTO deploys(service_id, number, kind, snapshot_json, status, actor_kind, actor_id, created_at, image_id) VALUES (7, 1, 'deploy', '{}', 'succeeded', 'user', '1', 'x', ?)`, removedID)
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if a.Ref == removedID { // a deploy starts while the first image goes
			p.exec(`INSERT INTO jobs(kind, lock_key, state, actor_kind, actor_id, actor_blob, enqueued_at, payload_json, run_after, timeout_s, created_at)
				VALUES ('deploy', 'service:7', 'queued', 'user', '1', 'x', 'now', '{}', 'now', 60, 'now')`)
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	out, err := p.v.prune(t.Context(), actions.Call{Actor: p.admin(true)}, in)
	if err != nil || out.Removed != 1 || out.NotTried != 2 || out.Stopped != "a deploy started: 1 removed, the rest is left" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(p.fo.removeCalls()) != 1 {
		t.Fatalf("the agent was asked %d times", len(p.fo.removeCalls()))
	}
	var marked int
	_ = p.st.R.QueryRow(`SELECT count(*) FROM deploys WHERE image_id = ? AND image_removed_at IS NOT NULL`, removedID).Scan(&marked)
	if marked != 1 {
		t.Fatal("the removed image's deploy row was not marked image_removed_at")
	}
}

// Sys 3: an image recorded as ServerDock's after the loop began (re-read per item) is kept.
func TestPruneImageRecordedMeanwhileIsKept(t *testing.T) {
	p := newPruneRig(t)
	in := PruneIn{Kind: "images", Items: items("images", 2)}
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		p.exec(`INSERT INTO managed_images(image_id, ref, first_seen) VALUES (?, 'x:1', 1)`, in.Items[1].Ref)
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	out, err := p.v.prune(t.Context(), actions.Call{Actor: p.admin(true)}, in)
	if err != nil || out.Removed != 1 || out.Kept != 1 || len(p.fo.removeCalls()) != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

// Sys 6: an agent that refuses the input touched nothing: not tried, with its reason, not unknown.
func TestPruneAgentInvalidIsNotTried(t *testing.T) {
	p := newPruneRig(t)
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		return agentops.RemoveForeignResult{}, &agent.OpError{Code: agent.CodeInvalid, Msg: "bad ref for containers"}
	}
	out, err := p.v.prune(t.Context(), actions.Call{Actor: p.admin(true)}, PruneIn{Kind: "containers", Items: items("containers", 2)})
	if err != nil || out.NotTried != 2 || out.Unknown != 0 || out.Outcomes[0].Reason != "bad ref for containers" || out.Stopped != "" {
		t.Fatalf("%+v %v", out, err)
	}
}

// Sys 4 and 5: a cut Docker list is said: the preview covers only what was listed.
func TestPreviewOfACutListSaysSo(t *testing.T) {
	g, fo := newFullRig(t)
	l := list(img("a", []string{"a:1"}, 10, 0, 1))
	l.Truncated, l.Total = true, 900
	fo.res = agentops.InventoryResult{Images: l}
	out, err := g.v.Preview(t.Context(), "images")
	if err != nil || !out.Truncated || out.Listed != 1 {
		t.Fatalf("%+v %v", out, err)
	}
	vl := list(vol("v1", "local", created, dockerapi.SDFacts{}))
	vl.Truncated = true
	fo.res = agentops.InventoryResult{Volumes: vl}
	if out, err = g.v.Preview(t.Context(), "volumes"); err != nil || !out.Truncated || out.Listed != 1 {
		t.Fatalf("%+v %v", out, err)
	}
}

// Sec 1: a container whose network entry has an empty id still uses the network, found by name.
func TestNetworkUsersAreFoundByNameToo(t *testing.T) {
	g, fo := newFullRig(t)
	c := ctr(1, "old", "exited", imgid("a"), dockerapi.SDFacts{}, nil, nil)
	c.Networks = []dockerapi.InvNet{{Name: "legacy", ID: ""}}
	fo.res = agentops.InventoryResult{
		Containers: list(c),
		Networks:   list(dockerapi.InvNetwork{ID: hid(30), Name: "legacy", Driver: "bridge", Created: created}),
	}
	out, err := g.v.Preview(t.Context(), "networks")
	if err != nil || len(out.Items) != 0 {
		t.Fatalf("a used network was offered: %+v %v", out, err)
	}
	inv, err := g.v.Read(t.Context(), false)
	if err != nil || !inv.Networks[0].UsedBy.Known || len(inv.Networks[0].UsedBy.Names) != 1 || inv.Networks[0].UsedBy.Names[0] != "old" {
		t.Fatalf("%+v %v", inv.Networks, err)
	}
}
