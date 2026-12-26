package dockerview

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Previews (plan 0022 D8): what a prune of each kind would remove, read now. Single flight
// per kind and a 10 s floor per kind: an answer under 10 s old is returned as is, so a loop
// cannot make Docker do real work (size=1, the volume df) again and again.

const (
	// PreviewFloor is how long a preview of one kind is returned as is.
	PreviewFloor = 10 * time.Second
	// SizesTTL is how long the volume sizes are kept.
	SizesTTL = 60 * time.Second
	// MaxPreviewItems caps the items of a preview (and of a prune).
	MaxPreviewItems = 200
	// MaxPruneVolumes caps the volumes of one prune.
	MaxPruneVolumes = 20
	previewBound    = 150 * time.Second
	sizesBound      = 150 * time.Second
)

// FullOps is what the Docker page asks of the agent: *agentops.Client.
type FullOps interface {
	Ops
	VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error)
	PreviewStopped(ctx context.Context) (dockerapi.InvList[dockerapi.InvContainer], error)
	PreviewBuildCache(ctx context.Context, cutoff time.Time) (agentops.BuildCacheSummary, error)
	RemoveForeign(ctx context.Context, a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error)
	PreviewUsers(ctx context.Context, kind string, refs []string) ([]agentops.RefUsers, error)
}

// cell is a value read at most once per ttl, by one flight at a time. The flight runs on a
// detached context with its own bound; every caller waits bounded by its own context.
type cell[T any] struct {
	mu   sync.Mutex
	have bool
	val  T
	at   time.Time
	cur  *cflight[T]
	gen  uint64
}

type cflight[T any] struct {
	done chan struct{}
	val  T
	err  error
	gen  uint64
}

func (c *cell[T]) get(ctx context.Context, now func() time.Time, ttl, bound time.Duration, busy string, load func(context.Context) (T, error)) (T, error) {
	c.mu.Lock()
	if c.have {
		if age := now().Sub(c.at); age >= 0 && age < ttl {
			v := c.val
			c.mu.Unlock()
			return v, nil
		}
	}
	f := c.cur
	if f != nil && f.gen != c.gen {
		f = nil
	}
	if f == nil {
		f = &cflight[T]{done: make(chan struct{}), gen: c.gen}
		c.cur = f
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
		go func() {
			defer cancel()
			func() {
				defer func() {
					if r := recover(); r != nil {
						f.err = actions.Unavailable("%s", "could not read Docker")
					}
				}()
				f.val, f.err = load(cctx)
			}()
			c.mu.Lock()
			if f.err == nil && f.gen == c.gen {
				c.have, c.val, c.at = true, f.val, now()
			}
			if c.cur == f {
				c.cur = nil
			}
			c.mu.Unlock()
			close(f.done)
		}()
	}
	c.mu.Unlock()
	select {
	case <-f.done:
		return f.val, f.err
	case <-ctx.Done():
		var zero T
		return zero, actions.Unavailable("%s", busy)
	}
}

func (c *cell[T]) invalidate() {
	c.mu.Lock()
	c.gen++
	c.have = false
	var zero T
	c.val = zero
	c.mu.Unlock()
}

// ---- output ----

// PreviewIn is the input of docker.prune_preview.
type PreviewIn struct {
	Kind   string `json:"kind" enum:"containers,images,volumes,networks,build_cache"`
	Server string `json:"server,omitempty" doc:"an enrolled server; absent: this server"`
}

// Validate implements actions.Validator.
func (in PreviewIn) Validate() error {
	switch in.Kind {
	case agentops.KindContainers, agentops.KindImages, agentops.KindVolumes, agentops.KindNetworks, agentops.KindBuildCache:
		return deploy.ValidServerName(in.Server)
	}
	return errors.New("kind must be containers, images, volumes, networks or build_cache")
}

// PreviewItem is one object a prune could remove. Ref and Fingerprint go back to
// docker.prune as they are.
type PreviewItem struct {
	Ref         string `json:"ref"`
	Fingerprint string `json:"fingerprint" doc:"the creation time; for an image the SHA-256 of its sorted tag list"`
	Label       string `json:"label"`
	Detail      string `json:"detail,omitempty"`
	Bytes       *int64 `json:"bytes,omitempty"`
	Preselect   bool   `json:"preselect"`
	PullAgain   bool   `json:"pull_again,omitempty" doc:"a tagged image that was pulled from a registry, so it can be pulled again"`
}

