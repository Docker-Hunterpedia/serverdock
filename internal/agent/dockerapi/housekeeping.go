package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// Plan 0011 steps 3 and 4 (M8): the image list and removal of disk cleanup and the
// registry digest check of "update available". (Plan 0019 D3a: cleanup no longer
// touches Docker's own build cache, so its usage and prune calls are gone.)

// ImageSummary is one entry of the image list.
type ImageSummary struct {
	ID       string
	RepoTags []string // cleaned and capped
	Size     int64
	Created  int64 // unix seconds
}

// maxImages bounds the image list.
const maxImages = 2000

// ImageList lists the local images (GET /images/json, top-level images only). The
// list is cut at maxImages; truncated says so (an image missing from a cut list may
// still be on disk, so a caller must not conclude it is gone).
func (c *Client) ImageList(ctx context.Context) (images []ImageSummary, truncated bool, err error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/images/json", nil)
	if err != nil {
		return nil, false, err
	}
	if err := statusErr("image list", st, body, http.StatusOK); err != nil {
		return nil, false, err
	}
	var raw []struct {
		ID       string `json:"Id"`
		RepoTags []string
		Size     int64
		Created  int64
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, false, fmt.Errorf("dockerapi: image list: %w", err)
	}
	out := make([]ImageSummary, 0, min(len(raw), maxImages))
	for _, r := range raw {
		if len(out) == maxImages {
			truncated = true
			break
		}
		if !isImageID(r.ID) {
			continue
		}
		out = append(out, ImageSummary{ID: r.ID, RepoTags: capList(r.RepoTags), Size: max(r.Size, 0), Created: r.Created})
	}
	return out, truncated, nil
}

// ImageRemove removes an image by id and never forces: an image a container uses (in
// any state) is ErrConflict, a missing one ErrNotFound.
func (c *Client) ImageRemove(ctx context.Context, id string) error {
	if !isImageID(id) {
		return errors.New("dockerapi: invalid image id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/images/"+id+"?force=0&noprune=0", nil)
	if err != nil {
		return err
	}
	return statusErr("image remove", st, body, http.StatusOK)
}

// Distribution asks the registry, through the daemon, for the digest a reference
// points at now (GET /distribution/{ref}/json, with an optional X-Registry-Auth value
// that is never echoed). Nothing is pulled.
func (c *Client) Distribution(ctx context.Context, ref, auth string) (digest string, err error) {
	if !validPullRef(ref) {
		return "", errors.New("dockerapi: image reference needs a tag or a sha256 digest")
	}
	hdr := map[string]string{}
	scrub := authScrubber(auth)
	if auth != "" {
		if !validRegistryAuth(auth) {
			return "", errors.New("dockerapi: invalid registry auth value")
		}
		hdr["X-Registry-Auth"] = auth
		defer func() { err = scrubError(err, scrub) }()
	}
	// The daemon's registry round trip is bounded by the short deadline (30 s).
	cctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	resp, err := c.streamWith(cctx, http.MethodGet, "/distribution/"+ref+"/json", nil, hdr, scrub)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var r struct {
		Descriptor struct {
			Digest string `json:"digest"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&r); err != nil {
		return "", fmt.Errorf("dockerapi: distribution: %w", err)
	}
	if !isImageID(r.Descriptor.Digest) {
		return "", errors.New("dockerapi: distribution: no digest in the answer")
	}
	return r.Descriptor.Digest, nil
}
