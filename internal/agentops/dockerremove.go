package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0022 D9: docker_remove_foreign removes ONE object ServerDock did not create. The
// control plane is not trusted here: the agent is the last line before an irreversible call,
// so it reads the object's CURRENT state in this op and re-checks every rule. Nothing is
// forced; a container's anonymous volumes are kept.

// Outcomes of one removal.
const (
	OutcomeRemoved = "removed"
	OutcomeGone    = "gone"    // already missing: counted as done
	OutcomeKept    = "kept"    // not removed, with a reason
	OutcomeStopped = "stopped" // an error that is not about the item (Docker unreachable): the loop stops
)

// MaxCacheAge is how old a build cache preview may be.
const MaxCacheAge = time.Hour

// RemoveForeignArgs names one object. Cutoff is for the build cache only.
type RemoveForeignArgs struct {
	Kind        string `json:"kind"`
	Ref         string `json:"ref"`
	Fingerprint string `json:"fingerprint"`
	InstanceID  string `json:"instance_id"`
	Cutoff      string `json:"cutoff,omitempty"`
}

// RemoveForeignResult is what happened to the object.
type RemoveForeignResult struct {
	Outcome   string `json:"outcome" enum:"removed,gone,kept,stopped"`
	Reason    string `json:"reason,omitempty"`
	Reclaimed int64  `json:"reclaimed,omitempty" doc:"build cache: Docker's SpaceReclaimed"`
}

func (r *RemoveForeignResult) kept(format string, a ...any) *RemoveForeignResult {
	r.Outcome, r.Reason = OutcomeKept, fmt.Sprintf(format, a...)
	return r
}

// refusal maps an error of one Docker call: an API error is Docker refusing this object
// (kept), a missing object is done (gone); anything else is not about the object.
func refusal(err error, prefix string) *RemoveForeignResult {
	var ae *dockerapi.APIError
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return &RemoveForeignResult{Outcome: OutcomeGone}
	case errors.As(err, &ae):
		// Docker's own message can hold a path or a name: only fixed words are passed on.
		why := "Docker refused it"
		switch ae.Status {
		case http.StatusConflict:
			why = "Docker refused: it is in use or conflicts with something"
		case http.StatusForbidden:
			why = "Docker refused: not allowed"
		case http.StatusInternalServerError:
			why = "Docker refused: it failed to remove it"
		}
		return &RemoveForeignResult{Outcome: OutcomeKept, Reason: prefix + why}
	}
	return &RemoveForeignResult{Outcome: OutcomeStopped, Reason: prefix + "Docker did not answer, so it is not known whether it was removed"}
}

func namesText(users []dockerapi.ContainerUser) string {
	var n []string
	for _, u := range users {
		if len(n) < 3 {
			n = append(n, u.Name)
		}
	}
	s := strings.Join(n, ", ")
	if len(users) > 3 {
		s += fmt.Sprintf(" and %d more", len(users)-3)
	}
	return s
}

func (h *handlers) dockerRemoveForeign(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a RemoveForeignArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if a.InstanceID != h.Instance {
		return nil, opErr(agent.CodeInvalid, "instance_id is not this install's")
	}
	if a.Kind != KindBuildCache && !validRefForKind(a.Kind, a.Ref) {
		return nil, opErr(agent.CodeInvalid, "bad ref for %s", a.Kind)
	}
	switch a.Kind {
	case KindContainers:
		return h.removeContainer(ctx, a), nil
	case KindImages:
		return h.removeImage(ctx, a), nil
	case KindVolumes:
		return h.removeVolume(ctx, a), nil
	case KindNetworks:
		return h.removeNetwork(ctx, a), nil
	case KindBuildCache:
		return h.removeBuildCache(ctx, a)
	}
	return nil, opErr(agent.CodeInvalid, "bad kind")
}

// sameSecond compares a creation time to a fingerprint at one-second resolution (the
// container list has seconds; the inspect has nanoseconds).
func sameSecond(current, fingerprint string) bool {
	c, err1 := time.Parse(time.RFC3339Nano, current)
	f, err2 := time.Parse(time.RFC3339Nano, fingerprint)
	return err1 == nil && err2 == nil && c.Unix() == f.Unix()
}

