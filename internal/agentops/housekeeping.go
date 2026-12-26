package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// Plan 0011 (M8): the local-only ops of disk cleanup (image_list, image_remove) and of
// the "update available" digest check (image_distribution). The build_cache op is gone
// (plan 0019 D3a).

// Caps of the image list result.
const (
	MaxImageList    = 2000
	maxTagsPerImage = 8
)

// ImageEntry is one local image.
type ImageEntry struct {
	ID       string   `json:"id"`
	RepoTags []string `json:"repo_tags"`
	Size     int64    `json:"size"`
	Created  int64    `json:"created"`
}

// ImageListResult is the image_list result.
type ImageListResult struct {
	Images []ImageEntry `json:"images"`
	// Truncated: a cap (Docker client or this handler) cut the list, so an image that is
	// not in it may still be on disk.
	Truncated bool `json:"truncated,omitempty"`
}

// ImageRemoveArgs names an image by id (sha256:<64 hex>).
type ImageRemoveArgs struct {
	ImageID string `json:"image_id"`
}

// DiskUsageResult is the disk_usage result: /system/df as aggregates (plan 0019 D8).
type DiskUsageResult = dockerapi.DiskUsage

// DistributionArgs asks the registry for the digest of Ref. Auth is an optional
// X-Registry-Auth value: a secret, sent on this one request and never returned.
type DistributionArgs struct {
	Ref  string `json:"ref"`
	Auth string `json:"auth,omitempty"`
}

// DistributionResult is the image_distribution result.
type DistributionResult struct {
	Digest string `json:"digest"`
}

func (h *handlers) imageList(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a Empty
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	imgs, truncated, err := h.Docker.ImageList(ctx)
	if err != nil {
		return nil, h.fail(ctx, agent.OpImageList, err)
	}
	out := ImageListResult{Images: make([]ImageEntry, 0, min(len(imgs), MaxImageList)), Truncated: truncated}
	for _, i := range imgs {
		if len(out.Images) == MaxImageList {
			out.Truncated = true
			break
		}
		out.Images = append(out.Images, ImageEntry{ID: i.ID, RepoTags: capped(i.RepoTags, maxTagsPerImage), Size: i.Size, Created: i.Created})
	}
	return out, nil
}

func (h *handlers) imageRemove(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a ImageRemoveArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !imageIDRe().MatchString(a.ImageID) {
		return nil, opErr(agent.CodeInvalid, "image_id must be sha256:<64 hex>")
	}
	// Never forced: Docker refuses an image that any container uses, in any state.
	err := h.Docker.ImageRemove(ctx, a.ImageID)
	if errors.Is(err, dockerapi.ErrConflict) {
		err = h.removeByBuildNames(ctx, a.ImageID, err)
	}
	if err != nil {
		return nil, h.fail(ctx, agent.OpImageRemove, err)
	}
	return Empty{}, nil
}

// removeByBuildNames handles the conflict of an image that only ServerDock's builds named:
// two builds with the same content give one id with names in two repositories, and Docker
// does not remove such an id. The names are removed one after the other, never forced, and
// removing the last one removes the image. It returns conflict unchanged when the image has
// any other name or a container in any state uses it, and then nothing was touched.
//
// A container created after that check is still safe: Docker refuses to remove the last
// name of an image a container uses, so the image stays under that name (the earlier build
// names are gone) and the answer is a conflict.
func (h *handlers) removeByBuildNames(ctx context.Context, id string, conflict error) error {
	f, err := h.Docker.ImageFacts(ctx, id)
	if err != nil {
		return err
	}
	if len(f.Tags) == 0 ||
		slices.ContainsFunc(f.Tags, func(t string) bool { return !build.IsImageTag(t) }) ||
		slices.ContainsFunc(f.Digests, func(d string) bool { return !build.IsImageDigest(d) }) {
		return conflict
	}
	users, err := h.Docker.ContainersUsing(ctx, "ancestor", id)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(users, func(u dockerapi.ContainerUser) bool { return u.ImageID == id }) {
		return conflict
	}
	for _, tag := range f.Tags {
		// A name that moved to another image since the inspect is left alone.
		now, err := h.Docker.ImageIDOfTag(ctx, tag)
		if err == nil && now == id {
			err = h.Docker.ImageUntag(ctx, tag)
		}
		if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return err
		}
	}
	// Success only when the image is gone. A name added meanwhile keeps it, and that name is
	// not removed (a removal by id would take it).
	switch _, err := h.Docker.ImageFacts(ctx, id); {
	case errors.Is(err, dockerapi.ErrNotFound):
		return nil
	case err != nil:
		return err
	}
	return conflict
}