// BuildCachePreview is what the prune of Docker's build cache would remove.
type BuildCachePreview struct {
	Entries int       `json:"entries"`
	Bytes   int64     `json:"bytes"`
	Cutoff  time.Time `json:"cutoff" doc:"records last used before this time; the prune sends it back"`
	Oldest  string    `json:"oldest,omitempty"`
	Newest  string    `json:"newest,omitempty"`
}

// PreviewOut is the output of docker.prune_preview.
type PreviewOut struct {
	Kind          string             `json:"kind"`
	SampledAt     time.Time          `json:"sampled_at"`
	Items         []PreviewItem      `json:"items"`
	Total         int                `json:"total" doc:"candidates found; Items holds the first 200"`
	Truncated     bool               `json:"truncated,omitempty"`
	Listed        int                `json:"listed,omitempty" doc:"Docker's own list was cut: only the first Listed objects were looked at, so Total is at least that many"`
	BytesEstimate *int64             `json:"bytes_estimate,omitempty"`
	BytesWording  string             `json:"bytes_wording,omitempty" enum:"about,up to"`
	Note          string             `json:"note,omitempty"`
	UsersChecked  bool               `json:"users_checked,omitempty" doc:"the container list was cut, so each candidate's users were read one by one"`
	BuildCache    *BuildCachePreview `json:"build_cache,omitempty"`
}

// ---- the reads ----

type previewState struct {
	cells [5]cell[PreviewOut]
}

func kindIndex(kind string) int {
	switch kind {
	case agentops.KindContainers:
		return 0
	case agentops.KindImages:
		return 1
	case agentops.KindVolumes:
		return 2
	case agentops.KindNetworks:
		return 3
	}
	return 4
}

// Preview returns what a prune of kind would remove, read now (never from the inventory
// cache), single flight per kind with a 10 s floor.
func (v *View) Preview(ctx context.Context, kind string) (PreviewOut, error) {
	if v.Full == nil {
		return PreviewOut{}, actions.Unavailable("the Docker page needs the local agent")
	}
	c := &v.prev.cells[kindIndex(kind)]
	return c.get(ctx, v.Now, PreviewFloor, previewBound, "the preview is still being read: try again in a moment",
		func(ctx context.Context) (PreviewOut, error) { return v.buildPreview(ctx, kind) })
}

func (v *View) invalidatePreviews() {
	for i := range v.prev.cells {
		v.prev.cells[i].invalidate()
	}
	v.sizes.invalidate()
}

func tooMany(items []PreviewItem, total int) ([]PreviewItem, bool) {
	if len(items) > MaxPreviewItems {
		return items[:MaxPreviewItems], true
	}
	return items, total > len(items)
}

func addBytes(sum *int64, known *bool, b *int64) {
	if b == nil {
		*known = false
		return
	}
	*sum += *b
}

func (v *View) buildPreview(ctx context.Context, kind string) (PreviewOut, error) {
	at := v.Now().UTC()
	out := PreviewOut{Kind: kind, SampledAt: at, Items: []PreviewItem{}}
	facts, err := loadFacts(ctx, v.DB, v.Install, v.Managed, v.server)
	if err != nil {
		return PreviewOut{}, err
	}
	unavailable := actions.Unavailable("Status unknown: could not read Docker")
	var there *agentops.InventoryResult // read once, for an enrolled server
	if v.server != "" {
		inv, err := v.Full.Inventory(ctx)
		if err != nil {
			return PreviewOut{}, unavailable
		}
		there = &inv
		if inv.Mode != agentops.DockerPageClean {
			out.Note = notCleanNote
			return out, nil
		}
		facts = facts.with(inv)
	}
	switch kind {
	case agentops.KindContainers:
		l, err := v.Full.PreviewStopped(ctx)
		if err != nil {
			return PreviewOut{}, unavailable
		}
		s := newSnapshot(agentops.InventoryResult{Containers: l}, facts)
		var sum int64
		known := true
		for _, c := range l.Items {
			if !s.containerEligible(c) {
				continue
			}
			it := PreviewItem{Ref: c.ID, Fingerprint: dockerapi.UnixTime(c.Created), Label: c.Name, Preselect: true}
			if c.SizeRw >= 0 {
				b := c.SizeRw
				it.Bytes = &b
			}
			addBytes(&sum, &known, it.Bytes)
			it.Detail = c.Status
			if c.Compose.Project != "" {
				it.Detail += " · Compose: " + c.Compose.Project
			}
			out.Items = append(out.Items, it)
		}
		out.Total = len(out.Items)
		out.Items, out.Truncated = tooMany(out.Items, out.Total)
		out.Truncated = out.Truncated || l.Truncated
		setEstimate(&out, sum, known, "about", "up to")
		out.Note = "Removing a container keeps its anonymous volumes; they show up as unused volumes afterwards."
	case agentops.KindImages, agentops.KindVolumes, agentops.KindNetworks:
		if there == nil {
			inv, err := v.Full.Inventory(ctx)
			if err != nil {
				return PreviewOut{}, unavailable
			}
			there = &inv
		}
		s := newSnapshot(*there, facts)
		if err := v.previewUnused(ctx, s, kind, &out); err != nil {
			return PreviewOut{}, err
		}
	case agentops.KindBuildCache:
		sum, err := v.Full.PreviewBuildCache(ctx, at)
		if err != nil {
			return PreviewOut{}, unavailable
		}
		out.BuildCache = &BuildCachePreview{Entries: sum.Entries, Bytes: sum.Bytes, Cutoff: at, Oldest: sum.Oldest, Newest: sum.Newest}
		b := sum.Bytes
		out.BytesEstimate, out.BytesWording = &b, "about"
		out.Total = sum.Entries
		if sum.Entries > 0 {
			out.Items = append(out.Items, PreviewItem{Ref: "build_cache", Fingerprint: at.Format(time.RFC3339Nano), Label: "Docker's build cache",
				Detail: fmt.Sprintf("%d cache entries not in use", sum.Entries), Bytes: &b, Preselect: true})
		}
		out.Note = "This is the daemon's own builder cache. ServerDock's BuildKit cache is emptied in Settings, Housekeeping."
	}
	return out, nil
}

