package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Housekeeping (plan 0011 steps 3 and 4, M8): disk cleanup of old images and the build
// cache, the "update available" digest check, and the daily run that does both.
//
// The daily run has NO timer of its own: its three parts are tasks of M7b's daily
// housekeeping system job (internal/housekeeping, one queued row on the scheduler's
// timer; Phase 1 integration). CertificatesTask runs first and opens the run's
// summary; CleanupTask and UpdatesTask each honour their own switch
// (housekeeping.set) and report "skipped" when it is off.
// Housekeeping rules (plan 0011 D11 to D14).
const (
	// KeepRollbacks is the default and the maximum of a service's "versions kept"
	// (services.keep_versions, 1 to 10; plan 0019): cleanup keeps the live version and
	// that many newest other versions (one image is one version), besides any image a
	// queued or running deploy uses.
	KeepRollbacks = 10
	// HousekeepingEvery is the daily run's period.
	HousekeepingEvery = 24 * time.Hour
	// UpdateCheckMinGap: an on-demand check skips a service checked less than a minute ago.
	UpdateCheckMinGap = time.Minute

	metaAutoCleanup = "housekeeping.auto_cleanup"
	metaUpdateCheck = "housekeeping.update_check"
	metaLastRun     = "housekeeping.last_run"
)

// CleanupReason is the written reason the daily run may remove images unattended
// (docs/security-unattended.md, "Unattended destructive actions").
const CleanupReason = "daily housekeeping: remove images that only ServerDock pulled, that no live, queued, running or kept rollback version (each service's Versions kept setting) uses (never forced)"

// UpdateCheckReason is the reason the daily run may ask registries for digests.
const UpdateCheckReason = "daily housekeeping: ask registries whether a service's image tag points at a newer image, and list the tags of services with an auto-update policy (nothing is pulled or deployed)"

// HousekeepingOps is what housekeeping asks of the agent: *agentops.Client.
type HousekeepingOps interface {
	ImageList(ctx context.Context) (agentops.ImageListResult, error)
	ImageRemove(ctx context.Context, imageID string) error
	ImageDistribution(ctx context.Context, ref, auth string) (string, error)
	ImageInspect(ctx context.Context, refOrID string, byID bool) (agentops.ImageInfo, error)
}

// Housekeeping holds the cleanup, the update check and the daily run.
type Housekeeping struct {
	DB  *store.Store
	Ops HousekeepingOps
	// Servers reaches the enrolled servers and Gate is the df gate (plan 0046 C); nil: only
	// this server is cleaned.
	Servers    ServerLeases
	Gate       *DFGate
	Registries PullAuther
	Log        *slog.Logger
	Now        func() time.Time
	// Run invokes an action as the system actor (the daily run): *actions.SystemInvoker.
	Run ActionRunner
	// Hooks are plan 0042's (the automatic updates queue deploys).
	Hooks *DataHooks
	// Daily, if set, is called by each daily run before the cleanup and the update check
	// (the certificate check and the alert pruning, wired by the server).
	Daily func(ctx context.Context)
	// SignBudget is internalCADaily's time per server; zero means signBudget.
	SignBudget time.Duration
	// ServerCerts, if set, is the servers' certificate part of the daily run (plan 0033): it clears
	// unused renewals, warns, and renews what is due, and returns one sentence for the summary.
	ServerCerts func(ctx context.Context) string
	// DNS is the DNS provider side (plan 0041) for the daily retries; nil does nothing.
	DNS *DNS
	// SiteCerts asks another server for its certificates (the daily task of plan 0041).
	SiteCerts ServerCertStatus
	// Guard reaches the request logs of every server (plan 0040) for their daily prune, and
	// queues the downloads of network data that are due.
	Guard *GuardDeps
	// Notice, if set, reports a daily outcome worth an alert (a failed cleanup, updates).
	Notice func(kind, key, title, detail string)
	// Tags lists a repository's tags for the services with an auto-update policy
	// (*registry.Client). Nil: no tag is listed (only same-tag rebuilds are found).
	Tags TagLister
	// AutoUpdate is where the auto-update code sends alerts and audit rows (plan 0021).
	AutoUpdate *autoupdate.Hub
	// Backups takes the backup before an automatic update (*backup.Runner); Sched queues
	// the autoupdate job (*jobs.Scheduler); Queue queues the update's deploy as the system
	// (*jobs.Scheduler's store). Nil: automatic updates are not applied.
	Backups AutoUpdateBackups
	Sched   SystemQueue
	Queue   AutoUpdateQueue
	// Resolve, if set, closes the alert with that key (a cleanup that worked, an update
	// check that finds nothing).
	Resolve func(key string)

	// Disk, if set, is the disk-use breakdown (housekeeping.disk). A cleanup drops its
	// cached answer when it ends, whatever the outcome.
	Disk *DiskUse

	// removing serializes the removals: cleanup.run, (plan 0019 D4) services.remove_versions
	// and (plan 0022) docker.prune never interleave. It is a one-slot semaphore so a caller
	// can TryLock it or wait for it bounded by a context (lockRemovals is the one place).
	removing     chan struct{}
	removingOnce sync.Once // the channel is made on first use: the struct is built as a literal

	// OnRemoved, if set, runs when a removal ends (cleanup.run, services.remove_versions,
	// docker.prune's own path): the Docker page drops its cached answers there.
	OnRemoved func()

	mu sync.Mutex
	// disks is the last complete disk use of each enrolled server; diskGen counts removals.
	disks   map[string]serverDiskAnswer
	diskGen int
	// lastServer is where the last daily run of the enrolled servers got to.
	lastServer string
	parts      []string // the summary of the daily run under way
	ok         bool
	// asked is how each server answered the certificate check of this run, so that
	// SiteCertsTask does not ask it again.
	asked map[string]error
}

// DailyCertStatus is SiteCerts for the daily certificate check, noting how the server answered.
func (h *Housekeeping) DailyCertStatus(ctx context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error) {
	sts, err := h.SiteCerts(ctx, server, hosts)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.asked == nil {
		h.asked = map[string]error{}
	}
	h.asked[server] = err
	return sts, err
}

// takeAsked is what DailyCertStatus noted for server, once.
func (h *Housekeeping) takeAsked(server string) (error, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	err, ok := h.asked[server]
	delete(h.asked, server)
	return err, ok
}

func (h *Housekeeping) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Housekeeping) log() *slog.Logger {
	if h.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return h.Log
}

// ---- settings ----