func (h *handlers) removeContainer(ctx context.Context, a RemoveForeignArgs) *RemoveForeignResult {
	r := &RemoveForeignResult{}
	f, err := h.Docker.ContainerFacts(ctx, a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	switch {
	case f.SDAny:
		return r.kept("it is ServerDock's")
	case !sameSecond(f.Created, a.Fingerprint):
		return r.kept("changed since the preview")
	case f.State != "exited" && f.State != "created" && f.State != "dead":
		return r.kept("running now")
	}
	// v=0, force=0: the anonymous volumes stay, and a container that started is refused.
	if err := h.Docker.ContainerRemoveKeep(ctx, a.Ref); err != nil {
		if errors.Is(err, dockerapi.ErrConflict) {
			return r.kept("running now")
		}
		return refusal(err, "")
	}
	r.Outcome = OutcomeRemoved
	return r
}

func buildKitTag() string {
	t, _, _ := strings.Cut(build.BuildKitImage, "@")
	return t
}

func (h *handlers) removeImage(ctx context.Context, a RemoveForeignArgs) *RemoveForeignResult {
	r := &RemoveForeignResult{}
	f, err := h.Docker.ImageFacts(ctx, a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	ours := f.SDAny
	for _, t := range f.Tags {
		if strings.HasPrefix(t, dockerapi.InvalidHostPrefix) || t == buildKitTag() {
			ours = true
		}
	}
	// An enrolled server has no managed_images rows: its agent's own list says it (plan 0046).
	if ours || h.Remote && h.isOwnImage(a.Ref, f.Tags) {
		return r.kept("it is ServerDock's")
	}
	// No container in any state uses it. `ancestor` also matches descendants, so ImageID is compared.
	users, err := h.Docker.ContainersUsing(ctx, "ancestor", a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	var using []dockerapi.ContainerUser
	for _, u := range users {
		if u.ImageID == a.Ref {
			using = append(using, u)
		}
	}
	if len(using) > 0 {
		return r.kept("in use now (%s)", namesText(using))
	}
	// The hash comes first, before any untag: a tag added, or one removed and another added,
	// and not one tag is removed.
	if dockerapi.TagsHash(f.Tags) != a.Fingerprint {
		return r.kept("its tags changed since the preview")
	}
	for _, tag := range f.Tags {
		if !dockerapi.UsableTag(tag) {
			return r.kept("not offered: unusual tag")
		}
	}
	if len(f.Tags) == 0 {
		if err := h.Docker.ImageRemove(ctx, a.Ref); err != nil {
			return refusal(err, "")
		}
		r.Outcome = OutcomeRemoved
		return r
	}
	// Tag by tag, in sorted order, never forced; removing the last tag removes the image.
	for i, tag := range f.Tags {
		// The tag must still name THIS image: one moved to another image since the inspect
		// is not untagged.
		id, err := h.Docker.ImageIDOfTag(ctx, tag)
		if err == nil && id != a.Ref {
			res := r.kept("its tags changed since the preview")
			if i > 0 {
				res.Reason = fmt.Sprintf("%d of %d tags removed, then a tag changed; the tags already removed are not put back", i, len(f.Tags))
			}
			return res
		}
		if err == nil {
			err = h.Docker.ImageUntag(ctx, tag)
		}
		if err == nil || errors.Is(err, dockerapi.ErrNotFound) {
			continue
		}
		prefix := ""
		if i > 0 {
			prefix = fmt.Sprintf("%d of %d tags removed, then ", i, len(f.Tags))
		}
		res := refusal(err, prefix)
		if res.Outcome == OutcomeStopped && i > 0 {
			res.Reason = fmt.Sprintf("%d of %d tags were removed before Docker stopped answering; they are not put back", i, len(f.Tags))
		} else if res.Outcome == OutcomeKept && i > 0 {
			res.Reason += "; the tags already removed are not put back"
		}
		return res
	}
	r.Outcome = OutcomeRemoved
	return r
}

func (h *handlers) removeVolume(ctx context.Context, a RemoveForeignArgs) *RemoveForeignResult {
	r := &RemoveForeignResult{}
	f, err := h.Docker.VolumeFacts(ctx, a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	switch {
	case f.Driver != "local":
		return r.kept("not offered: driver %s", f.Driver)
	case f.Created == "":
		return r.kept("not offered: no creation time")
	case f.SDAny, build.IsCacheVolume(a.Ref, h.Instance), strings.HasPrefix(a.Ref, "sd-"+h.Instance[:8]+"-s"):
		return r.kept("it is ServerDock's")
	}
	if fp, ok := dockerapi.NormTime(a.Fingerprint); !ok || fp != f.Created {
		return r.kept("changed since the preview")
	}
	users, err := h.Docker.ContainersUsing(ctx, "volume", a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	if len(users) > 0 {
		return r.kept("in use now (%s)", namesText(users))
	}
	// Never forced. A timeout leaves the outcome unknown: look again.
	if err := h.Docker.VolumeRemove(ctx, a.Ref); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			// The request's own time ran out: look again under a fresh, short bound.
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_, ierr := h.Docker.VolumeFacts(rctx, a.Ref)
			switch {
			case errors.Is(ierr, dockerapi.ErrNotFound):
				r.Outcome = OutcomeRemoved
				return r
			case ierr == nil:
				return &RemoveForeignResult{Outcome: OutcomeStopped, Reason: "the removal timed out and the volume is still there"}
			}
			return &RemoveForeignResult{Outcome: OutcomeStopped, Reason: "the removal timed out and it is not known whether the volume is gone"}
		}
		return refusal(err, "")
	}
	r.Outcome = OutcomeRemoved
	return r
}

func (h *handlers) removeNetwork(ctx context.Context, a RemoveForeignArgs) *RemoveForeignResult {
	r := &RemoveForeignResult{}
	f, err := h.Docker.NetworkInspectAny(ctx, a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	if _, ours := policy.ParseProjectNetworkName(h.Instance, f.Name); f.SDAny || ours || f.Name == policy.AppNetworkName(h.Instance) {
		return r.kept("it is ServerDock's")
	}
	switch f.Name {
	case "bridge", "host", "none", "ingress", "docker_gwbridge":
		return r.kept("it is Docker's own")
	}
	if f.Scope == "swarm" {
		return r.kept("it is Docker's own")
	}
	if fp, ok := dockerapi.NormTime(a.Fingerprint); !ok || fp != f.Created {
		return r.kept("changed since the preview")
	}
	// A network that only stopped containers use can be removed by Docker, and those
	// containers then cannot start: check every state.
	// By id, and by name too: a container entry with an empty network id is found by name.
	users, err := h.Docker.ContainersUsing(ctx, "network", a.Ref)
	if err != nil {
		return refusal(err, "")
	}
	byName, err := h.Docker.ContainersUsing(ctx, "network", f.Name)
	if err != nil {
		return refusal(err, "")
	}
	users = append(users, byName...)
	if len(users) > 0 {
		return r.kept("in use now (%s)", namesText(users))
	}
	if err := h.Docker.NetworkRemoveForeign(ctx, a.Ref); err != nil {
		if errors.Is(err, dockerapi.ErrConflict) {
			return r.kept("in use now")
		}
		return refusal(err, "")
	}
	r.Outcome = OutcomeRemoved
	return r
}

func (h *handlers) removeBuildCache(ctx context.Context, a RemoveForeignArgs) (any, error) {
	r := &RemoveForeignResult{}
	cutoff, err := time.Parse(time.RFC3339Nano, a.Cutoff)
	if err != nil {
		return nil, opErr(agent.CodeInvalid, "cutoff must be an RFC 3339 time")
	}
	now := time.Now()
	if cutoff.After(now) {
		return nil, opErr(agent.CodeInvalid, "the cutoff is in the future")
	}
	if now.Sub(cutoff) > MaxCacheAge {
		return r.kept("the preview is over an hour old: run it again"), nil
	}
	// all=true with only an until filter: records last used before the preview was read,
	// shared and internal ones included, exactly the set the preview counted.
	res, err := h.Docker.BuildCachePruneUntil(ctx, now.Sub(cutoff))
	if err != nil {
		return refusal(err, ""), nil
	}
	r.Outcome, r.Reclaimed = OutcomeRemoved, res.SpaceReclaimed
	return r, nil
}

// ---- the control plane's side ----

// RemoveForeign removes one object by the agent's re-checked rules.
func (c *Client) RemoveForeign(ctx context.Context, a RemoveForeignArgs) (RemoveForeignResult, error) {
	var r RemoveForeignResult
	if err := c.call(ctx, agent.OpDockerRemove, a, &r, nil); err != nil {
		return RemoveForeignResult{}, err
	}
	switch r.Outcome {
	case OutcomeRemoved, OutcomeGone, OutcomeKept, OutcomeStopped:
	default:
		return RemoveForeignResult{}, bad(agent.OpDockerRemove, "outcome")
	}
	if r.Reclaimed < 0 {
		return RemoveForeignResult{}, bad(agent.OpDockerRemove, "negative number")
	}
	r.Reason = agent.CleanText(r.Reason, 300)
	return r, nil
}
