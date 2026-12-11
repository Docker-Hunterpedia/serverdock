package agentops

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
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
		return nil, h.fail(agent.OpImageList, err)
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
	if err := h.Docker.ImageRemove(ctx, a.ImageID); err != nil {
		return nil, h.fail(agent.OpImageRemove, err)
	}
	return Empty{}, nil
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
		return nil, h.fail(agent.OpImageDistribution, err)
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