func (h *Housekeeping) metaGet(ctx context.Context, key string) (string, bool) {
	var v string
	if err := h.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

func (h *Housekeeping) metaSet(ctx context.Context, tx *sql.Tx, key, value string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// flag reads an on/off setting; absent means on (both default on).
func (h *Housekeeping) flag(ctx context.Context, key string) bool {
	v, ok := h.metaGet(ctx, key)
	return !ok || v != "0"
}

// lastRun is the recorded outcome of the daily run.
type lastRun struct {
	At      int64  `json:"at"`
	Summary string `json:"summary"`
	OK      bool   `json:"ok"`
}

// ---- the daily run (tasks of the housekeeping job) ----

// note adds one part to the summary of the daily run under way and records it, so
// housekeeping.status shows what the last run did.
func (h *Housekeeping) note(ctx context.Context, part string, ok bool) {
	h.mu.Lock()
	h.parts = append(h.parts, part)
	h.ok = h.ok && ok
	lr := lastRun{At: h.now().Unix(), Summary: joinParts(h.parts), OK: h.ok}
	h.mu.Unlock()
	b, _ := json.Marshal(lr)
	if err := h.DB.WriteTx(ctx, func(tx *sql.Tx) error { return h.metaSet(ctx, tx, metaLastRun, string(b)) }); err != nil {
		h.log().Warn("housekeeping: the daily run's outcome was not recorded", "err", err.Error())
	}
}

// joinParts makes one sentence of the daily run's parts: each part's own full stop is
// dropped, the parts are joined with "; ", and the whole starts with a capital and
// ends with one full stop ("Nothing to remove; no image updates available.").
func joinParts(parts []string) string {
	var kept []string
	for _, p := range parts {
		if p = strings.TrimRight(strings.TrimSpace(p), "."); p != "" {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	s := strings.Join(kept, "; ")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

// plural is "1 image" or "3 images".
func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// CertificatesTask opens a daily run: the certificate expiry check and the pruning of
// old alert rows (Daily). It is the first M8 task of the housekeeping job.
func (h *Housekeeping) CertificatesTask(ctx context.Context) (string, error) {
	h.mu.Lock()
	h.parts, h.ok, h.asked = nil, true, nil
	h.mu.Unlock()
	if h.Daily != nil {
		h.Daily(ctx)
	}
	if h.Guard != nil {
		h.Guard.NetdataDaily(ctx) // plan 0040: queue what is due
	}
	summary := "Certificate expiry checked; old alerts pruned."
	if h.ServerCerts != nil {
		if more := h.ServerCerts(ctx); more != "" {
			summary += " " + strings.ToUpper(more[:1]) + more[1:] + "."
		}
	}
	return summary, nil
}

// CleanupTask runs cleanup.run as the system when automatic cleanup is on; off, it is
// skipped (housekeeping.ErrSkipped). The connected enrolled servers follow this one.
func (h *Housekeeping) CleanupTask(ctx context.Context) (string, error) {
	if !h.flag(ctx, metaAutoCleanup) || h.Run == nil {
		h.note(ctx, "automatic cleanup is off", true)
		return "Automatic cleanup is off.", housekeeping.ErrSkipped
	}
	res, err := h.Run.Invoke(ctx, "cleanup.run", json.RawMessage(`{}`), actions.Options{})
	if err == nil || !errors.Is(err, actions.ErrConflict) {
		defer h.cleanupServers(ctx)
	}
	if err != nil && errors.Is(err, actions.ErrConflict) && strings.Contains(err.Error(), RemovalBusy) {
		// Another removal holds the slot: the daily run does not wait for it. Not a failure,
		// so no alert; written on a context a shutdown cannot cancel.
		h.note(context.WithoutCancel(ctx), SkippedRemoval, true)
		return SkippedRemoval, housekeeping.ErrSkipped
	}
	if err != nil {
		msg := "cleanup failed: " + agent.CleanText(err.Error(), 200)
		h.note(ctx, msg, false)
		if h.Notice != nil {
			h.Notice("cleanup_failed", "cleanup_failed", "Disk cleanup failed", "The daily disk cleanup did not finish: "+agent.CleanText(err.Error(), 200))
		}
		return msg, err
	}
	summary, ok := "", true
	if o, isOut := res.Out.(CleanupOut); isOut {
		summary = o.Summary
		// Images removed but not recorded: the run did its work, but a rollback may show
		// Ready for them until the next cleanup records them.
		ok = o.Unrecorded == 0
	}
	h.note(ctx, summary, ok)
	// A run that was skipped (a deploy was busy) did not prove the cleanup works.
	skipped := false
	if o, isOut := res.Out.(CleanupOut); isOut {
		skipped = o.Skipped != ""
	}
	if h.Resolve != nil && !skipped {
		h.Resolve("cleanup_failed")
	}
	return summary, nil
}

// UpdatesTask runs updates.check as the system when the daily image update check is
// on; off, it is skipped (housekeeping.ErrSkipped).
func (h *Housekeeping) UpdatesTask(ctx context.Context) (string, error) {
	if !h.flag(ctx, metaUpdateCheck) || h.Run == nil {
		h.note(ctx, "update check is off", true)
		return "The image update check is off.", housekeeping.ErrSkipped
	}
	res, err := h.Run.Invoke(ctx, "updates.check", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		h.note(ctx, "update check failed", false)
		return "update check failed", err
	}
	o, _ := res.Out.(UpdatesOut)
	n := 0
	var names []string
	for _, u := range o.Services {
		if u.State == UpdateAvailable {
			n++
			names = append(names, u.Service)
		}
	}
	// A service whose policy is on is not listed in the notice: it is summed up.
	auto := 0
	var manual []string
	onPolicy := map[string]bool{}
	for _, u := range o.Services {
		if u.Policy != nil {
			onPolicy[u.Service] = true
		}
	}
	for _, name := range names {
		if onPolicy[name] {
			auto++
		} else {
			manual = append(manual, name)
		}
	}
	// Auto-update candidates count too (a newer tag is an update the policy will apply).
	for _, u := range o.Services {
		if u.Policy != nil && u.Candidate != nil && u.Candidate.Ref != "" && u.State != UpdateAvailable {
			auto++
		}
	}
	msg := plural(n, "image update", "image updates") + " available"
	if n == 0 {
		msg = "no image updates available"
	}
	if auto > 0 {
		msg += fmt.Sprintf("; %d will update automatically", auto)
	}
	h.note(ctx, msg, true)
	if len(manual) == 0 && auto == 0 && h.Resolve != nil {
		h.Resolve("update_available")
	}
	if (len(manual) > 0 || auto > 0) && h.Notice != nil {
		detail := ""
		if len(manual) > 0 {
			detail = "A newer image is published for: " + strings.Join(manual, ", ") + ". Redeploy it when you are ready, or turn on auto-update for it."
		}
		if auto > 0 {
			if detail != "" {
				detail += " "
			}
			detail += fmt.Sprintf("%d will update automatically in their windows.", auto)
		}
		h.Notice("update_available", "update_available", fmt.Sprintf("Image updates available (%d)", len(manual)+auto), detail)
	}
	return msg, nil
}

// ---- disk cleanup ----

// CleanupImage is one image cleanup would remove (or did).
type CleanupImage struct {
	ID      string   `json:"id"`
	Refs    []string `json:"refs" doc:"its tags, or the reference ServerDock pulled it as"`
	Size    int64    `json:"size" doc:"bytes; layers shared with kept images are not freed, so the total is an upper bound"`
	Created string   `json:"created,omitempty"`
	Outcome string   `json:"outcome,omitempty" doc:"run only: removed, removed_unrecorded (removed, but the record that its rollback is gone could not be written), in_use (a container uses it: kept) or gone; absent: not removed, and summary or skipped says why"`
}

// CleanupOut is the output of cleanup.preview and cleanup.run.
type CleanupOut struct {
	Images      []CleanupImage `json:"images"`
	ImagesBytes int64          `json:"images_bytes" doc:"the sizes added up (an upper bound)"`
	Kept        int            `json:"kept" doc:"images ServerDock pulled that are kept (live, queued, running or kept rollback versions: each service's Versions kept setting)"`
	// Unrecorded counts images Docker removed whose removal could not be recorded.
	Unrecorded int    `json:"unrecorded,omitempty" doc:"run only: images that were removed but whose removal could not be recorded; their rollback may show Ready until the next cleanup records them"`
	Skipped    string `json:"skipped,omitempty" doc:"why images were not touched (a deploy is queued or running)"`
	Summary    string `json:"summary"`
}

// CleanupIn is the input of cleanup.preview and cleanup.run (the rules decide what goes).
type CleanupIn struct {
	Server string `json:"server,omitempty" doc:"an enrolled server; absent: this server"`
}

// Validate implements actions.Validator.
func (in CleanupIn) Validate() error { return ValidServerName(in.Server) }

// DiskIn is the input of housekeeping.disk.
type DiskIn struct {
	Server string `json:"server,omitempty" doc:"an enrolled server; absent: this server"`
}

// Validate implements actions.Validator.
func (in DiskIn) Validate() error { return ValidServerName(in.Server) }

// planState is what plan read besides the images to remove: the repair pass of
// cleanup.run uses it. plan itself writes nothing.
type planState struct {
	// managed are the managed_images ids, read BEFORE the image list: an image recorded
	// after the list was read is never in this set.
	managed map[string]string
	listed  map[string]bool
	// listOK: the list was read and was not cut (a cut list proves nothing about an
	// image that is missing from it).
	listOK bool
	// keep is the keep set read with it: a live image missing from the list means the list
	// is not to be trusted (a containerd image store, a daemon that answered half).
	keep KeepSet
	// listedAt is when the list was asked for (the store's time format): a deploy created
	// after it may have put an image back.
	listedAt string
	// remove takes one image and mark records it; release ends the server's lease.
	remove  func(ctx context.Context, id string) error
	mark    func(ctx context.Context, id string) error
	release func()
	// there asks an enrolled server whether it has an image its list does not show.
	there func(ctx context.Context, id string) bool
}

// busySQL counts the service jobs that make image removal unsafe. A scheduled backup counts
// only while it runs: with a schedule the next one is always queued, often for tomorrow, and
// counting it would switch the clean-up off for good.
const busySQL = `SELECT count(*) FROM jobs WHERE state IN ('queued', 'running') AND lock_key LIKE 'service:%'
	AND NOT (state = 'queued' AND kind IN ('` + jobs.KindBackupScheduled + `', '` + jobs.KindVolumeBackupScheduled + `'))`

// busyQuerier is *sql.DB or *sql.Tx.
type busyQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// busyJobs is the one busy rule (plan 0019 R4): queued or running work of any service, except a
// scheduled backup that waits for its time.
func busyJobs(ctx context.Context, q busyQuerier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, busySQL).Scan(&n)
	return n, err
}

// agentAnswered reports that the agent said the op failed. Without that (the connection is gone,
// or the op ran out of time) Docker may have done it.
func agentAnswered(err error) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code != agent.CodeTimeout && oe.Code != agent.CodeStalled && oe.Code != agent.CodeCancelled
}

// RemovalBusy is the 409 text of a removal that finds another one running.
const RemovalBusy = "a cleanup or another removal is running; try again when it ends"

// LockRemovals serializes the removals (cleanup.run, services.remove_versions, docker.prune).
// It is the one place that knows how. A user-run removal (wait false) does not wait: a prune
// can hold the slot for up to 10 minutes, so a busy slot is a 409. The daily housekeeping job
// (wait true) waits, bounded by its own context: when that ends first the error is ctx's and
// the caller skips its work.
func (h *Housekeeping) LockRemovals(ctx context.Context, wait bool) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	h.removingOnce.Do(func() { h.removing = make(chan struct{}, 1) })
	release := func() { <-h.removing }
	if !wait {
		select {
		case h.removing <- struct{}{}:
			return release, nil
		default:
			return nil, actions.Conflict("%s", RemovalBusy)
		}
	}
	select {
	case h.removing <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// removed is what every removal runs when it ends: the disk-use answer and the Docker
// page's caches are stale then.
func (h *Housekeeping) removed() {
	h.Disk.Invalidate()
	h.mu.Lock()
	h.disks, h.diskGen = nil, h.diskGen+1
	h.mu.Unlock()
	if h.OnRemoved != nil {
		h.OnRemoved()
	}
}

// Busy counts the queued or running service jobs (the one busy rule, plan 0019 R4).
func (h *Housekeeping) Busy(ctx context.Context) (int, error) { return busyJobs(ctx, h.DB.R) }

// MarkRemoved records that an image is gone (docker.prune removed it): its deploy rows get
// image_removed_at and its managed_images row goes, on a detached context.
func (h *Housekeeping) MarkRemoved(ctx context.Context, imageID string) error {
	return h.markRemoved(ctx, imageID)
}

// ManagedImages reads managed_images: image id to the reference ServerDock pulled it by.
// It is the one query of that table (readImages, the Docker page's classifier).
func ManagedImages(ctx context.Context, q keepQuerier) (map[string]string, error) {
	out := map[string]string{}
	mr, err := q.QueryContext(ctx, `SELECT image_id, ref FROM managed_images`)
	if err != nil {
		return nil, err
	}
	for mr.Next() {
		var id, ref string
		if mr.Scan(&id, &ref) == nil {
			out[id] = ref
		}
	}
	if err := mr.Close(); err != nil {
		return nil, err
	}
	return out, nil
}

// readImages reads managed_images and THEN the image list, in that order, in one place:
// an image recorded after the list was read is never in the managed set.
func (h *Housekeeping) readImages(ctx context.Context) (planState, agentops.ImageListResult, error) {
	var ps planState
	managed, err := ManagedImages(ctx, h.DB.R)
	if err != nil {
		return ps, agentops.ImageListResult{}, err
	}
	ps.managed = managed
	ps.listedAt = jobs.FormatTime(h.now())
	list, err := h.Ops.ImageList(ctx)
	if err != nil {
		return ps, list, actions.Unavailable("the image list could not be read from Docker")
	}
	ps.listed = make(map[string]bool, len(list.Images))
	ps.listOK = !list.Truncated
	for _, img := range list.Images {
		ps.listed[img.ID] = true
	}
	return ps, list, nil
}

// plan works out what cleanup would remove. It reads only (cleanup.preview shares it).
func (h *Housekeeping) plan(ctx context.Context, server string) (CleanupOut, planState, error) {
	if server != "" {
		return h.planServer(ctx, server)
	}
	out := CleanupOut{Images: []CleanupImage{}}
	ps := planState{release: func() {}}
	if h.Ops == nil {
		return out, ps, actions.Unavailable("disk cleanup needs the local agent")
	}
	busy, err := busyJobs(ctx, h.DB.R)
	if err != nil {
		return out, ps, err
	}
	if busy > 0 {
		out.Skipped = "a deploy, restart or delete is queued or running: images are left alone until it ends"
		return out, ps, nil
	}
	keep, err := keepSet(ctx, h.DB.R)
	if err != nil {
		return out, ps, err
	}
	ps, list, err := h.readImages(ctx)
	ps.release, ps.remove, ps.mark = func() {}, h.Ops.ImageRemove, h.markRemoved
	if err != nil {
		return out, ps, err
	}
	ps.keep = keep
	for _, img := range list.Images {
		ref, ours := ps.managed[img.ID]
		if !ours {
			continue // never an image ServerDock did not pull
		}
		if keep.Kept(img.ID) {
			out.Kept++
			continue
		}
		ci := CleanupImage{ID: img.ID, Refs: img.RepoTags, Size: img.Size}
		if len(ci.Refs) == 0 && ref != "" {
			ci.Refs = []string{ref}
		}
		if ci.Refs == nil {
			ci.Refs = []string{}
		}
		if img.Created > 0 {
			ci.Created = time.Unix(img.Created, 0).UTC().Format(time.RFC3339)
		}
		out.Images = append(out.Images, ci)
		out.ImagesBytes += img.Size
	}
	return out, ps, nil
}

// markRemoved records that ServerDock removed an image (or found it gone) on this server:
// every deploy row of the image here (not on an enrolled server, whose Docker is another
// one) gets image_removed_at, and its managed_images row goes, in one
// transaction. It runs on a detached context with a 5 s bound, so a request that was
// cancelled after Docker removed the image still records it (plan 0019 R3). The error is
// returned: a caller must never drop it.
func (h *Housekeeping) markRemoved(ctx context.Context, imageID string) error {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	at := h.now().Unix()
	return h.DB.WriteTx(wctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(wctx, `UPDATE deploys SET image_removed_at = ? WHERE image_id = ? AND image_removed_at IS NULL AND server_name IS NULL`, at, imageID); err != nil {
			return err
		}
		_, err := tx.ExecContext(wctx, `DELETE FROM managed_images WHERE image_id = ?`, imageID)
		return err
	})
}

// repairResult is what one repair pass did.
type repairResult struct {
	marked, failed int
	// incomplete: the pass did not run because Docker's image list looks incomplete.
	incomplete bool
	// stopped: a deploy started during the pass, so it ended early.
	stopped bool
}

// repairIncompleteNote is said in the summary when the repair was skipped.
const repairIncompleteNote = "repair skipped: Docker's image list looks incomplete"

// errRepairBusy ends a repair when a job appeared.
var errRepairBusy = errors.New("a job started")

// listIncomplete: a cut list, or a live image that the list does not show. A live image is
// running (or was just), so a list without it is wrong, not the image: with a containerd
// image store, or a daemon that answered half, every image would look removed.
func (ps planState) listIncomplete() bool {
	if !ps.listOK {
		return true
	}
	for id, w := range ps.keep {
		if w.Live && !ps.listed[id] {
			return true
		}
	}
	return false
}

// markRepair records an image that Docker no longer lists. It writes the mark, and drops
// the managed_images row when no deploy references the image (a built image whose deploy
// never ran has no deploy to carry the mark; plan 0026 D). It runs only when no job is queued or running (checked inside the
// transaction) and only when no deploy of the image was created since the list was read.
// It reports whether any row changed.
func (h *Housekeeping) markRepair(ctx context.Context, ps planState, imageID string) (bool, error) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	changed := false
	err := h.DB.WriteTx(wctx, func(tx *sql.Tx) error {
		n, err := busyJobs(wctx, tx)
		if err != nil {
			return err
		}
		if n > 0 {
			return errRepairBusy
		}
		res, err := tx.ExecContext(wctx, `UPDATE deploys SET image_removed_at = ? WHERE image_id = ? AND image_removed_at IS NULL AND server_name IS NULL
			AND NOT EXISTS (SELECT 1 FROM deploys d2 WHERE d2.image_id = ? AND d2.server_name IS NULL AND d2.created_at >= ?)`, h.now().Unix(), imageID, imageID, ps.listedAt)
		if err != nil {
			return err
		}
		c, _ := res.RowsAffected()
		changed = c > 0
		_, err = tx.ExecContext(wctx, `DELETE FROM managed_images WHERE image_id = ? AND NOT EXISTS (SELECT 1 FROM deploys WHERE image_id = ? AND server_name IS NULL)`, imageID, imageID)
		return err
	})
	return changed, err
}

// repairRemoved marks every managed image that Docker no longer lists: it is not on this
// server, whoever removed it. It also repairs an earlier removed_unrecorded. Only
// cleanup.run and services.remove_versions call it, under the removals lock and after the
// busy check passed; plan and cleanup.preview never do. It does nothing when the list is
// cut or looks incomplete (see listIncomplete).
func (h *Housekeeping) repairRemoved(ctx context.Context, ps planState) repairResult {
	var r repairResult
	if ps.listIncomplete() {
		r.incomplete = true
		return r
	}
	ids := make([]string, 0)
	for id := range ps.managed {
		if !ps.listed[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		changed, err := h.markRepair(ctx, ps, id)
		if errors.Is(err, errRepairBusy) {
			r.stopped = true
			return r
		}
		if err != nil {
			h.log().Warn("housekeeping: an image missing from Docker could not be recorded as removed", "image", shortImageID(id), "err", agent.CleanText(err.Error(), 200))
			r.failed++
			continue
		}
		if changed {
			r.marked++
		}
	}
	return r
}

func sizeText(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KiB", float64(b)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", b)
}

func (h *Housekeeping) preview(ctx context.Context, server string) (CleanupOut, error) {
	out, ps, err := h.plan(ctx, server)
	defer ps.release()
	if err != nil {
		return out, err
	}
	if len(out.Images) == 0 {
		out.Summary = "Nothing to remove."
		return out, nil
	}
	out.Summary = fmt.Sprintf("%s, up to %s would be removed.", plural(len(out.Images), "old image", "old images"), sizeText(out.ImagesBytes))
	return out, nil
}

// SkippedRemoval is what the daily run records when it could not take the removal slot.
const SkippedRemoval = "skipped: a removal was running"

// run removes what the plan lists.
func (h *Housekeeping) run(ctx context.Context, server string) (CleanupOut, error) {
	// Never waits, for a user or for the daily job: a prune can hold the slot for minutes.
	unlock, err := h.LockRemovals(ctx, false)
	if err != nil {
		return CleanupOut{Images: []CleanupImage{}}, err
	}
	defer unlock()
	defer h.removed()
	if server != "" { // one slow server must not keep the removal slot
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, serverRemovalBound)
		defer cancel()
	}
	out, ps, err := h.plan(ctx, server)
	defer ps.release()
	if err != nil {
		return out, err
	}
	planSkipped := out.Skipped != ""
	// The repair comes first, right after the plan: what it records is already true, and a
	// later failure of a removal must not lose it.
	var rep repairResult
	if !planSkipped {
		if server == "" {
			rep = h.repairRemoved(ctx, ps)
		} else {
			rep = h.repairServer(ctx, ps, server)
		}
	}
	removed, inUse, unrecorded := 0, 0, rep.failed
	var kept []string // why the agent kept images that are not in use
	notRemoved := 0
	var freed int64
	stopped := ""
	for i := range out.Images {
		if planSkipped || rep.stopped {
			break
		}
		if server != "" && ctx.Err() != nil {
			stopped = fmt.Sprintf(serverTimeUp, removed)
			break
		}
		// The busy rule before EACH removal: a deploy may have started since the plan.
		n, berr := busyJobs(ctx, h.DB.R)
		if berr != nil {
			return out, berr
		}
		if n > 0 {
			stopped = fmt.Sprintf("a deploy started: %d removed, the rest is left for the next run", removed)
			break
		}
		img := &out.Images[i]
		err := ps.remove(ctx, img.ID)
		switch {
		case err == nil:
			img.Outcome, removed, freed = "removed", removed+1, freed+img.Size
		case agentops.IsCode(err, agent.CodeNotFound):
			img.Outcome = "gone"
		case agentops.KeptReason(err) != "":
			// Kept, but not because a container uses it: no outcome, the summary says why.
			why := agentops.KeptReason(err)
			if !slices.Contains(kept, why) {
				kept = append(kept, why)
			}
			notRemoved++
			continue
		case agentops.IsCode(err, agent.CodeConflict):
			img.Outcome, inUse = "in_use", inUse+1
			continue
		default:
			if server != "" && errors.Is(ctx.Err(), context.DeadlineExceeded) {
				// Whether this one went is not known, so it gets no outcome: the next run finds out.
				stopped = fmt.Sprintf(serverTimeUp, removed)
				break // of the switch: the loop ends below
			}
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			if server != "" && !agentAnswered(err) {
				return out, actions.Unavailable("no answer from %s: it is not known whether image %s was removed there; %d removed before it, the rest were not tried", server, shortImageID(img.ID), removed)
			}
			return out, actions.Unavailable("Docker did not remove image %s; %d removed before it", shortImageID(img.ID), removed)
		}
		if img.Outcome == "" { // no answer within the bound
			break
		}
		// Right after its own removal, so a later failure cannot lose it. A failed write
		// is never ignored: the image is gone from Docker, so say so.
		if err := ps.mark(ctx, img.ID); err != nil {
			h.log().Warn("housekeeping: a removed image could not be recorded", "image", shortImageID(img.ID), "err", agent.CleanText(err.Error(), 200))
			img.Outcome = "removed_unrecorded"
			unrecorded++
		}
	}
	if rep.stopped && stopped == "" {
		stopped = "a deploy started: 0 removed, the rest is left for the next run"
	}
	out.ImagesBytes = freed
	out.Unrecorded = unrecorded
	if stopped != "" {
		out.Skipped = stopped
	}
	if removed == 0 && inUse == 0 && notRemoved == 0 && rep.marked == 0 && unrecorded == 0 && out.Skipped == "" && !rep.incomplete {
		out.Summary = "Nothing to remove."
		return out, nil
	}
	if planSkipped {
		out.Summary = "images left alone (a job is running)."
		return out, nil
	}
	s := fmt.Sprintf("%s removed (up to %s)", plural(removed, "image", "images"), sizeText(freed))
	if inUse > 0 {
		s += fmt.Sprintf(", %d kept because a container uses them", inUse)
	}
	if notRemoved > 0 {
		s += fmt.Sprintf(", %d kept: %s", notRemoved, strings.Join(kept, "; "))
	}
	if rep.marked > 0 {
		where := "this server"
		if server != "" {
			where = server
		}
		s += fmt.Sprintf("; %s no longer on %s recorded", plural(rep.marked, "image", "images"), where)
	}
	if rep.incomplete {
		s += "; " + repairIncompleteNote
	}
	if stopped != "" {
		s += "; " + stopped
	}
	if unrecorded > 0 {
		s += fmt.Sprintf("; %s removed, but not recorded: their rollback may show Ready until the next cleanup records them", plural(unrecorded, "image", "images"))
	}
	out.Summary = s + "."
	return out, nil
}

func shortImageID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// ---- update available ----

// Update states.
const (
	UpdateUpToDate  = "up_to_date"
	UpdateAvailable = "available"
	UpdatePinned    = "pinned"
	UpdateUnknown   = "unknown"
)

// UpdatesIn is the input of updates.check.
type UpdatesIn struct {
	Service string `json:"service,omitempty" doc:"<project>/<service>; empty checks every deployed service"`
}

// Validate implements actions.Validator.
func (in UpdatesIn) Validate() error {
	if in.Service == "" {
		return nil
	}
	_, _, err := splitRef(in.Service)
	return err
}

// UpdatePolicyOut is the auto-update policy of an updates row.
type UpdatePolicyOut struct {
	Level  string               `json:"level" doc:"patch or minor"`
	Window *AutoUpdateWindowOut `json:"window,omitempty"`
	Paused bool                 `json:"paused"`
}

// UpdateCandidateOut is what the policy would deploy next.
type UpdateCandidateOut struct {
	Ref     string `json:"ref,omitempty" doc:"the tag that would be deployed"`
	DueAt   string `json:"due_at,omitempty" doc:"the earliest time it may start"`
	Waiting string `json:"waiting,omitempty" doc:"why nothing is due (settling, paused, update check off, not checked, or the reason none was found)"`
}

// UpdateOut is one service's last check.
type UpdateOut struct {
	Service   string `json:"service"`
	ImageRef  string `json:"image_ref" doc:"the reference of the live version"`
	State     string `json:"state" doc:"up_to_date, available (the tag now points at another image), pinned (the reference names a digest) or unknown (the check failed; detail says why)"`
	CheckedAt string `json:"checked_at"`
	Detail    string `json:"detail,omitempty"`
	// Policy and Candidate are set for a service with an auto-update policy that is on.
	Policy    *UpdatePolicyOut    `json:"policy,omitempty" doc:"the service's auto-update policy, when it has one that is on"`
	Candidate *UpdateCandidateOut `json:"candidate,omitempty" doc:"what the policy would deploy next, or why nothing"`
}

// UpdatesOut is the output of updates.check and updates.list.
type UpdatesOut struct {
	Services []UpdateOut `json:"services"`
}

type updTarget struct {
	id       int64
	deployID int64  // the live deploy
	base     string // the live image's registry digest, when found

	ref, svc, imageID string
	repoDigest        string
	checkedAt         sql.NullInt64
	checkedRef        sql.NullString // the reference the stored answer is about
}

// liveRefSQL is the reference of a service's live version (d: its active deploy).
const liveRefSQL = `COALESCE(json_extract(d.snapshot_json, '$.image_ref'), s.image_ref)`

func (h *Housekeeping) updateTargets(ctx context.Context, only string) ([]updTarget, error) {
	q := `SELECT s.id, d.id, p.name || '/' || s.name, ` + liveRefSQL + `, COALESCE(d.image_id, ''), COALESCE(d.repo_digest, ''), u.checked_at, u.image_ref
		FROM services s JOIN projects p ON p.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id
		LEFT JOIN image_updates u ON u.service_id = s.id`
	args := []any{}
	if only != "" {
		pn, sn, _ := splitRef(only)
		q += ` WHERE p.name = ? AND s.name = ?`
		args = append(args, pn, sn)
	}
	rows, err := h.DB.R.QueryContext(ctx, q+` ORDER BY p.name, s.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []updTarget
	for rows.Next() {
		var t updTarget
		if err := rows.Scan(&t.id, &t.deployID, &t.svc, &t.ref, &t.imageID, &t.repoDigest, &t.checkedAt, &t.checkedRef); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// checkOne asks the registry for the tag's digest and compares it with the live image.
func (h *Housekeeping) checkOne(ctx context.Context, t updTarget) (state, remote, detail string) {
	if strings.Contains(t.ref, "@") {
		return UpdatePinned, "", "the reference names a digest, so it never changes"
	}
	if strings.HasPrefix(t.ref, build.ImageHost+"/") {
		return UpdateUnknown, "", "this version was built from git on this server, so there is no registry to ask: a push or Build now builds a newer one"
	}
	if _, err := policy.ParseRef(t.ref); err != nil {
		return UpdateUnknown, "", "the image reference is not valid"
	}
	auth := ""
	if h.Registries != nil {
		a, _, err := h.Registries.ForPull(ctx, t.ref)
		if err != nil {
			var re *RegistryError
			if errors.As(err, &re) {
				return UpdateUnknown, "", re.Msg
			}
			return UpdateUnknown, "", "the registry settings could not be read"
		}
		auth = a
	}
	digest, err := h.Ops.ImageDistribution(ctx, t.ref, auth)
	if err != nil {
		var oe *agent.OpError
		if errors.As(err, &oe) {
			return UpdateUnknown, "", "the registry did not answer: " + agent.CleanText(oe.Msg, 160)
		}
		return UpdateUnknown, "", "the registry did not answer"
	}
	local := map[string]bool{}
	if i := strings.LastIndex(t.repoDigest, "@"); i >= 0 {
		local[t.repoDigest[i+1:]] = true
	}
	if t.imageID != "" {
		if info, err := h.Ops.ImageInspect(ctx, t.imageID, true); err == nil {
			for _, rd := range info.RepoDigests {
				if i := strings.LastIndex(rd, "@"); i >= 0 {
					local[rd[i+1:]] = true
				}
			}
		}
	}
	if len(local) == 0 {
		return UpdateUnknown, digest, "the live image's digest is not known (it was not pulled from a registry)"
	}
	if local[digest] {
		return UpdateUpToDate, digest, ""
	}
	return UpdateAvailable, digest, "the tag now points at a newer image; redeploy to use it, or turn on auto-update for this service"
}

func (h *Housekeeping) checkUpdates(ctx context.Context, in UpdatesIn) (UpdatesOut, error) {
	if h.Ops == nil {
		return UpdatesOut{}, actions.Unavailable("the update check needs the local agent")
	}
	ts, err := h.updateTargets(ctx, in.Service)
	if err != nil {
		return UpdatesOut{}, err
	}
	if in.Service != "" && len(ts) == 0 {
		return UpdatesOut{}, actions.NotFound("no deployed service %s", in.Service)
	}
	now := h.now()
	pols, err := h.policyChecks(ctx)
	if err != nil {
		return UpdatesOut{}, err
	}
	orderForListing(ts, pols)
	var spent time.Duration // this run's tag-listing time (plan 0021 D5)
	for _, t := range ts {
		if t.checkedAt.Valid && t.checkedRef.String == t.ref && now.Sub(time.Unix(t.checkedAt.Int64, 0)) < UpdateCheckMinGap {
			continue // this version was checked a moment ago: the stored answer stands
		}
		cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		state, remote, detail := h.checkOne(cctx, t)
		cancel()
		var rem any
		if remote != "" {
			rem = remote
		}
		id, ref := t.id, t.ref
		if err := h.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT INTO image_updates(service_id, image_ref, checked_at, state, remote_digest, detail) VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(service_id) DO UPDATE SET image_ref = excluded.image_ref, checked_at = excluded.checked_at, state = excluded.state,
				remote_digest = excluded.remote_digest, detail = excluded.detail`, id, ref, now.Unix(), state, rem, detail)
			return err
		}); err != nil {
			return UpdatesOut{}, err
		}
		if _, on := pols[t.id]; on {
			p, err := autoupdate.Load(ctx, h.DB.R, t.id)
			if err != nil {
				return UpdatesOut{}, err
			}
			if p != nil && p.Enabled {
				t.base = h.liveDigest(ctx, t)
				c, detail, keep := h.findCandidate(ctx, t, p, state, remote, &spent)
				if err := h.saveCandidate(ctx, t, c, detail, keep); err != nil {
					return UpdatesOut{}, err
				}
			}
		}
		if ctx.Err() != nil {
			return UpdatesOut{}, ctx.Err()
		}
	}
	return h.listUpdates(ctx, in.Service)
}