func setEstimate(out *PreviewOut, sum int64, known bool, aboutWord, upToWord string) {
	if len(out.Items) == 0 {
		return
	}
	b := sum
	out.BytesEstimate = &b
	out.BytesWording = aboutWord
	if !known {
		out.BytesWording = upToWord
	}
}

// previewUnused fills out for images, volumes and networks: the candidates are the
// structural ones (not ServerDock's, and for volumes local with a creation time) that no
// container uses. When the container list was cut, each candidate's users are read one by
// one and one whose only user is outside the cut list is not offered.
func (v *View) previewUnused(ctx context.Context, s *snapshot, kind string, out *PreviewOut) error {
	type cand struct {
		ref, fp, label, detail string
		bytes                  *int64
		pre, pull, upper       bool
		users                  []string
	}
	var cands []cand
	switch kind {
	case agentops.KindImages:
		if s.inv.Images.Failed {
			return actions.Unavailable("Status unknown: could not read Docker")
		}
		for _, im := range s.inv.Images.Items {
			if !s.imageStructural(im) {
				continue
			}
			c := cand{ref: im.ID, fp: im.TagsSHA, users: s.imageUsers[im.ID]}
			c.label = "Untagged (dangling)"
			c.detail = "dangling (untagged)"
			c.pre = len(im.Tags) == 0 && im.TagsMore == 0
			if !c.pre {
				c.label = strings.Join(im.Tags, ", ")
				if im.TagsMore > 0 {
					c.label += fmt.Sprintf(" and %d more", im.TagsMore)
				}
				c.detail = "tagged"
				c.pull = im.Digests > 0
			}
			sz := im.Size
			if im.SharedSize >= 0 {
				sz = max(im.Size-im.SharedSize, 0)
			}
			c.bytes = &sz
			if im.SharedSize < 0 {
				c.upper = true
				c.detail += " · size up to " + sizeText(im.Size)
			}
			cands = append(cands, c)
		}
	case agentops.KindVolumes:
		if s.inv.Volumes.Failed {
			return actions.Unavailable("Status unknown: could not read Docker")
		}
		// Sizes that cannot be read leave the sizes unknown (never 0); the volumes still list.
		sz := map[string]dockerapi.VolumeSize{}
		if sizes, err := v.VolumeSizes(ctx); err == nil {
			for _, x := range sizes.Volumes {
				sz[x.Name] = x
			}
		}
		for _, vol := range s.inv.Volumes.Items {
			if !s.volumeStructural(vol) {
				continue
			}
			c := cand{ref: vol.Name, fp: vol.CreatedAt, label: vol.Name, detail: "not used by any container", users: s.volumeUsers[vol.Name]}
			if x, ok := sz[vol.Name]; ok && x.SizeKnown {
				b := x.Size
				c.bytes = &b
			}
			if isAnonymousVolume(vol.Name) {
				c.detail += " · anonymous"
			}
			cands = append(cands, c)
		}
	case agentops.KindNetworks:
		if s.inv.Networks.Failed {
			return actions.Unavailable("Status unknown: could not read Docker")
		}
		for _, n := range s.inv.Networks.Items {
			if !s.networkStructural(n) || n.Created == "" {
				continue
			}
			cands = append(cands, cand{ref: n.ID, fp: n.Created, label: n.Name, detail: n.Driver + " · no container attached", pre: true, users: s.netUsersOf(n)})
		}
		out.Note = "Networks use no disk space."
	}
	// Docker's own list was cut at the cap: what is past it was never looked at.
	var listCut bool
	var listed int
	switch kind {
	case agentops.KindImages:
		listCut, listed = s.inv.Images.Truncated, len(s.inv.Images.Items)
	case agentops.KindVolumes:
		listCut, listed = s.inv.Volumes.Truncated, len(s.inv.Volumes.Items)
	case agentops.KindNetworks:
		listCut, listed = s.inv.Networks.Truncated, len(s.inv.Networks.Items)
	}
	if listCut {
		out.Truncated, out.Listed = true, listed
	}
	if s.usersUnknown {
		out.UsersChecked = true
		if len(cands) > MaxPreviewItems {
			cands = cands[:MaxPreviewItems] // the first 200 candidates are checked; run it again for the rest
			out.Truncated = true
		}
		if len(cands) > 0 {
			refs := make([]string, len(cands))
			for i, c := range cands {
				refs[i] = c.ref
			}
			users, err := v.Full.PreviewUsers(ctx, kind, refs)
			if err != nil {
				return actions.Unavailable("Status unknown: could not read Docker")
			}
			kept := cands[:0]
			for i, c := range cands {
				if users[i].Count == 0 {
					kept = append(kept, c)
				}
			}
			cands = kept
		}
	} else {
		kept := cands[:0]
		for _, c := range cands {
			if len(c.users) == 0 {
				kept = append(kept, c)
			}
		}
		cands = kept
	}
	var sum int64
	known := true
	for _, c := range cands {
		it := PreviewItem{Ref: c.ref, Fingerprint: c.fp, Label: c.label, Detail: c.detail, Bytes: c.bytes, Preselect: c.pre, PullAgain: c.pull}
		out.Items = append(out.Items, it)
		addBytes(&sum, &known, c.bytes)
		if c.upper {
			known = false
		}
	}
	out.Total = len(out.Items)
	var cut bool
	out.Items, cut = tooMany(out.Items, out.Total)
	out.Truncated = out.Truncated || cut
	if kind != agentops.KindNetworks {
		if kind == agentops.KindImages {
			setEstimate(out, sum, known, "about", "up to")
		} else {
			setEstimate(out, sum, known, "about", "at least")
		}
	}
	return nil
}

