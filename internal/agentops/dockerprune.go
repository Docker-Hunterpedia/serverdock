package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// Plan 0022 D8 and D9: the volume sizes, the prune preview reads and (dockerremove.go) the
// removal. Facts only: the rules (what may be offered) are the control plane's, and the
// removal re-checks them itself.

// Kinds of the prune.
const (
	KindContainers = "containers"
	KindImages     = "images"
	KindVolumes    = "volumes"
	KindNetworks   = "networks"
	KindBuildCache = "build_cache"
)

// MaxUserRefs bounds the refs of one per-item user read (the preview's 200-item cap).
const MaxUserRefs = 200

// VolumeSizesResult is the docker_volume_sizes result: pairs only.
type VolumeSizesResult struct {
	Volumes   []dockerapi.VolumeSize `json:"volumes"`
	Truncated bool                   `json:"truncated,omitempty"`
}

// PreviewArgs asks for one read behind a preview. What is "containers" (the stopped ones
// with their sizes), "build_cache" (the records not in use and last used before Cutoff) or
// "users" (the containers that use each of Refs, for Kind images, volumes or networks).
type PreviewArgs struct {
	What   string   `json:"what"`
	Kind   string   `json:"kind,omitempty"`
	Cutoff string   `json:"cutoff,omitempty"`
	Refs   []string `json:"refs,omitempty"`
}

// BuildCacheSummary is the build cache the prune would remove: the same predicate the
// prune's until filter applies, shared and internal records included.
type BuildCacheSummary struct {
	Entries int    `json:"entries"`
	Bytes   int64  `json:"bytes"`
	Oldest  string `json:"oldest,omitempty"`
	Newest  string `json:"newest,omitempty"`
}

// RefUsers is who uses one object.
type RefUsers struct {
	Ref   string   `json:"ref"`
	Count int      `json:"count"`
	Names []string `json:"names"`
}

// PreviewResult is the docker_prune_preview result; one of its parts is set.
type PreviewResult struct {
	Containers *dockerapi.InvList[dockerapi.InvContainer] `json:"containers,omitempty"`
	Cache      *BuildCacheSummary                         `json:"cache,omitempty"`
	Users      []RefUsers                                 `json:"users,omitempty"`
}

func (h *handlers) dockerVolumeSizes(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a Empty
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	v, trunc, err := h.Docker.VolumeSizes(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpDockerVolumeSizes, err)
	}
	return VolumeSizesResult{Volumes: v, Truncated: trunc}, nil
}

func validRefForKind(kind, ref string) bool {
	switch kind {
	case KindContainers, KindNetworks:
		return isHex(ref, 64)
	case KindImages:
		return okImageID(ref)
	case KindVolumes:
		return ref != "" && len(ref) <= 128 && !strings.ContainsAny(ref, "/\x00\n\r")
	}
	return false
}

func (h *handlers) dockerPrunePreview(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a PreviewArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	switch a.What {
	case "containers":
		l, err := h.Docker.ContainerListStopped(ctx)
		if err != nil {
			return nil, h.fail(ctx, agent.OpDockerPrunePreview, err)
		}
		return PreviewResult{Containers: &l}, nil
	case "build_cache":
		cutoff, err := time.Parse(time.RFC3339Nano, a.Cutoff)
		if err != nil {
			return nil, opErr(agent.CodeInvalid, "cutoff must be an RFC 3339 time")
		}
		recs, err := h.Docker.BuildCacheRecords(ctx)
		if err != nil {
			return nil, h.fail(ctx, agent.OpDockerPrunePreview, err)
		}
		return PreviewResult{Cache: summarizeCache(recs, cutoff)}, nil
	case "users":
		if len(a.Refs) == 0 || len(a.Refs) > MaxUserRefs {
			return nil, opErr(agent.CodeInvalid, "1 to %d refs", MaxUserRefs)
		}
		filter := map[string]string{KindImages: "ancestor", KindVolumes: "volume", KindNetworks: "network"}[a.Kind]
		if filter == "" {
			return nil, opErr(agent.CodeInvalid, "kind must be images, volumes or networks")
		}
		var out []RefUsers
		for _, ref := range a.Refs {
			if !validRefForKind(a.Kind, ref) {
				return nil, opErr(agent.CodeInvalid, "bad ref")
			}
			users, err := h.Docker.ContainersUsing(ctx, filter, ref)
			if err != nil {
				return nil, h.fail(ctx, agent.OpDockerPrunePreview, err)
			}
			ru := RefUsers{Ref: ref, Names: []string{}}
			for _, u := range users {
				if a.Kind == KindImages && u.ImageID != ref { // `ancestor` also matches descendants
					continue
				}
				ru.Count++
				if len(ru.Names) < 5 {
					ru.Names = append(ru.Names, u.Name)
				}
			}
			out = append(out, ru)
		}
		return PreviewResult{Users: out}, nil
	}
	return nil, opErr(agent.CodeInvalid, "what must be containers, build_cache or users")
}