func (h *Housekeeping) listUpdates(ctx context.Context, only string) (UpdatesOut, error) {
	// Only an answer about the live version: after a deploy of another image the stored
	// one is about the replaced version, and it is not shown until the next check.
	q := `SELECT p.name || '/' || s.name, u.image_ref, u.state, u.checked_at, u.detail FROM image_updates u
		JOIN services s ON s.id = u.service_id JOIN projects p ON p.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id
		WHERE u.image_ref = ` + liveRefSQL
	args := []any{}
	if only != "" {
		pn, sn, _ := splitRef(only)
		q += ` AND p.name = ? AND s.name = ?`
		args = append(args, pn, sn)
	}
	rows, err := h.DB.R.QueryContext(ctx, q+` ORDER BY p.name, s.name`, args...)
	if err != nil {
		return UpdatesOut{}, err
	}
	defer rows.Close()
	out := UpdatesOut{Services: []UpdateOut{}}
	for rows.Next() {
		var u UpdateOut
		var at int64
		if err := rows.Scan(&u.Service, &u.ImageRef, &u.State, &at, &u.Detail); err != nil {
			return UpdatesOut{}, err
		}
		u.CheckedAt = time.Unix(at, 0).UTC().Format(time.RFC3339)
		out.Services = append(out.Services, u)
	}
	if err := rows.Err(); err != nil {
		return UpdatesOut{}, err
	}
	rows.Close()
	return out, h.attachPolicies(ctx, &out)
}

