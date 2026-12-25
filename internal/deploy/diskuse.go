package deploy

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// What uses the disk (plan 0019 Part B, D8). DiskUse holds the breakdown, its 60 s cache
// of COMPLETE answers and the single flight. It is a lazy cache: the age is checked on
// read, nothing runs on a timer, and the one goroutine of a computation exists only
// while it runs (at most diskComputeBound). Plan 0022 reuses Read and Invalidate.

const (
	// DiskUseTTL is how long a complete answer is kept.
	DiskUseTTL = 60 * time.Second
	// diskComputeBound is the deadline of one computation: df (60 s), two walks (10 s each)
	// and slack.
	diskComputeBound = 90 * time.Second
	// journalDir is the system journal, fixed in code.
	journalDir = "/var/log/journal"
)

// Row keys of DiskUseOut.Rows.
const (
	RowData           = "data"
	RowBackups        = "backups"
	RowBuildCache     = "build_cache"
	RowAppKept        = "app_images_kept"
	RowAppNotKept     = "app_images_not_kept"
	RowOtherImages    = "other_images"
	RowOtherUnused    = "other_images_unused"
	RowContainers     = "containers"
	RowContainersStop = "containers_stopped"
	RowAppVolumes     = "app_volumes"
	RowOtherVolumes   = "other_volumes"
	RowOtherVolUnused = "other_volumes_unused"
	RowDockerCache    = "docker_build_cache"
	RowDockerCacheRec = "docker_build_cache_reclaimable"
	RowJournal        = "journal"
)

// DiskFsOut is the file system holding ServerDock's data.
type DiskFsOut struct {
	TotalBytes    uint64 `json:"total_bytes"`
	UsedBytes     uint64 `json:"used_bytes"`
	FreeBytes     uint64 `json:"free_bytes" doc:"bytes an unprivileged writer may use"`
	ReservedBytes uint64 `json:"reserved_bytes" doc:"free for root only (often 5 % on ext4)"`
}

// DiskRowOut is one line of the breakdown. A figure that could not be read is absent and
// says why in unknown_reason: never 0.
type DiskRowOut struct {
	Key              string `json:"key"`
	Of               string `json:"of,omitempty" doc:"a row that is part of another row (its key)"`
	Bytes            *int64 `json:"bytes,omitempty"`
	AtLeast          bool   `json:"at_least,omitempty" doc:"a walk hit its cap: bytes is a lower bound"`
	About            bool   `json:"about,omitempty" doc:"an estimate or an upper bound (Docker's sizes count shared layers)"`
	Reclaimable      *int64 `json:"reclaimable,omitempty" doc:"bytes ServerDock can free here (only ServerDock's own rows)"`
	UnknownReason    string `json:"unknown_reason,omitempty"`
	OnOtherDisk      bool   `json:"on_other_disk,omitempty" doc:"Docker's data root is on another file system than ServerDock's data"`
	UnknownVolumes   int    `json:"unknown_volumes,omitempty" doc:"volumes whose size Docker did not report (not counted in bytes)"`
	DockerFigureNote string `json:"note,omitempty"`
}

// DiskOtherOut is what is left of the used space after everything above.
type DiskOtherOut struct {
	Bytes         *int64 `json:"bytes,omitempty"`
	AtMost        bool   `json:"at_most,omitempty" doc:"a walk was capped, so the remainder is an upper bound"`
	UnknownReason string `json:"unknown_reason,omitempty"`
	Note          string `json:"note,omitempty"`
}

// DiskUseOut is the output of housekeeping.disk.
type DiskUseOut struct {
	SampledAt time.Time    `json:"sampled_at"`
	Complete  bool         `json:"complete" doc:"every source ended in a definite answer; an incomplete answer is kept for 15 seconds only"`
	Disk      *DiskFsOut   `json:"disk,omitempty"`
	Rows      []DiskRowOut `json:"rows"`
	Other     DiskOtherOut `json:"other"`
}

// DiskUseDeps are what DiskUse needs.
type DiskUseDeps struct {
	DB *store.Store
	// Data is DATA itself.
	Data string
	// Journal is the system journal's directory (default /var/log/journal).
	Journal string
	// InContainer: inside a container the paths are the container's, so the Fsid
	// comparison is skipped and Other is not worked out.
	InContainer bool
	// DockerRoot returns the daemon's data root as Docker sent it (dockerapi.Client.DataRoot).
	// It is used only for a statfs, never shown or returned.
	DockerRoot func(ctx context.Context) (string, error)
	// Usage reads /system/df as aggregates (agentops.Client.DiskUsage).
	Usage func(ctx context.Context) (agentops.DiskUsageResult, error)
	Probe DiskProbe
	Now   func() time.Time
}