// summarizeCache applies the prune's predicate (dockerapi.BuildRecord.Selected).
func summarizeCache(recs []dockerapi.BuildRecord, cutoff time.Time) *BuildCacheSummary {
	s := &BuildCacheSummary{}
	var oldest, newest time.Time
	for _, r := range recs {
		if !r.Selected(cutoff) {
			continue
		}
		s.Entries++
		s.Bytes += r.Size
		t := r.LastUsedAt
		if t.IsZero() {
			t = r.CreatedAt
		}
		if oldest.IsZero() || t.Before(oldest) {
			oldest = t
		}
		if t.After(newest) {
			newest = t
		}
	}
	if s.Entries > 0 {
		s.Oldest, s.Newest = oldest.UTC().Format(time.RFC3339), newest.UTC().Format(time.RFC3339)
	}
	return s
}

// ---- the control plane's side ----

// VolumeSizes reads the volume sizes (one /system/df?type=volume on the agent).
func (c *Client) VolumeSizes(ctx context.Context) (VolumeSizesResult, error) {
	var r VolumeSizesResult
	if err := c.call(ctx, agent.OpDockerVolumeSizes, Empty{}, &r, nil); err != nil {
		return VolumeSizesResult{}, err
	}
	if len(r.Volumes) > dockerapi.InvMaxVolumeSizes {
		return VolumeSizesResult{}, bad(agent.OpDockerVolumeSizes, "too many volumes")
	}
	for _, v := range r.Volumes {
		if v.Name == "" || len(v.Name) > 128 || v.Size < 0 || (!v.SizeKnown && v.Size != 0) {
			return VolumeSizesResult{}, bad(agent.OpDockerVolumeSizes, "volume entry")
		}
	}
	return r, nil
}

// PreviewStopped reads the stopped containers with their sizes.
func (c *Client) PreviewStopped(ctx context.Context) (dockerapi.InvList[dockerapi.InvContainer], error) {
	r, err := c.preview(ctx, PreviewArgs{What: "containers"})
	if err != nil {
		return dockerapi.InvList[dockerapi.InvContainer]{}, err
	}
	if r.Containers == nil {
		return dockerapi.InvList[dockerapi.InvContainer]{}, bad(agent.OpDockerPrunePreview, "no containers part")
	}
	inv := InventoryResult{Containers: *r.Containers}
	if err := checkInventory(&inv); err != nil {
		return dockerapi.InvList[dockerapi.InvContainer]{}, err
	}
	return inv.Containers, nil
}

// PreviewBuildCache reads what the prune of the build cache would remove for cutoff.
func (c *Client) PreviewBuildCache(ctx context.Context, cutoff time.Time) (BuildCacheSummary, error) {
	r, err := c.preview(ctx, PreviewArgs{What: "build_cache", Cutoff: cutoff.UTC().Format(time.RFC3339Nano)})
	if err != nil {
		return BuildCacheSummary{}, err
	}
	if r.Cache == nil || r.Cache.Entries < 0 || r.Cache.Bytes < 0 {
		return BuildCacheSummary{}, bad(agent.OpDockerPrunePreview, "cache summary")
	}
	return *r.Cache, nil
}

// PreviewUsers reads, for each ref, the containers that use it (filtered per-item reads,
// for when the container list was cut). kind is images, volumes or networks.
func (c *Client) PreviewUsers(ctx context.Context, kind string, refs []string) ([]RefUsers, error) {
	if len(refs) == 0 || len(refs) > MaxUserRefs {
		return nil, errors.New("agentops: 1 to 200 refs")
	}
	r, err := c.preview(ctx, PreviewArgs{What: "users", Kind: kind, Refs: refs})
	if err != nil {
		return nil, err
	}
	if len(r.Users) != len(refs) {
		return nil, bad(agent.OpDockerPrunePreview, "users part")
	}
	for i, u := range r.Users {
		if u.Ref != refs[i] || u.Count < 0 || len(u.Names) > 5 {
			return nil, bad(agent.OpDockerPrunePreview, "users entry")
		}
		for j, n := range u.Names {
			r.Users[i].Names[j] = agent.CleanText(n, 128)
		}
	}
	return r.Users, nil
}

func (c *Client) preview(ctx context.Context, a PreviewArgs) (PreviewResult, error) {
	var r PreviewResult
	err := c.call(ctx, agent.OpDockerPrunePreview, a, &r, nil)
	return r, err
}