func sizeText(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(b)/(1<<10))
	}
	return fmt.Sprintf("%d B", b)
}

// ---- volume sizes ----

// VolumeSizeOut is one volume's size; a size Docker does not report is not known, never 0.
type VolumeSizeOut struct {
	Name      string `json:"name"`
	Size      int64  `json:"size,omitempty"`
	SizeKnown bool   `json:"size_known"`
}

// VolumeSizesOut is the output of docker.volume_sizes.
type VolumeSizesOut struct {
	SampledAt time.Time       `json:"sampled_at"`
	Volumes   []VolumeSizeOut `json:"volumes"`
	Truncated bool            `json:"truncated,omitempty"`
}

// VolumeSizes reads the volume sizes: kept 60 s, single flight, behind the df gate shared
// with housekeeping.disk.
func (v *View) VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error) {
	r, err := v.sizes.get(ctx, v.Now, SizesTTL, sizesBound, "the volume sizes are still being read: try again in a moment",
		func(ctx context.Context) (agentops.VolumeSizesResult, error) {
			return deploy.Gated(ctx, v.Gate, func(ctx context.Context) (agentops.VolumeSizesResult, error) {
				r, err := v.Full.VolumeSizes(ctx)
				if err != nil {
					return r, actions.Unavailable("could not read the volume sizes from Docker")
				}
				return r, nil
			})
		})
	return r, err
}

func (v *View) volumeSizesOut(ctx context.Context) (VolumeSizesOut, error) {
	if v.Full == nil {
		return VolumeSizesOut{}, actions.Unavailable("the Docker page needs the local agent")
	}
	r, err := v.VolumeSizes(ctx)
	if err != nil {
		return VolumeSizesOut{}, err
	}
	out := VolumeSizesOut{SampledAt: v.Now().UTC(), Volumes: make([]VolumeSizeOut, 0, len(r.Volumes)), Truncated: r.Truncated}
	for _, x := range r.Volumes {
		o := VolumeSizeOut{Name: x.Name, SizeKnown: x.SizeKnown}
		if x.SizeKnown {
			o.Size = x.Size
		}
		out.Volumes = append(out.Volumes, o)
	}
	return out, nil
}