type diskFlight struct {
	done    chan struct{}
	out     DiskUseOut
	gen     uint64    // the generation it started in: an Invalidate makes it stale
	started time.Time // a flight older than diskComputeBound + diskHungGrace is given up on
}

const (
	// diskHungGrace is how long past its own deadline a flight may run (a walk stuck on a
	// hung mount ignores the deadline) before a new caller starts another.
	diskHungGrace = 30 * time.Second
	// diskIncompleteTTL is how long an incomplete answer is kept, so that a caller cannot
	// trigger one recomputation after another while a source keeps failing.
	diskIncompleteTTL = 15 * time.Second
)

// DiskUse is the disk-use breakdown with its cache and single flight.
type DiskUse struct {
	DiskUseDeps

	mu   sync.Mutex // guards the fields below; never held across a read
	at   time.Time
	val  DiskUseOut
	have bool
	ttl  time.Duration // how long val is fresh: DiskUseTTL, or diskIncompleteTTL when incomplete
	gen  uint64        // bumped by Invalidate: a computation that started before it is not cached
	cur  *diskFlight
}

// NewDiskUse returns a DiskUse. It starts nothing.
func NewDiskUse(deps DiskUseDeps) *DiskUse {
	if deps.Probe == nil {
		deps.Probe = OSDiskProbe{}
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Journal == "" {
		deps.Journal = journalDir
	}
	return &DiskUse{DiskUseDeps: deps}
}

// Invalidate drops the cached answer (after a cleanup, a version delete or Empty build
// cache, whatever its outcome), so the next view shows the change. A computation that is
// running now is not cached either. A nil DiskUse does nothing.
func (d *DiskUse) Invalidate() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.gen++
	d.have = false
	d.mu.Unlock()
}

// CachedRow returns a row of the cached answer, for a figure that must not cost a read
// (Empty build cache says how much it freed).
func (d *DiskUse) CachedRow(key string) (DiskRowOut, bool) {
	if d == nil {
		return DiskRowOut{}, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.have || !d.val.Complete {
		return DiskRowOut{}, false
	}
	for _, r := range d.val.Rows {
		if r.Key == key {
			return r, true
		}
	}
	return DiskRowOut{}, false
}

func (d *DiskUse) fresh() (DiskUseOut, bool) {
	now := d.Now()
	// A clock that went backwards (at is in the future) reads again.
	if d.have && now.Sub(d.at) < d.ttl && !d.at.After(now) {
		return d.val, true
	}
	return DiskUseOut{}, false
}

// Read returns the breakdown: the cached complete answer, or the result of the one
// computation that is running (started now when none is). The computation runs on a
// detached context with its own deadline, so a caller that leaves does not cancel it for
// the others; every caller waits bounded by its own context.
func (d *DiskUse) Read(ctx context.Context) (DiskUseOut, error) {
	d.mu.Lock()
	if v, ok := d.fresh(); ok {
		d.mu.Unlock()
		return v, nil
	}
	f := d.cur
	// A flight from before an Invalidate would show what the cleanup changed as not yet
	// changed; a flight stuck past its deadline (a hung mount) is given up on.
	if f != nil && (f.gen != d.gen || d.Now().Sub(f.started) > diskComputeBound+diskHungGrace) {
		f = nil
	}
	if f == nil {
		f = &diskFlight{done: make(chan struct{}), gen: d.gen, started: d.Now()}
		d.cur = f
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diskComputeBound)
		go d.fly(cctx, cancel, f)
	}
	d.mu.Unlock()
	select {
	case <-f.done:
		return f.out, nil
	case <-ctx.Done():
		return DiskUseOut{}, actions.Unavailable("the disk use is still being read: try again in a moment")
	}
}

// fly runs one computation. A panic gives an incomplete answer: the waiters are always
// released and the flight is always cleared.
func (d *DiskUse) fly(ctx context.Context, cancel context.CancelFunc, f *diskFlight) {
	defer cancel()
	var out DiskUseOut
	func() {
		defer func() {
			if r := recover(); r != nil {
				out = DiskUseOut{SampledAt: d.Now(), Rows: []DiskRowOut{}, Complete: false}
			}
		}()
		out = d.compute(ctx)
	}()
	d.mu.Lock()
	if f.gen == d.gen {
		ttl := DiskUseTTL
		if !out.Complete {
			ttl = diskIncompleteTTL
		}
		d.at, d.val, d.have, d.ttl = out.SampledAt, out, true, ttl
	}
	if d.cur == f {
		d.cur = nil
	}
	f.out = out
	d.mu.Unlock()
	close(f.done)
}