// ---- housekeeping settings ----

// HousekeepingOut is the output of housekeeping.status and housekeeping.set.
type HousekeepingOut struct {
	AutoCleanup bool   `json:"auto_cleanup" doc:"the daily run removes old images ServerDock pulled that no service keeps"`
	UpdateCheck bool   `json:"update_check" doc:"the daily run checks for newer app images; it updates only the services with an auto-update policy"`
	LastRunAt   string `json:"last_run_at,omitempty"`
	LastRun     string `json:"last_run,omitempty" doc:"what the last daily run did"`
	LastRunOK   bool   `json:"last_run_ok"`
	Schedule    string `json:"schedule"`
	// AutoUpdate sums up the auto-update policies (plan 0021).
	AutoUpdate AutoUpdateSummaryOut `json:"auto_update"`
}

// AutoUpdateSummaryOut is the auto-update line of housekeeping.status.
type AutoUpdateSummaryOut struct {
	Policies  int    `json:"policies" doc:"services with an auto-update policy that is on"`
	Paused    int    `json:"paused" doc:"how many of them wait for a human"`
	Due       int    `json:"due" doc:"how many have an update that may start now or later (not paused)"`
	NextRunAt string `json:"next_run_at,omitempty" doc:"the earliest time an automatic update may start"`
}