func (h *handlers) diskUsage(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a Empty
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	u, err := h.Docker.DiskUsage(ctx, h.Instance, build.CacheVolumeName(h.Instance), build.LabelBuilder)
	if err != nil {
		return nil, h.fail(ctx, agent.OpDiskUsage, err)
	}
	return u, nil
}

func (h *handlers) imageDistribution(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a DistributionArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	if !dockerapi.ValidPullRef(a.Ref) {
		return nil, opErr(agent.CodeInvalid, "ref needs a tag or a digest")
	}
	if a.Auth != "" && !dockerapi.ValidRegistryAuth(a.Auth) {
		return nil, opErr(agent.CodeInvalid, "invalid registry auth value")
	}
	d, err := h.Docker.Distribution(ctx, a.Ref, a.Auth)
	if err != nil {
		return nil, h.fail(ctx, agent.OpImageDistribution, err)
	}
	return DistributionResult{Digest: d}, nil
}

// ---- the control plane's side ----

// ImageList lists the local images.
func (c *Client) ImageList(ctx context.Context) (ImageListResult, error) {
	var r ImageListResult
	if err := c.call(ctx, agent.OpImageList, Empty{}, &r, nil); err != nil {
		return ImageListResult{}, err
	}
	if len(r.Images) > MaxImageList {
		return ImageListResult{}, bad(agent.OpImageList, "too many images")
	}
	for i, e := range r.Images {
		if !okImageID(e.ID) || e.Size < 0 || len(e.RepoTags) > maxTagsPerImage {
			return ImageListResult{}, bad(agent.OpImageList, "bad image entry")
		}
		for j, t := range e.RepoTags {
			r.Images[i].RepoTags[j] = agent.CleanText(t, 256)
		}
	}
	return r, nil
}

// ImageRemove removes one image by id, never forced.
func (c *Client) ImageRemove(ctx context.Context, imageID string) error {
	if !okImageID(imageID) {
		return errors.New("agentops: invalid image id")
	}
	var r Empty
	return c.call(ctx, agent.OpImageRemove, ImageRemoveArgs{ImageID: imageID}, &r, nil)
}

// DiskUsage reads Docker's disk use as aggregates: images (at most 2,000), containers,
// volumes in three groups and the build cache. Every number is checked.
func (c *Client) DiskUsage(ctx context.Context) (DiskUsageResult, error) {
	var r DiskUsageResult
	if err := c.call(ctx, agent.OpDiskUsage, Empty{}, &r, nil); err != nil {
		return DiskUsageResult{}, err
	}
	if err := checkDiskUsage(r); err != nil {
		return DiskUsageResult{}, err
	}
	return r, nil
}

// checkDiskUsage refuses a result with a negative number (-1 is only for the two image
// fields that say "not reported") or more than MaxImageList images.
func checkDiskUsage(r DiskUsageResult) error {
	if len(r.Images) > MaxImageList {
		return bad(agent.OpDiskUsage, "too many images")
	}
	for _, e := range r.Images {
		if !okImageID(e.ID) || e.Size < 0 || e.SharedSize < -1 || e.Containers < -1 {
			return bad(agent.OpDiskUsage, "bad image entry")
		}
	}
	neg := r.LayersSize < -1 || r.BuildCache.Entries < 0 || r.BuildCache.Total < 0 || r.BuildCache.Reclaimable < 0
	for _, c := range []dockerapi.ContainerAgg{r.OurContainers, r.OtherContainers} {
		neg = neg || c.Count < 0 || c.SizeRw < 0 || c.Unknown < 0 || c.Stopped < 0 || c.StoppedSizeRw < 0
	}
	for _, v := range []dockerapi.VolumeAgg{r.BuildCacheVolume, r.OurVolumes, r.OtherVolumes} {
		neg = neg || v.Count < 0 || v.Size < 0 || v.Unknown < 0 || v.Unused < 0
	}
	if neg {
		return bad(agent.OpDiskUsage, "negative number")
	}
	return nil
}

// ImageDistribution asks the registry (through the daemon) for ref's digest. auth is
// a secret: the caller must not log it.
func (c *Client) ImageDistribution(ctx context.Context, ref, auth string) (string, error) {
	var r DistributionResult
	if err := c.call(ctx, agent.OpImageDistribution, DistributionArgs{Ref: ref, Auth: auth}, &r, nil); err != nil {
		return "", err
	}
	if !okImageID(r.Digest) {
		return "", bad(agent.OpImageDistribution, "bad digest")
	}
	return r.Digest, nil
}
