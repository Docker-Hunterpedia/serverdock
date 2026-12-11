package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Plan 0011 steps 3 and 4 (M8): the image list and removal of disk cleanup, the build
// cache prune, and the registry digest check of "update available".

// ImageSummary is one entry of the image list.
type ImageSummary struct {
	ID       string
	RepoTags []string // cleaned and capped
	Size     int64
	Created  int64 // unix seconds
}

// maxImages bounds the image list.
const maxImages = 2000

// ImageList lists the local images (GET /images/json, top-level images only).
func (c *Client) ImageList(ctx context.Context) ([]ImageSummary, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/images/json", nil)
	if err != nil {
		return nil, err
	}
	if err := statusErr("image list", st, body, http.StatusOK); err != nil {
		return nil, err
	}
	var raw []struct {
		ID       string `json:"Id"`
		RepoTags []string
		Size     int64
		Created  int64
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("dockerapi: image list: %w", err)
	}
	out := make([]ImageSummary, 0, min(len(raw), maxImages))
	for _, r := range raw {
		if len(out) == maxImages {
			break
		}
		if !isImageID(r.ID) {
			continue
		}
		out = append(out, ImageSummary{ID: r.ID, RepoTags: capList(r.RepoTags), Size: max(r.Size, 0), Created: r.Created})
	}
	return out, nil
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

// BuildCacheUsage is the build cache as /system/df reports it.
type BuildCacheUsage struct {
	Total       int64 // bytes of every entry
	Reclaimable int64 // bytes of entries not in use, not shared and unused since the cutoff
	Entries     int
}

// BuildCache reads the build cache's size (GET /system/df?type=build-cache). An entry
// counts as reclaimable when it is not in use, not shared, and was last used before
// cutoff (what BuildCachePrune with the same cutoff removes).
func (c *Client) BuildCache(ctx context.Context, cutoff time.Time) (BuildCacheUsage, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, "/system/df?type=build-cache", nil)
	if err != nil {
		return BuildCacheUsage{}, err
	}
	if err := statusErr("build cache usage", st, body, http.StatusOK); err != nil {
		return BuildCacheUsage{}, err
	}
	var r struct {
		BuildCache []struct {
			InUse      bool
			Shared     bool
			Size       int64
			LastUsedAt *time.Time
			CreatedAt  time.Time
		}
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return BuildCacheUsage{}, fmt.Errorf("dockerapi: build cache usage: %w", err)
	}
	var u BuildCacheUsage
	for _, e := range r.BuildCache {
		u.Entries++
		u.Total += max(e.Size, 0)
		last := e.CreatedAt
		if e.LastUsedAt != nil {
			last = *e.LastUsedAt
		}
		if !e.InUse && !e.Shared && last.Before(cutoff) {
			u.Reclaimable += max(e.Size, 0)
		}
	}
	return u, nil
}

// BuildCachePrune removes build cache entries unused for at least `unused` (POST
// /build/prune with an "until" filter). It returns the bytes Docker reports reclaimed.
func (c *Client) BuildCachePrune(ctx context.Context, unused time.Duration) (int64, error) {
	if unused < time.Hour {
		return 0, errors.New("dockerapi: build cache prune keeps at least the last hour")
	}
	f, _ := json.Marshal(map[string][]string{"until": {fmt.Sprintf("%dh", int(unused.Hours()))}})
	// A prune can take a while on a large cache: the volume-remove deadline (5 min).
	st, body, err := c.call(ctx, c.volRemove, http.MethodPost, "/build/prune?filters="+url.QueryEscape(string(f)), nil)
	if err != nil {
		return 0, err
	}
	if err := statusErr("build cache prune", st, body, http.StatusOK); err != nil {
		return 0, err
	}
	var r struct{ SpaceReclaimed int64 }
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, fmt.Errorf("dockerapi: build cache prune: %w", err)
	}
	return max(r.SpaceReclaimed, 0), nil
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