// HousekeepingSetIn is the input of housekeeping.set.
type HousekeepingSetIn struct {
	AutoCleanup bool `json:"auto_cleanup"`
	UpdateCheck bool `json:"update_check"`
}

// Validate implements actions.Validator.
func (HousekeepingSetIn) Validate() error { return nil }

func (h *Housekeeping) status(ctx context.Context) HousekeepingOut {
	out := HousekeepingOut{AutoCleanup: h.flag(ctx, metaAutoCleanup), UpdateCheck: h.flag(ctx, metaUpdateCheck),
		Schedule: "Once a day, about an hour after the server starts and then every 24 hours"}
	out.AutoUpdate = h.autoUpdateSummary(ctx)
	if v, ok := h.metaGet(ctx, metaLastRun); ok {
		var lr lastRun
		if json.Unmarshal([]byte(v), &lr) == nil && lr.At > 0 {
			out.LastRunAt, out.LastRun, out.LastRunOK = time.Unix(lr.At, 0).UTC().Format(time.RFC3339), lr.Summary, lr.OK
		}
	}
	return out
}

// RegisterHousekeepingActions registers cleanup.preview, cleanup.run, services.versions,
// services.remove_versions, updates.check, updates.list, housekeeping.status and
// housekeeping.set.
func RegisterHousekeepingActions(r *actions.Registry, h *Housekeeping) {
	if h == nil || h.DB == nil {
		panic("deploy: RegisterHousekeepingActions needs a database")
	}
	actions.Register(r, actions.Def[CleanupIn, CleanupOut]{
		Name: "cleanup.preview", Summary: "What disk cleanup would remove now: images only ServerDock pulled that no live, queued, running or kept rollback version (each service's Versions kept setting) uses. Changes nothing.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite,
		Execute: func(ctx context.Context, _ actions.Call, in CleanupIn) (CleanupOut, error) {
			return h.preview(ctx, in.Server)
		},
	})
	actions.Register(r, actions.Def[CleanupIn, CleanupOut]{
		Name: "cleanup.run", Summary: "Remove what cleanup.preview lists. Confirm equals 'images', or 'images on <server>' for an enrolled server. Images are never forced (an image a container uses is kept) and nothing is touched while a deploy, restart or delete is queued or running. The daily housekeeping run does the same when automatic cleanup is on.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, System: CleanupReason,
		Target: func(in CleanupIn) string {
			if in.Server != "" {
				return "images on " + in.Server
			}
			return "images"
		},
		AuditExtra: func(in CleanupIn) map[string]any { return map[string]any{"server": in.Server} },
		DryRun: func(ctx context.Context, _ actions.Call, in CleanupIn) (actions.Plan, error) {
			p, err := h.preview(ctx, in.Server)
			if err != nil {
				return actions.Plan{}, err
			}
			plan := actions.Plan{Summary: p.Summary}
			for _, i := range p.Images {
				plan.Steps = append(plan.Steps, "remove image "+shortImageID(i.ID)+" ("+strings.Join(i.Refs, ", ")+")")
			}
			return plan, nil
		},
		Execute: func(ctx context.Context, _ actions.Call, in CleanupIn) (CleanupOut, error) {
			return h.run(ctx, in.Server)
		},
	})
	if h.Disk != nil {
		actions.Register(r, actions.Def[DiskIn, DiskUseOut]{
			Name: "housekeeping.disk", Summary: "What uses the disk holding ServerDock's data: the disk's size and use, ServerDock's data and build cache, the images, containers and volumes of Docker (this install's and others), the system journal and the remainder. A figure that cannot be read is left out with its reason, never 0. Kept for 60 seconds (complete answers only); a miss asks Docker once and walks two directories (bounded). Only ServerDock's own build cache and old images can be freed from ServerDock; everything else is shown, never removed.",
			Risk: actions.RiskRead, Scope: actions.ScopeWrite,
			Execute: func(ctx context.Context, _ actions.Call, in DiskIn) (DiskUseOut, error) {
				if in.Server != "" {
					return h.serverDisk(ctx, in.Server)
				}
				return h.Disk.Read(ctx)
			},
		})
	}
	actions.Register(r, actions.Def[ServiceRefIn, VersionsOut]{
		Name: "services.versions", Summary: "A service's kept versions for rollback: each image with its deploy numbers, size (an upper bound: shared layers count), state (live, in_use, kept, kept_elsewhere, over_limit, missing or kept_for_going_back), whether it can be deleted and why not, and what a rollback to it relies on. Versions removed from the server are not listed (deploys.list shows them). One Docker call.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in ServiceRefIn) (VersionsOut, error) {
			return h.versionsAction(ctx, in)
		},
	})
	actions.Register(r, actions.Def[RemoveVersionsIn, RemoveVersionsOut]{
		Name: "services.remove_versions", Summary: "Delete some of a service's kept versions (their images), or all that can be deleted (all_but_live). Never the live version, one a deploy is using, or one another service also has; never while any deploy, restart or delete is queued or running; images are never forced. A git-built version cannot be pulled again, so a rollback to it is then not possible. Needs a signed-in session and the exact <project>/<service> as Confirm; API tokens are always denied.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin,
		Target: func(in RemoveVersionsIn) string { return in.Service },
		DryRun: func(ctx context.Context, _ actions.Call, in RemoveVersionsIn) (actions.Plan, error) {
			return h.removeVersionsPlan(ctx, in)
		},
		Execute: func(ctx context.Context, _ actions.Call, in RemoveVersionsIn) (RemoveVersionsOut, error) {
			return h.removeVersions(ctx, in)
		},
	})
	h.registerAutoUpdateRun(r)
	actions.Register(r, actions.Def[UpdatesIn, UpdatesOut]{
		Name: "updates.check", Summary: "Ask the registry whether each deployed service's image tag now points at a newer image (or one service's), and list the tags of services with an auto-update policy to find the next version. Nothing is pulled or deployed: an app is updated only by a policy a human turned on. A service checked in the last minute keeps its stored answer.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, System: UpdateCheckReason,
		Target: func(in UpdatesIn) string {
			if in.Service == "" {
				return "all services"
			}
			return in.Service
		},
		Execute: func(ctx context.Context, _ actions.Call, in UpdatesIn) (UpdatesOut, error) {
			return h.checkUpdates(ctx, in)
		},
	})
	actions.Register(r, actions.Def[UpdatesIn, UpdatesOut]{
		Name: "updates.list", Summary: "The last \"update available\" check of each service (or one): up to date, available, pinned or unknown, and when it was checked.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in UpdatesIn) (UpdatesOut, error) {
			return h.listUpdates(ctx, in.Service)
		},
	})
	actions.Register(r, actions.Def[actions.None, HousekeepingOut]{
		Name: "housekeeping.status", Summary: "The daily housekeeping settings (automatic cleanup, update check) and what the last daily run did.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (HousekeepingOut, error) {
			return h.status(ctx), nil
		},
	})
	actions.Register(r, actions.Def[HousekeepingSetIn, HousekeepingOut]{
		Name: "housekeeping.set", Summary: "Turn the daily automatic cleanup and the daily update check on or off.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(HousekeepingSetIn) string { return "housekeeping" },
		Execute: func(ctx context.Context, _ actions.Call, in HousekeepingSetIn) (HousekeepingOut, error) {
			b := func(v bool) string {
				if v {
					return "1"
				}
				return "0"
			}
			if err := h.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				if err := h.metaSet(ctx, tx, metaAutoCleanup, b(in.AutoCleanup)); err != nil {
					return err
				}
				return h.metaSet(ctx, tx, metaUpdateCheck, b(in.UpdateCheck))
			}); err != nil {
				return HousekeepingOut{}, err
			}
			return h.status(ctx), nil
		},
	})
}

