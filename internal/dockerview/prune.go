package dockerview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// docker.prune (plan 0022 D8, D9, ADR 0025): the one path that can remove a Docker object
// ServerDock did not create. A human admin reviewed a preview, ticked items, typed a
// confirmation and gave a fresh two-factor code. It is destructive risk with NO System
// reason (the system actor is denied), every token, MCP and webhook is denied by the
// registry, and the agent re-checks every item before it touches Docker.

const (
	// PruneTotalBound is the whole prune's bound; the rest are "not tried (time limit)".
	PruneTotalBound = 10 * time.Minute
)

// PruneItem is one ticked object, exactly as the preview gave it.
type PruneItem struct {
	Ref         string `json:"ref"`
	Fingerprint string `json:"fingerprint"`
}

// PruneIn is the input of docker.prune.
type PruneIn struct {
	Kind   string      `json:"kind" enum:"containers,images,volumes,networks,build_cache"`
	Items  []PruneItem `json:"items" doc:"1 to 200 items (volumes: 1 to 20), from docker.prune_preview"`
	Cutoff string      `json:"cutoff,omitempty" doc:"build_cache only: the preview's cutoff"`
	Server string      `json:"server,omitempty" doc:"an enrolled server; absent: this server"`
}

func isHexN(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func validVolumeName(s string) bool {
	if s == "" || len(s) > 128 || !isAlnumByte(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if c := s[i]; !isAlnumByte(c) && c != '_' && c != '.' && c != '-' {
			return false
		}
	}
	return true
}

func isAlnumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func validTime(s string) bool {
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

// Validate implements actions.Validator.
func (in PruneIn) Validate() error {
	if err := deploy.ValidServerName(in.Server); err != nil {
		return err
	}
	max := MaxPreviewItems
	switch in.Kind {
	case agentops.KindContainers, agentops.KindImages, agentops.KindNetworks, agentops.KindBuildCache:
	case agentops.KindVolumes:
		max = MaxPruneVolumes
	default:
		return errors.New("kind must be containers, images, volumes, networks or build_cache")
	}
	if len(in.Items) < 1 || len(in.Items) > max {
		return fmt.Errorf("give 1 to %d items", max)
	}
	if (in.Cutoff != "") != (in.Kind == agentops.KindBuildCache) {
		return errors.New("cutoff is for build_cache, and build_cache needs it")
	}
	if in.Kind == agentops.KindBuildCache {
		if len(in.Items) != 1 || in.Items[0].Ref != "build_cache" || !validTime(in.Cutoff) || in.Items[0].Fingerprint != in.Cutoff {
			return errors.New("build_cache takes one item {ref: build_cache, fingerprint: the cutoff}")
		}
		return nil
	}
	seen := map[string]bool{}
	for _, it := range in.Items {
		var okRef, okFp bool
		switch in.Kind {
		case agentops.KindContainers:
			okRef, okFp = isHexN(it.Ref, 64), validTime(it.Fingerprint)
		case agentops.KindNetworks:
			okRef, okFp = isHexN(it.Ref, 64), validTime(it.Fingerprint)
		case agentops.KindImages:
			okRef = strings.HasPrefix(it.Ref, "sha256:") && isHexN(strings.TrimPrefix(it.Ref, "sha256:"), 64)
			okFp = isHexN(it.Fingerprint, 64)
		case agentops.KindVolumes:
			okRef, okFp = validVolumeName(it.Ref), validTime(it.Fingerprint)
		}
		if !okRef || !okFp {
			return errors.New("an item has a bad ref or fingerprint: use the ones docker.prune_preview gave")
		}
		if seen[it.Ref] {
			return errors.New("an item is listed twice")
		}
		seen[it.Ref] = true
	}
	return nil
}

// pruneTarget is the typed confirmation. It is built from the items AS SENT: the admin
// confirms the number they ticked, and every one of them gets an outcome.
// pruneTarget is what the person types: it names the enrolled server it happens on.
func pruneTarget(in PruneIn) string {
	if in.Server != "" {
		on := in.Server
		in.Server = ""
		return pruneTarget(in) + " on " + on
	}
	n := len(in.Items)
	switch in.Kind {
	case agentops.KindBuildCache:
		return "prune build cache"
	case agentops.KindVolumes:
		if n == 1 {
			return in.Items[0].Ref
		}
		return fmt.Sprintf("delete %d volumes", n)
	}
	return fmt.Sprintf("prune %d %s", n, in.Kind)
}

// Statuses of one item.
const (
	StatusRemoved  = "removed"
	StatusGone     = "gone"
	StatusKept     = "kept"
	StatusNotTried = "not_tried"
	// StatusUnknown: the agent or Docker did not answer, so it is not known whether the item
	// was removed. Never reported as removed or kept.
	StatusUnknown = "unknown"
)

// PruneOutcome is what happened to one item, in input order.
type PruneOutcome struct {
	Ref    string `json:"ref"`
	Status string `json:"status" enum:"removed,gone,kept,not_tried,unknown"`
	Reason string `json:"reason,omitempty"`
}

// PruneOut is the output of docker.prune.
type PruneOut struct {
	Kind           string         `json:"kind"`
	Outcomes       []PruneOutcome `json:"outcomes"`
	Removed        int            `json:"removed" doc:"removed or already gone"`
	Kept           int            `json:"kept"`
	NotTried       int            `json:"not_tried"`
	Unknown        int            `json:"unknown,omitempty" doc:"items whose outcome is not known (the agent or Docker stopped answering)"`
	FreedEstimate  *int64         `json:"freed_estimate,omitempty" doc:"the previewed sizes of what was removed (an estimate)"`
	FreedWording   string         `json:"freed_wording,omitempty" enum:"about,up to,at least"`
	SpaceReclaimed *int64         `json:"space_reclaimed,omitempty" doc:"build cache only: the bytes Docker says it freed"`
	Stopped        string         `json:"stopped,omitempty" doc:"why the loop stopped before the end"`
	Summary        string         `json:"summary"`
}

var kindNouns = map[string][2]string{
	agentops.KindContainers: {"container", "containers"},
	agentops.KindImages:     {"image", "images"},
	agentops.KindVolumes:    {"volume", "volumes"},
	agentops.KindNetworks:   {"network", "networks"},
}

func plural(n int, kind string) string {
	w := kindNouns[kind]
	if n == 1 {
		return fmt.Sprintf("1 %s", w[0])
	}
	return fmt.Sprintf("%d %s", n, w[1])
}

// ourVolumeName: a volume name only ServerDock's own code creates.
func ourVolumeName(install, name string) bool {
	return agentops.OwnVolumeName(install, name)
}

// keptByDatabase: the control plane's own check, before the agent is called. It never adds
// an item; it can only keep one.
func (v *View) keptByDatabase(in PruneIn, it PruneItem, f Facts) bool {
	switch in.Kind {
	case agentops.KindImages:
		_, managed := f.Managed[it.Ref]
		return managed
	case agentops.KindVolumes:
		return len(f.Install) >= 8 && ourVolumeName(f.Install, it.Ref)
	}
	return false
}

// prune runs the removal. The caller (the registry) has checked the policy and the typed
// confirmation. From here the work no longer belongs to the HTTP request: a closed browser
// tab must not leave a half-done removal with nothing recorded, so the loop runs on the
// server's own lifetime context (View.Life), bounded by PruneTotalBound. A shutdown still
// stops it between items.
func (v *View) prune(ctx context.Context, call actions.Call, in PruneIn) (PruneOut, error) {
	out := PruneOut{Kind: in.Kind, Outcomes: []PruneOutcome{}}
	if v.Full == nil || v.HK == nil {
		return out, actions.Unavailable("the Docker page needs the local agent")
	}
	unlock, err := v.HK.LockRemovals(ctx, false)
	if err != nil {
		return out, err
	}
	defer unlock()
	// Whatever the outcome, the next read must show what Docker holds now.
	defer v.dropAfterPrune()

	var cutoff time.Time
	if in.Kind == agentops.KindBuildCache {
		cutoff, err = time.Parse(time.RFC3339Nano, in.Cutoff)
		if err != nil || cutoff.After(v.Now()) || v.Now().Sub(cutoff) > agentops.MaxCacheAge {
			return out, actions.InvalidInput("the cutoff must be in the past and no older than an hour: run the preview again")
		}
	}
	facts, err := loadFacts(ctx, v.DB, v.Install, v.Managed, v.server)
	if err != nil {
		return out, err
	}
	prev := v.lastPreview(in.Kind)

	life := v.Life
	if life == nil {
		life = context.Background()
	}
	// The server's lifetime, not the request's; the request's values (none the loop needs) are not carried.
	tctx, cancel := context.WithTimeout(life, PruneTotalBound)
	defer cancel()
	start := v.Now()
	var freed int64
	freedKnown := true
	stopped := ""
	notTried := func() (string, string) {
		if life.Err() != nil {
			return StatusNotTried, "not tried (the server is shutting down)"
		}
		return StatusNotTried, "not tried (time limit)"
	}
	for _, it := range in.Items {
		oc := PruneOutcome{Ref: it.Ref}
		switch {
		case stopped != "":
			oc.Status = StatusNotTried
		case tctx.Err() != nil || v.Now().Sub(start) > PruneTotalBound:
			oc.Status, oc.Reason = notTried()
		case v.keptByDatabase(in, it, facts):
			oc.Status, oc.Reason = StatusKept, "it is ServerDock's"
		default:
			v.removeOne(tctx, in, it, &oc, &out, &stopped)
		}
		switch oc.Status {
		case StatusRemoved, StatusGone:
			out.Removed++
			if oc.Status == StatusRemoved {
				if b, ok := prev.bytesOf(it); ok {
					freed += b
				} else {
					freedKnown = false
				}
			}
		case StatusKept:
			out.Kept++
		case StatusUnknown:
			out.Unknown++
		default:
			out.NotTried++
		}
		out.Outcomes = append(out.Outcomes, oc)
	}
	out.Stopped = stopped
	if in.Kind != agentops.KindBuildCache && out.Removed > 0 && prev.have {
		w := prev.wording
		if w == "" {
			w = "about"
		}
		if !freedKnown && w == "about" {
			w = "at least"
		}
		out.FreedEstimate, out.FreedWording = &freed, w
	}
	out.Summary = pruneSummary(in.Kind, out)
	v.auditItems(call, in, out)
	return out, nil
}

// keptForAdoption says why an item stays because of an adoption, "" when none keeps it. It is
// asked right before each removal: an adoption may have started since the list was read.
func (v *View) keptForAdoption(ctx context.Context, kind, ref string) string {
	var read func(context.Context, *store.Store) (map[string]bool, error)
	switch kind {
	case agentops.KindContainers:
		read = adoptingContainers
	case agentops.KindVolumes:
		read = adoptingVolumes
	default:
		return "" // the agent keeps an image or a network that any container uses
	}
	held, err := read(ctx, v.DB)
	switch {
	case err != nil:
		return "could not check whether an adoption needs it"
	case held[ref]:
		return "an adoption keeps it until it is given back or closed"
	}
	return ""
}

// removeOne asks the agent for one item and fills oc. Images are guarded here too: a deploy
// that started, or an image the database now names as ServerDock's, ends the loop or keeps it.
func (v *View) removeOne(ctx context.Context, in PruneIn, it PruneItem, oc *PruneOutcome, out *PruneOut, stopped *string) {
	if in.Kind == agentops.KindImages {
		if n, err := v.HK.Busy(ctx); err != nil || n > 0 {
			why := fmt.Sprintf("a deploy started: %d removed, the rest is left", out.Removed)
			if err != nil {
				why = fmt.Sprintf("could not check for a running deploy: %d removed, the rest is left", out.Removed)
			}
			oc.Status, oc.Reason, *stopped = StatusNotTried, "not tried", why
			return
		}
		// Read again: the image may have been recorded as ServerDock's since the loop began.
		if m, err := v.Managed(ctx); err != nil || func() bool { _, ok := m[it.Ref]; return ok }() {
			oc.Status, oc.Reason = StatusKept, "it is ServerDock's"
			if err != nil {
				oc.Reason = "could not check whether it is ServerDock's"
			}
			return
		}
	}
	if why := v.keptForAdoption(ctx, in.Kind, it.Ref); why != "" {
		oc.Status, oc.Reason = StatusKept, why
		return
	}
	res, rerr := v.Full.RemoveForeign(ctx, agentops.RemoveForeignArgs{Kind: in.Kind, Ref: it.Ref, Fingerprint: it.Fingerprint,
		InstanceID: v.Install, Cutoff: in.Cutoff})
	var oe *agent.OpError
	switch {
	case errors.As(rerr, &oe) && (oe.Code == agent.CodeInvalid || oe.Code == agent.CodeConflict):
		// The agent refused before it touched anything (the input, or what its root now
		// allows): nothing happened to this item.
		oc.Status, oc.Reason = StatusNotTried, agent.CleanText(oe.Msg, 200)
	case rerr != nil:
		// Not about the item (the agent, Docker or the network): the outcome is unknown.
		oc.Status, oc.Reason = StatusUnknown, "the agent did not answer, so it is not known whether this one was removed"
		if ctx.Err() == nil {
			*stopped = fmt.Sprintf("Stopped: %d removed before it; the rest were not tried.", out.Removed)
		}
	case res.Outcome == agentops.OutcomeStopped:
		oc.Status, oc.Reason = StatusUnknown, res.Reason
		*stopped = fmt.Sprintf("Stopped: %d removed before it; the rest were not tried.", out.Removed)
	case res.Outcome == agentops.OutcomeKept:
		oc.Status, oc.Reason = StatusKept, res.Reason
	case res.Outcome == agentops.OutcomeGone:
		oc.Status = StatusGone
	default:
		oc.Status = StatusRemoved
		if in.Kind == agentops.KindBuildCache {
			b := res.Reclaimed
			out.SpaceReclaimed = &b
		}
	}
	// Only this server's images have records to mark.
	if v.server == "" && in.Kind == agentops.KindImages && (oc.Status == StatusRemoved || oc.Status == StatusGone) {
		// Record it as cleanup does, so a rollback to a deploy of this image shows it is gone.
		if err := v.HK.MarkRemoved(ctx, it.Ref); err != nil {
			v.logf("docker.prune: an image was removed but the removal could not be recorded", "err", err.Error())
		}
	}
}

func pruneSummary(kind string, o PruneOut) string {
	var parts []string
	if kind == agentops.KindBuildCache {
		switch {
		case o.Removed > 0 && o.SpaceReclaimed != nil:
			parts = append(parts, fmt.Sprintf("Done: Docker's build cache pruned, %s freed (Docker's figure).", byteText(*o.SpaceReclaimed)))
		case o.Removed > 0:
			parts = append(parts, "Done: Docker's build cache pruned.")
		default:
			parts = append(parts, "Nothing was removed.")
		}
	} else if o.Removed > 0 {
		s := "Done: " + plural(o.Removed, kind) + " removed"
		if o.FreedEstimate != nil {
			s += fmt.Sprintf(" (%s %s)", o.FreedWording, byteText(*o.FreedEstimate))
		}
		parts = append(parts, s+".")
	} else if o.Stopped == "" && o.Unknown == 0 {
		parts = append(parts, "Nothing was removed.")
	}
	if o.Kept > 0 {
		reasons := map[string]bool{}
		var only string
		for _, c := range o.Outcomes {
			if c.Status == StatusKept {
				reasons[c.Reason] = true
				only = c.Reason
			}
		}
		if len(reasons) == 1 {
			parts = append(parts, fmt.Sprintf("%d kept: %s.", o.Kept, only))
		} else {
			parts = append(parts, fmt.Sprintf("%d kept, for different reasons (see the list).", o.Kept))
		}
	}
	if o.Unknown > 0 {
		parts = append(parts, fmt.Sprintf("%d with an unknown outcome: use Refresh to check.", o.Unknown))
	}
	if o.Stopped != "" {
		parts = append(parts, o.Stopped)
	} else if o.NotTried > 0 {
		reasons := map[string]bool{}
		var only string
		for _, c := range o.Outcomes {
			if c.Status == StatusNotTried {
				reasons[c.Reason] = true
				only = c.Reason
			}
		}
		switch {
		case len(reasons) > 1:
			parts = append(parts, fmt.Sprintf("%d not tried, for different reasons (see the list).", o.NotTried))
		case only == "not tried (time limit)":
			parts = append(parts, fmt.Sprintf("%d not tried (time limit).", o.NotTried))
		default:
			parts = append(parts, fmt.Sprintf("%d not tried: %s.", o.NotTried, only))
		}
	}
	return strings.Join(parts, " ")
}

func byteText(b int64) string {
	return sizeText(b)
}

// previewMemo is what the last preview of a kind said about sizes.
type previewMemo struct {
	have    bool
	wording string
	items   map[string]PreviewItem
}

func (p previewMemo) bytesOf(it PruneItem) (int64, bool) {
	x, ok := p.items[it.Ref]
	if !ok || x.Fingerprint != it.Fingerprint || x.Bytes == nil {
		return 0, false
	}
	return *x.Bytes, true
}

func (v *View) lastPreview(kind string) previewMemo {
	c := &v.prev.cells[kindIndex(kind)]
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.have {
		return previewMemo{}
	}
	m := previewMemo{have: true, wording: c.val.BytesWording, items: map[string]PreviewItem{}}
	for _, it := range c.val.Items {
		m.items[it.Ref] = it
	}
	return m
}

// dropAfterPrune drops the inventory (and its timer), the previews, the volume sizes and the
// disk-use answer: the page's reload after a prune always reads fresh.
// DropAfterRemoval is the hook of every other removal (cleanup.run, services.remove_versions).
func (v *View) DropAfterRemoval() {
	v.dropAfterPrune()
	v.mu.Lock()
	other := v.other
	v.mu.Unlock()
	if other != nil {
		other.dropAfterPrune()
	}
}

func (v *View) dropAfterPrune() {
	v.Invalidate()
	v.invalidatePreviews()
	if v.HK != nil {
		v.HK.Disk.Invalidate()
		if v.server != "" {
			v.HK.DropServerDisk(v.server)
		}
	}
}

// auditItems records the per-item outcomes as one more intent and outcome pair, next to the
// registry's own rows (which carry the input, intent first, and the result). The registry
// does not give an action its intent row's id, so the pair is linked by the request id. It is
// written on a context that a closed connection or a shutdown cannot cancel; a failure is
// logged, never silent. The result is not ok when an outcome is unknown or the loop stopped.
func (v *View) auditItems(call actions.Call, in PruneIn, out PruneOut) {
	if v.Audit == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body, err := json.Marshal(struct {
		Kind     string         `json:"kind"`
		Server   string         `json:"server,omitempty"`
		Outcomes []PruneOutcome `json:"outcomes"`
		Stopped  string         `json:"stopped,omitempty"`
	}{in.Kind, v.server, out.Outcomes, out.Stopped})
	if err != nil {
		v.logf("docker.prune: the per-item audit rows could not be built", "err", err.Error())
		return
	}
	e := audit.Entry{ActorKind: string(call.Actor.Kind()), ActorID: call.Actor.ID(), Action: "docker.prune.items", Target: pruneTarget(in),
		Risk: "destructive", Phase: audit.PhaseIntent, Result: audit.ResultPending, ArgsJSON: string(body), RequestID: call.RequestID}
	id, err := v.Audit.Append(ctx, e)
	if err != nil {
		v.logf("docker.prune: the per-item audit row could not be written", "err", err.Error())
		return
	}
	e.Phase, e.IntentID, e.Result = audit.PhaseOutcome, id, audit.ResultOK
	if out.Unknown > 0 || out.Stopped != "" {
		e.Result = audit.ResultError
	}
	if _, err := v.Audit.Append(ctx, e); err != nil {
		v.logf("docker.prune: the per-item audit outcome could not be written", "err", err.Error())
	}
}

func (v *View) logf(msg string, args ...any) {
	if v.Log != nil {
		v.Log.Warn(msg, args...)
	}
}

// RegisterPrune registers docker.prune.
func RegisterPrune(r *actions.Registry, v *View) {
	actions.Register(r, actions.Def[PruneIn, PruneOut]{
		Name: "docker.prune", Summary: "Remove Docker objects ServerDock did not create, from a docker.prune_preview: stopped containers, unused images, unused volumes (at most 20, data is deleted for good), unused networks, or Docker's build cache. Each item is re-checked by the agent against the preview's fingerprint and removed only if it is still unused and still not ServerDock's; nothing is forced and a container's anonymous volumes are kept. One removal runs at a time (409 otherwise). Needs a signed-in admin with fresh two-factor confirmation and Confirm equal to 'prune <N> <kind>', 'prune build cache', the volume's name (one volume) or 'delete <N> volumes', each followed by ' on <server>' for an enrolled server; API tokens, MCP and webhooks are always denied, and it never runs unattended.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin,
		Target: pruneTarget,
		AuditExtra: func(in PruneIn) map[string]any {
			return map[string]any{"kind": in.Kind, "count": len(in.Items), "server": in.Server}
		},
		Execute: func(ctx context.Context, call actions.Call, in PruneIn) (PruneOut, error) {
			on, err := v.On(ctx, in.Server)
			if err != nil {
				return PruneOut{Kind: in.Kind, Outcomes: []PruneOutcome{}}, err
			}
			return on.prune(ctx, call, in)
		},
	})
}
