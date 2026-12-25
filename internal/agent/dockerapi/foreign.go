package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0022 D9: the reads and removals behind "prune a foreign object". Each Facts call
// reads the object's CURRENT state (what the removal re-checks); each removal is a fixed
// path with a validated id or name, never forced.

// ObjFacts is the current state of one object, as far as a prune re-check needs.
type ObjFacts struct {
	ID       string
	Name     string
	Created  string // normalised (NormTime), "" when Docker gave none
	State    string // containers
	Driver   string // volumes and networks
	Scope    string // networks
	Tags     []string
	Digests  []string // images: repository digests
	SDAny    bool     // a serverdock.* key (any case) on the object, computed before labels are dropped
	Internal bool
}

func (c *Client) inspectBody(ctx context.Context, op, path string) ([]byte, error) {
	st, body, err := c.call(ctx, c.short, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if err := statusErr(op, st, body, http.StatusOK); err != nil {
		return nil, err
	}
	return body, nil
}

func anyReserved(m map[string]string) bool {
	for k := range m {
		if policy.IsReservedLabelKey(k) {
			return true
		}
	}
	return false
}

// ContainerFacts inspects a container by full id.
func (c *Client) ContainerFacts(ctx context.Context, id string) (ObjFacts, error) {
	if !isHex64(id) {
		return ObjFacts{}, errors.New("dockerapi: invalid container id")
	}
	body, err := c.inspectBody(ctx, "container inspect", "/containers/"+id+"/json")
	if err != nil {
		return ObjFacts{}, err
	}
	var r struct {
		ID      string
		Name    string
		Created string
		State   struct{ Status string }
		Config  struct{ Labels map[string]string }
	}
	if err := json.Unmarshal(body, &r); err != nil || r.ID != id {
		return ObjFacts{}, errors.New("dockerapi: container inspect: bad answer")
	}
	f := ObjFacts{ID: r.ID, Name: strings.TrimPrefix(r.Name, "/"), State: agent.CleanText(r.State.Status, 32), SDAny: anyReserved(r.Config.Labels)}
	f.Created, _ = NormTime(r.Created)
	return f, nil
}

// ImageFacts inspects an image by id. Tags and Digests are the raw current RepoTags and
// RepoDigests.
func (c *Client) ImageFacts(ctx context.Context, id string) (ObjFacts, error) {
	if !isImageID(id) {
		return ObjFacts{}, errors.New("dockerapi: invalid image id")
	}
	body, err := c.inspectBody(ctx, "image inspect", "/images/"+id+"/json")
	if err != nil {
		return ObjFacts{}, err
	}
	var r struct {
		ID          string
		RepoTags    []string
		RepoDigests []string
		Config      *struct{ Labels map[string]string }
	}
	if err := json.Unmarshal(body, &r); err != nil || r.ID != id {
		return ObjFacts{}, errors.New("dockerapi: image inspect: bad answer")
	}
	f := ObjFacts{ID: r.ID, Tags: realTags(r.RepoTags), Digests: r.RepoDigests}
	if r.Config != nil {
		f.SDAny = anyReserved(r.Config.Labels)
	}
	return f, nil
}

// VolumeFacts inspects a volume by exact name.
func (c *Client) VolumeFacts(ctx context.Context, name string) (ObjFacts, error) {
	if !isName(name, 128) {
		return ObjFacts{}, errors.New("dockerapi: invalid volume name")
	}
	body, err := c.inspectBody(ctx, "volume inspect", "/volumes/"+url.PathEscape(name))
	if err != nil {
		return ObjFacts{}, err
	}
	var r struct {
		Name      string
		Driver    string
		CreatedAt string
		Labels    map[string]string
	}
	if err := json.Unmarshal(body, &r); err != nil || r.Name != name {
		return ObjFacts{}, errors.New("dockerapi: volume inspect: bad answer")
	}
	f := ObjFacts{ID: r.Name, Name: r.Name, Driver: agent.CleanText(r.Driver, 32), SDAny: anyReserved(r.Labels)}
	f.Created, _ = NormTime(r.CreatedAt)
	return f, nil
}

// NetworkInspectAny inspects a network by full id (any network, not only ServerDock's).
func (c *Client) NetworkInspectAny(ctx context.Context, id string) (ObjFacts, error) {
	if !validNetworkID(id) {
		return ObjFacts{}, errors.New("dockerapi: invalid network id")
	}
	body, err := c.inspectBody(ctx, "network inspect", "/networks/"+id)
	if err != nil {
		return ObjFacts{}, err
	}
	var r struct {
		ID       string `json:"Id"`
		Name     string
		Driver   string
		Scope    string
		Created  string
		Internal bool
		Labels   map[string]string
	}
	if err := json.Unmarshal(body, &r); err != nil || r.ID != id {
		return ObjFacts{}, errors.New("dockerapi: network inspect: bad answer")
	}
	f := ObjFacts{ID: r.ID, Name: agent.CleanText(r.Name, invNameText), Driver: agent.CleanText(r.Driver, 32), Scope: agent.CleanText(r.Scope, 16),
		Internal: r.Internal, SDAny: anyReserved(r.Labels)}
	f.Created, _ = NormTime(r.Created)
	return f, nil
}

// ContainerRemoveKeep removes a stopped container and KEEPS its anonymous volumes
// (v=0, like `docker container prune`), never forced. The existing ContainerRemove
// (v=1) is correct only for ServerDock's own containers.
func (c *Client) ContainerRemoveKeep(ctx context.Context, id string) error {
	if !isHex64(id) {
		return errors.New("dockerapi: invalid container id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/containers/"+id+"?v=0&force=0", nil)
	if err != nil {
		return err
	}
	return statusErr("container remove", st, body, http.StatusNoContent)
}

// ErrBadRef is a reference that is not sent to Docker.
var ErrBadRef = errors.New("dockerapi: invalid image reference")

// UsableTag says whether a tag can be sent to the untag call (the same rule it applies).
func UsableTag(ref string) bool { return validRef(ref) && !strings.Contains(ref, "@") }

// ImageIDOfTag inspects an image by one of its tags and returns its id, so the caller can
// check that the tag still names the image it means to remove (a tag moved to another
// image since the preview must not untag that other image).
func (c *Client) ImageIDOfTag(ctx context.Context, tag string) (string, error) {
	if !UsableTag(tag) {
		return "", ErrBadRef
	}
	body, err := c.inspectBody(ctx, "image inspect", "/images/"+tag+"/json")
	if err != nil {
		return "", err
	}
	var r struct{ ID string }
	if err := json.Unmarshal(body, &r); err != nil || !isImageID(r.ID) {
		return "", errors.New("dockerapi: image inspect: bad answer")
	}
	return r.ID, nil
}

// ImageUntag removes one tag of an image (DELETE /images/{repo:tag}, never forced).
// Removing the last tag removes the image.
func (c *Client) ImageUntag(ctx context.Context, ref string) error {
	if !UsableTag(ref) {
		return ErrBadRef
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/images/"+ref+"?force=0&noprune=0", nil)
	if err != nil {
		return err
	}
	return statusErr("image untag", st, body, http.StatusOK)
}

// NetworkRemoveForeign removes a network by full id. It is separate from the removal of
// ServerDock's own networks so neither one's rules leak into the other. The caller has
// re-checked the network.
func (c *Client) NetworkRemoveForeign(ctx context.Context, id string) error {
	if !validNetworkID(id) {
		return errors.New("dockerapi: invalid network id")
	}
	st, body, err := c.call(ctx, c.short, http.MethodDelete, "/networks/"+id, nil)
	if err != nil {
		return err
	}
	err = statusErr("network remove", st, body, http.StatusNoContent)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusForbidden {
		return &inUseError{ae}
	}
	return err
}

// ---- volume sizes ----

// VolumeSize is one volume's size as /system/df reports it.
type VolumeSize struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	SizeKnown bool   `json:"size_known"`
}

// VolumeSizesTimeout bounds the volume df: Docker measures every local volume.
const VolumeSizesTimeout = 2 * time.Minute

// InvMaxVolumeSizes caps the pairs returned.
const InvMaxVolumeSizes = 1000

// VolumeSizes reads GET /system/df?type=volume. A size of -1 (a driver that does not
// say, or an unmeasured volume) is size_known false, never 0.
func (c *Client) VolumeSizes(ctx context.Context) (out []VolumeSize, truncated bool, err error) {
	cctx, cancel := context.WithTimeout(ctx, VolumeSizesTimeout)
	defer cancel()
	resp, err := c.streamWith(cctx, http.MethodGet, "/system/df?type=volume", nil, nil, nil)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(limitBody(resp.Body))
	out = []VolumeSize{}
	bad := func(e error) ([]VolumeSize, bool, error) {
		return nil, false, fmt.Errorf("dockerapi: volume sizes: %w", e)
	}
	if t, e := dec.Token(); e != nil || t != json.Delim('{') {
		return bad(errors.New("not an object"))
	}
	for dec.More() {
		kt, e := dec.Token()
		if e != nil {
			return bad(e)
		}
		if k, _ := kt.(string); k != "Volumes" {
			var skip json.RawMessage
			if e := dec.Decode(&skip); e != nil {
				return bad(e)
			}
			continue
		}
		e = streamArray(dec, func() error {
			var r struct {
				Name      string
				UsageData *struct{ Size int64 }
			}
			if err := dec.Decode(&r); err != nil {
				return err
			}
			if !isName(r.Name, 128) {
				return nil
			}
			if len(out) >= InvMaxVolumeSizes {
				truncated = true
				return nil
			}
			v := VolumeSize{Name: r.Name}
			if r.UsageData != nil && r.UsageData.Size >= 0 {
				v.Size, v.SizeKnown = r.UsageData.Size, true
			}
			out = append(out, v)
			return nil
		})
		if e != nil {
			return bad(e)
		}
	}
	if _, e := dec.Token(); e != nil {
		return bad(e)
	}
	return out, truncated, nil
}

// ---- build cache ----

// BuildRecord is one build cache record. There is NO description field: descriptions hold
// RUN command lines, which can hold build-time secrets.
type BuildRecord struct {
	ID         string
	InUse      bool
	Shared     bool
	Type       string
	Size       int64
	CreatedAt  time.Time
	LastUsedAt time.Time // zero when never used
}

const maxBuildRecords = 100000

// BuildCacheRecords reads GET /system/df?type=build-cache.
func (c *Client) BuildCacheRecords(ctx context.Context) ([]BuildRecord, error) {
	cctx, cancel := context.WithTimeout(ctx, DiskUsageTimeout)
	defer cancel()
	resp, err := c.streamWith(cctx, http.MethodGet, "/system/df?type=build-cache", nil, nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return decodeBuildRecords(limitBody(resp.Body))
}

func decodeBuildRecords(r io.Reader) ([]BuildRecord, error) {
	dec := json.NewDecoder(r)
	bad := func(e error) ([]BuildRecord, error) { return nil, fmt.Errorf("dockerapi: build cache: %w", e) }
	if t, e := dec.Token(); e != nil || t != json.Delim('{') {
		return bad(errors.New("not an object"))
	}
	out := []BuildRecord{}
	for dec.More() {
		kt, e := dec.Token()
		if e != nil {
			return bad(e)
		}
		if k, _ := kt.(string); k != "BuildCache" {
			var skip json.RawMessage
			if e := dec.Decode(&skip); e != nil {
				return bad(e)
			}
			continue
		}
		e = streamArray(dec, func() error {
			var x struct {
				ID         string
				InUse      bool
				Shared     bool
				Type       string
				Size       int64
				CreatedAt  string
				LastUsedAt *string
			}
			if err := dec.Decode(&x); err != nil {
				return err
			}
			if len(out) >= maxBuildRecords {
				return errors.New("too many records")
			}
			rec := BuildRecord{ID: agent.CleanText(x.ID, 64), InUse: x.InUse, Shared: x.Shared, Type: agent.CleanText(x.Type, 32), Size: max(x.Size, 0)}
			rec.CreatedAt, _ = time.Parse(time.RFC3339Nano, x.CreatedAt)
			if x.LastUsedAt != nil {
				if t, err := time.Parse(time.RFC3339Nano, *x.LastUsedAt); err == nil && t.Year() > 1 {
					rec.LastUsedAt = t
				}
			}
			out = append(out, rec)
			return nil
		})
		if e != nil {
			return bad(e)
		}
	}
	if _, e := dec.Token(); e != nil {
		return bad(e)
	}
	return out, nil
}

// Selected reports whether /build/prune removes the record with the flags ServerDock sends
// (all=true, an until filter, no shared, private, type or inuse filter): not in use, and
// last used (or created, when never used) before the cutoff. Shared and internal records
// are included. The preview calls this same function.
func (b BuildRecord) Selected(cutoff time.Time) bool {
	if b.InUse {
		return false
	}
	t := b.LastUsedAt
	if t.IsZero() {
		t = b.CreatedAt
	}
	return !t.IsZero() && t.Before(cutoff)
}

// BuildPruneResult is what /build/prune did.
type BuildPruneResult struct {
	Removed        int
	SpaceReclaimed int64
}

// BuildCachePruneUntil prunes the build cache records not in use and last used before
// now minus age (until, in whole seconds), with all=true and no other filter. Records used
// or created since stay. Docker's SpaceReclaimed is an actual figure.
func (c *Client) BuildCachePruneUntil(ctx context.Context, age time.Duration) (BuildPruneResult, error) {
	secs := int64(age / time.Second)
	if secs < 0 {
		return BuildPruneResult{}, errors.New("dockerapi: build prune: age in the past")
	}
	f, _ := json.Marshal(map[string][]string{"until": {strconv.FormatInt(secs, 10) + "s"}})
	st, body, err := c.call(ctx, DiskUsageTimeout, http.MethodPost, "/build/prune?all=true&filters="+url.QueryEscape(string(f)), nil)
	if err != nil {
		return BuildPruneResult{}, err
	}
	if err := statusErr("build prune", st, body, http.StatusOK); err != nil {
		return BuildPruneResult{}, err
	}
	var r struct {
		CachesDeleted  []string
		SpaceReclaimed int64
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return BuildPruneResult{}, fmt.Errorf("dockerapi: build prune: %w", err)
	}
	return BuildPruneResult{Removed: len(r.CachesDeleted), SpaceReclaimed: max(r.SpaceReclaimed, 0)}, nil
}