// ---- certificate expiry (the daily alert check) ----

// CertExpiry is one domain's certificate end date. NotAfter zero: unknown.
type CertExpiry struct {
	Domain   string
	Service  int64
	Upload   bool
	NotAfter time.Time
	// StoredID and StoredName: the stored certificate the domain uses (plan 0027), 0 for none.
	StoredID   int64
	StoredName string
	// Differs: the server serves another certificate of its own than the recorded one.
	Differs bool
	// Site: its key was made on its server; Internal: and the internal CA signed it, under
	// the name Replaced if that authority signs no more.
	Site, Internal bool
	Replaced       string
}

// UploadLister is the uploaded certificates' summary: *domainstore.Store.
type UploadLister interface {
	ShownUploads(ctx context.Context) (map[string]domainstore.UploadSummary, error)
}

// CertExpiries lists the app and panel domains with their certificate's end date: an
// uploaded certificate's from the database, an automatic one's from the server it is
// served on (cert_status, one call each; remote asks another server; test certificates are
// left out). A name whose state its server does not report has a zero NotAfter (no alert,
// never "expired").
func (r *Routes) CertExpiries(ctx context.Context, db *store.Store, ds UploadLister, remote ServerCertStatus) ([]CertExpiry, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT d.name, COALESCE(d.service_id, 0), d.cert_source, d.test_certs, COALESCE(p.server_name, '')
		FROM domains d LEFT JOIN services s ON s.id = d.service_id LEFT JOIN projects p ON p.id = s.project_id
		WHERE d.via <> 'tunnel' AND d.served_by_id IS NULL ORDER BY d.name`)
	if err != nil {
		return nil, err
	}
	var out []CertExpiry
	ask := map[string][]string{}    // the names to ask about, by server, "" for this one
	onServer := map[string]string{} // by name
	for rows.Next() {
		var c CertExpiry
		var src, server string
		var test int
		if err := rows.Scan(&c.Domain, &c.Service, &src, &test, &server); err != nil {
			rows.Close()
			return nil, err
		}
		if test == 1 || server == "" && r != nil && r.dom != nil && r.dom.cfg.Guest {
			continue // a guest serves no certificate of its own domains, so none can run out here
		}
		c.Upload = src == domainstore.SourceUpload
		onServer[c.Domain] = server
		if !c.Upload {
			ask[server] = append(ask[server], c.Domain)
		}
		out = append(out, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	ups := map[string]domainstore.UploadSummary{}
	if ds != nil {
		if ups, err = ds.ShownUploads(ctx); err != nil {
			return nil, err
		}
	}
	// A certificate whose key is on its server is read there too: a server or a panel that was
	// restored holds another one than the record says.
	for name, u := range ups {
		if server, ok := onServer[name]; ok && u.Site {
			ask[server] = append(ask[server], name)
		}
	}
	st := map[string]agentops.HostCertStatus{}
	for server, names := range ask {
		sort.Strings(names)
		status := remote
		if server == "" {
			status = nil
			if r != nil && r.dom != nil && r.dom.cfg.Status != nil {
				status = func(ctx context.Context, _ string, hosts []string) ([]agentops.HostCertStatus, error) {
					return r.dom.cfg.Status(ctx, hosts)
				}
			}
		}
		if status == nil {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, certAskTimeout)
		if sts, err := status(cctx, server, names); err == nil {
			for _, s := range sts {
				st[s.Host] = s
			}
		}
		cancel()
	}
	for i := range out {
		c := &out[i]
		if c.Upload {
			if u, ok := ups[c.Domain]; ok {
				c.NotAfter = u.NotAfter
				c.StoredID, c.StoredName = u.CertID, u.CertName
				c.Site, c.Internal, c.Replaced = u.Site, u.Internal, u.Replaced
				if s, ok := st[c.Domain]; u.Site && ok && s.Present && s.Source == proxyspec.SourceUpload {
					if t, err := time.Parse(time.RFC3339, s.NotAfter); err == nil {
						c.NotAfter = t
					}
					c.Differs = s.SHA256 != "" && s.SHA256 != u.SHA256
				}
			}
			continue
		}
		if s, ok := st[c.Domain]; ok && s.Present {
			if t, err := time.Parse(time.RFC3339, s.NotAfter); err == nil {
				c.NotAfter = t
			}
		}
	}
	return out, nil
}

// ServerCertStatus asks one server for the certificates of names: (*ServerSync).CertStatus.
type ServerCertStatus func(ctx context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error)

const (
	certAskTimeout = 10 * time.Second
	// certUncheckedAfter is how long a server may stay unasked before it is listed.
	certUncheckedAfter = 7 * 24 * time.Hour
	metaCertsAsked     = "certs_checked:" // + the server's name: when it last answered
)

// SiteCertsTask is the daily certificate state of each connected server (plan 0041): the
// left-over records of DNS checks are removed, and a server with certificates that has not
// answered for seven days is listed in Needs attention. Skipped while no other server has a
// certificate to ask about.
func (h *Housekeeping) SiteCertsTask(ctx context.Context) (string, error) {
	h.DNS.SweepChallenges(ctx)
	if h.DB == nil {
		return "", housekeeping.ErrSkipped
	}
	// Plan 0046 G. A certificate that could not be signed again fails the task, after the rest.
	signed, renewErr := h.internalCADaily(ctx)
	names, err := h.serverCertNames(ctx)
	if err != nil {
		return "", err
	}
	late := map[string]bool{} // alert keys that stay open
	var silent []string
	for server, hosts := range names {
		askErr, asked := h.takeAsked(server)
		switch {
		case asked:
		case h.SiteCerts == nil:
			askErr = ErrAgentTooOld
		default:
			cctx, cancel := context.WithTimeout(ctx, certAskTimeout)
			_, askErr = h.SiteCerts(cctx, server, hosts)
			cancel()
		}
		key := metaCertsAsked + strings.ToLower(server)
		now := h.now()
		var since time.Time
		if err := h.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var v string
			err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			since, err = time.Parse(time.RFC3339, v)
			// A server never asked before counts from its first silence.
			if askErr != nil && err == nil {
				return nil
			}
			since = now
			return h.metaSet(ctx, tx, key, now.UTC().Format(time.RFC3339))
		}); err != nil {
			return "", err
		}
		if askErr == nil {
			continue
		}
		silent = append(silent, server)
		if away := now.Sub(since); away >= certUncheckedAfter {
			a := alerts.ServerCertsUnchecked(server, int(away/(24*time.Hour)))
			late[a.Key] = true
			if h.Notice != nil {
				h.Notice(a.Kind, a.Key, a.Title, a.Detail)
			}
		}
	}
	if err := h.forgetServerCerts(ctx, names, late); err != nil {
		return "", err
	}
	if len(names) == 0 {
		if renewErr != nil {
			return "", renewErr
		}
		if signed > 0 {
			return fmt.Sprintf("Signed %d certificates of the internal CA again.", signed), nil
		}
		return "", housekeeping.ErrSkipped
	}
	summary := fmt.Sprintf("Asked %d other servers about their certificates.", len(names))
	if len(silent) > 0 {
		sort.Strings(silent)
		summary += " No answer from " + agent.CleanText(strings.Join(silent, ", "), 200) + "."
	}
	return summary, renewErr
}

// serverCertNames are the names with certificates that each other server holds: the automatic
// ones with real certificates, and those whose key was made there (plan 0046 D).
func (h *Housekeeping) serverCertNames(ctx context.Context) (map[string][]string, error) {
	rows, err := h.DB.R.QueryContext(ctx, `SELECT p.server_name, d.name FROM domains d
		JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		WHERE COALESCE(p.server_name, '') <> '' AND d.via <> 'tunnel' AND ((d.cert_source = ? AND d.test_certs = 0)
			OR (d.cert_source = 'upload' AND d.certificate_id IS NULL AND EXISTS(SELECT 1 FROM site_certificates c
				WHERE c.domain_id = d.id AND c.server_name = p.server_name COLLATE NOCASE AND c.chain_pem IS NOT NULL)))
		ORDER BY d.name`, domainstore.SourceACME)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var server, name string
		if err := rows.Scan(&server, &name); err != nil {
			return nil, err
		}
		out[server] = append(out[server], name)
	}
	return out, rows.Err()
}

// forgetServerCerts drops the times of servers that have nothing to ask about any more, and
// closes the lines that are not in late.
func (h *Housekeeping) forgetServerCerts(ctx context.Context, names map[string][]string, late map[string]bool) error {
	keepKeys := map[string]bool{}
	for server := range names {
		keepKeys[metaCertsAsked+strings.ToLower(server)] = true
	}
	list := func(q string, args ...any) ([]string, error) {
		rows, err := h.DB.R.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
	keys, err := list(`SELECT key FROM meta WHERE key LIKE 'certs!_checked:%' ESCAPE '!'`)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !keepKeys[k] {
			if err := h.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, k)
				return err
			}); err != nil {
				return err
			}
		}
	}
	open, err := list(`SELECT key FROM alerts WHERE kind = ? AND resolved_at IS NULL`, alerts.KindServerCertsUnknown)
	if err != nil {
		return err
	}
	for _, k := range open {
		if !late[k] && h.Resolve != nil {
			h.Resolve(k)
		}
	}
	return nil
}