// definitive: the source answered, even if the answer is "not readable" (a permission or a
// missing path). Anything else (a deadline, a cancel, Docker not answering) may be
// different next time, so the result is not kept.
func definitive(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist)
}

func i64(n int64) *int64 { return &n }

// compute reads every source once. Each source has its own deadline, and a failure marks
// only its own rows unknown.
func (d *DiskUse) compute(ctx context.Context) DiskUseOut {
	out := DiskUseOut{Rows: []DiskRowOut{}, Complete: true}
	incomplete := func(err error) {
		if !definitive(err) {
			out.Complete = false
		}
	}

	// The disk holding DATA.
	var dataFs FsInfo
	dataFsOK := false
	if fi, err := d.Probe.Statfs(d.Data); err == nil && fi.Frsize > 0 && fi.Blocks >= fi.Bfree && fi.Bfree >= fi.Bavail && fi.Blocks > 0 {
		dataFs, dataFsOK = fi, true
		out.Disk = &DiskFsOut{
			TotalBytes: fi.Blocks * fi.Frsize, UsedBytes: (fi.Blocks - fi.Bfree) * fi.Frsize,
			FreeBytes: fi.Bavail * fi.Frsize, ReservedBytes: (fi.Bfree - fi.Bavail) * fi.Frsize,
		}
	} else if err != nil {
		incomplete(err)
	}

	// ServerDock's data (and backups inside it).
	dataRes, dataErr := d.Probe.Walk(d.Data, walkMaxEntries, d.Now().Add(walkMaxTime), "backups")
	dataRow := DiskRowOut{Key: RowData}
	backups := DiskRowOut{Key: RowBackups, Of: RowData}
	if dataErr != nil {
		incomplete(dataErr)
		dataRow.UnknownReason = "not readable by ServerDock"
		backups.UnknownReason = dataRow.UnknownReason
	} else {
		dataRow.Bytes, dataRow.AtLeast = i64(dataRes.Bytes), dataRes.Capped
		backups.Bytes, backups.AtLeast = i64(dataRes.Sub), dataRes.Capped
		if dataRes.TimedOut {
			out.Complete = false
		}
	}
	out.Rows = append(out.Rows, dataRow, backups)

	// Docker: one /system/df.
	var du agentops.DiskUsageResult
	dockerOK := false
	if d.Usage != nil {
		var err error
		if du, err = d.Usage(ctx); err == nil {
			dockerOK = true
		} else {
			out.Complete = false // Docker not answering, or too slow: try again at the next request
		}
	}

	// Docker's data root: on this disk, another one, or not known.
	rootState, rootNote := d.dockerRootState(ctx, dataFs, dataFsOK)

	d.dockerRows(&out, du, dockerOK, rootState == rootOther, func() (map[string]bool, KeepSet, error) { return d.appImages(ctx) })

	// The system journal.
	jRow := DiskRowOut{Key: RowJournal}
	journalSubtract, journalElsewhere := false, false
	if d.InContainer {
		jRow.UnknownReason = "not readable by ServerDock" // the host's journal is not in a container's view
	} else if jRes, jErr := d.Probe.Walk(d.Journal, walkMaxEntries, d.Now().Add(walkMaxTime), ""); jErr != nil {
		incomplete(jErr)
		jRow.UnknownReason = "not readable by ServerDock"
	} else {
		jRow.Bytes, jRow.AtLeast = i64(jRes.Bytes), jRes.Capped
		if jRes.TimedOut {
			out.Complete = false
		}
		if fi, err := d.Probe.Statfs(d.Journal); err == nil && dataFsOK {
			journalSubtract = fi.Fsid == dataFs.Fsid
			journalElsewhere = !journalSubtract
		}
	}
	out.Rows = append(out.Rows, jRow)

	out.Other = d.other(out, dataFsOK, dataErr == nil, dataRes, journalSubtract, journalElsewhere, jRow, rootState, rootNote, dockerOK, du)
	if ctx.Err() != nil {
		out.Complete = false
	}
	out.SampledAt = d.Now().UTC()
	return out
}

// Where Docker's data root is, compared with DATA.
const (
	rootSame    = iota // the same file system: Docker's data is on this disk
	rootOther          // another file system
	rootUnknown        // could not tell (no root, an odd path, statfs failed, in a container)
	rootAmbig          // another Fsid with identical counts: btrfs subvolumes share a pool
)

func (d *DiskUse) dockerRootState(ctx context.Context, dataFs FsInfo, dataFsOK bool) (int, string) {
	if d.InContainer || d.DockerRoot == nil || !dataFsOK {
		return rootUnknown, "could not tell whether Docker's data is on this disk"
	}
	raw, err := d.DockerRoot(ctx)
	if err != nil || raw == "" || !filepath.IsAbs(raw) || filepath.Clean(raw) != raw {
		return rootUnknown, "could not tell whether Docker's data is on this disk"
	}
	fi, err := d.Probe.Statfs(raw)
	if err != nil {
		return rootUnknown, "could not tell whether Docker's data is on this disk"
	}
	switch {
	case fi.Fsid == dataFs.Fsid:
		return rootSame, ""
	case fi.Blocks == dataFs.Blocks && fi.Bfree == dataFs.Bfree:
		return rootAmbig, "Docker's data may share this disk (btrfs subvolumes)"
	}
	return rootOther, ""
}

// appImages is what ServerDock pulled (managed_images) and the keep set, of this server.
func (d *DiskUse) appImages(ctx context.Context) (map[string]bool, KeepSet, error) {
	if d.DB == nil {
		return nil, nil, errors.New("no database")
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT image_id FROM managed_images`)
	if err != nil {
		return nil, nil, err
	}
	managed := map[string]bool{}
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			managed[id] = true
		}
	}
	_ = rows.Close()
	keep, err := keepSet(ctx, d.DB.R)
	return managed, keep, err
}

// dockerRows adds the rows that come from /system/df and the managed image tables.
func (d *DiskUse) dockerRows(out *DiskUseOut, du agentops.DiskUsageResult, ok, otherDisk bool, apps func() (map[string]bool, KeepSet, error)) {
	unk := func(key, of string) DiskRowOut {
		return DiskRowOut{Key: key, Of: of, UnknownReason: "Docker did not answer", OnOtherDisk: otherDisk}
	}
	if !ok {
		for _, k := range [][2]string{{RowBuildCache, ""}, {RowAppKept, ""}, {RowAppNotKept, ""}, {RowOtherImages, ""}, {RowOtherUnused, RowOtherImages},
			{RowContainers, ""}, {RowContainersStop, RowContainers}, {RowAppVolumes, ""}, {RowOtherVolumes, ""}, {RowOtherVolUnused, RowOtherVolumes},
			{RowDockerCache, ""}, {RowDockerCacheRec, RowDockerCache}} {
			out.Rows = append(out.Rows, unk(k[0], k[1]))
		}
		return
	}
	// ServerDock's build cache volume: the one thing here ServerDock can empty.
	cache := DiskRowOut{Key: RowBuildCache, OnOtherDisk: otherDisk}
	if v := du.BuildCacheVolume; v.Count == 0 {
		cache.Bytes, cache.Reclaimable = i64(0), i64(0)
	} else if v.Unknown > 0 {
		cache.UnknownReason = "size not reported"
	} else {
		cache.Bytes, cache.Reclaimable = i64(v.Size), i64(v.Size)
	}
	out.Rows = append(out.Rows, cache)

	// App images: those ServerDock brought, split by the keep set.
	managed, keep, kerr := apps()
	if kerr != nil {
		out.Complete = false
		out.Rows = append(out.Rows, unk(RowAppKept, ""), unk(RowAppNotKept, ""))
	} else {
		var kept, notKept, other, otherUnused int64
		for _, im := range du.Images {
			switch {
			case managed[im.ID] && keep.Kept(im.ID):
				kept += im.Size
			case managed[im.ID]:
				notKept += im.Size
			default:
				other += im.Size
				if im.Containers == 0 && im.SharedSize >= 0 {
					otherUnused += max(im.Size-im.SharedSize, 0)
				}
			}
		}
		trunc := du.ImagesTruncated
		out.Rows = append(out.Rows,
			DiskRowOut{Key: RowAppKept, Bytes: i64(kept), About: true, AtLeast: trunc, OnOtherDisk: otherDisk},
			DiskRowOut{Key: RowAppNotKept, Bytes: i64(notKept), About: true, AtLeast: trunc, Reclaimable: i64(notKept), OnOtherDisk: otherDisk},
			DiskRowOut{Key: RowOtherImages, Bytes: i64(other), About: true, AtLeast: trunc, OnOtherDisk: otherDisk},
			DiskRowOut{Key: RowOtherUnused, Of: RowOtherImages, Bytes: i64(otherUnused), About: true, AtLeast: trunc, OnOtherDisk: otherDisk})
	}
	// Containers' own files (this install's and the rest).
	cs := du.OurContainers.SizeRw + du.OtherContainers.SizeRw
	cu := du.OurContainers.Unknown + du.OtherContainers.Unknown
	cr := DiskRowOut{Key: RowContainers, Bytes: i64(cs), AtLeast: cu > 0, OnOtherDisk: otherDisk}
	out.Rows = append(out.Rows, cr, DiskRowOut{Key: RowContainersStop, Of: RowContainers,
		Bytes: i64(du.OurContainers.StoppedSizeRw + du.OtherContainers.StoppedSizeRw), AtLeast: cu > 0, OnOtherDisk: otherDisk})
	// Volumes: this install's apps (the cache volume apart) and everyone else's.
	out.Rows = append(out.Rows,
		DiskRowOut{Key: RowAppVolumes, Bytes: i64(du.OurVolumes.Size), AtLeast: du.OurVolumes.Unknown > 0, UnknownVolumes: du.OurVolumes.Unknown, OnOtherDisk: otherDisk},
		DiskRowOut{Key: RowOtherVolumes, Bytes: i64(du.OtherVolumes.Size), AtLeast: du.OtherVolumes.Unknown > 0, UnknownVolumes: du.OtherVolumes.Unknown, OnOtherDisk: otherDisk},
		DiskRowOut{Key: RowOtherVolUnused, Of: RowOtherVolumes, Bytes: i64(du.OtherVolumes.Unused), AtLeast: du.OtherVolumes.Unknown > 0, OnOtherDisk: otherDisk})
	// Docker's own build cache: shown, never pruned.
	out.Rows = append(out.Rows,
		DiskRowOut{Key: RowDockerCache, Bytes: i64(du.BuildCache.Total), OnOtherDisk: otherDisk},
		DiskRowOut{Key: RowDockerCacheRec, Of: RowDockerCache, Bytes: i64(du.BuildCache.Reclaimable), OnOtherDisk: otherDisk})
}

// other works out what the disk's used space holds beyond everything above, honestly: it
// is a remainder, so it is only given when every part of the subtraction is known.
func (d *DiskUse) other(out DiskUseOut, diskOK, dataOK bool, dataRes WalkResult, journalSubtract, journalElsewhere bool, jRow DiskRowOut, rootState int, rootNote string, dockerOK bool, du agentops.DiskUsageResult) DiskOtherOut {
	notWorked := func(why string) DiskOtherOut { return DiskOtherOut{UnknownReason: "Not worked out: " + why} }
	switch {
	case out.Disk == nil || !diskOK:
		return notWorked("the disk could not be read")
	case !dataOK:
		return notWorked("ServerDock's data could not be read")
	case rootState == rootUnknown:
		return notWorked(rootNote)
	case rootState == rootAmbig:
		return notWorked(rootNote)
	}
	used := int64(out.Disk.UsedBytes)
	rest := used - dataRes.Bytes
	atMost := dataRes.Capped
	note := ""
	if dataRes.Capped {
		note = "ServerDock's data was not fully counted"
	}
	if rootState == rootSame {
		if !dockerOK {
			return notWorked("Docker's figures are unknown")
		}
		if du.LayersSize < 0 {
			return notWorked("the size of Docker's images is unknown")
		}
		if du.BuildCacheVolume.Unknown > 0 || du.OurVolumes.Unknown > 0 || du.OtherVolumes.Unknown > 0 || du.OurContainers.Unknown > 0 || du.OtherContainers.Unknown > 0 {
			return notWorked("some Docker sizes are unknown")
		}
		docker := du.LayersSize + du.OurContainers.SizeRw + du.OtherContainers.SizeRw +
			du.BuildCacheVolume.Size + du.OurVolumes.Size + du.OtherVolumes.Size + du.BuildCache.Total
		rest -= docker
	}
	if journalSubtract && jRow.Bytes != nil {
		rest -= *jRow.Bytes
		if jRow.AtLeast {
			atMost = true
			if note == "" {
				note = "the system journal was not fully counted"
			}
		}
	} else if !journalElsewhere { // unreadable, or not known to be elsewhere: it may be in this remainder
		if note == "" {
			note = "includes the system journal"
		} else {
			note += "; includes the system journal"
		}
	}
	if rest < 0 {
		if -rest <= used/100 {
			rest = 0
		} else if atMost {
			return notWorked("the walk was capped and Docker's figures do not add up")
		} else {
			return notWorked("Docker's figures do not add up on this host")
		}
	}
	return DiskOtherOut{Bytes: i64(rest), AtMost: atMost, Note: note}
}
