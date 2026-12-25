package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// This file is services.set_volumes (plan 0005 step 8): a service's named volumes
// and bind mounts, saved as rows of service_volumes and applied at the next deploy
// through the frozen snapshot. A removed entry keeps its row (detached_at set) and
// its Docker volume; adding the same name or path again reattaches it. Nothing
// here talks to Docker except the one list that tells which deploys have
// containers (the overlap rule needs it).

// BindPolicy is the bind rules the service actions and the runner use:
// *policy.BindRules. Nil, or On() false, means bind mounts are off.
type BindPolicy interface {
	On() bool
	// ResolveMany returns the real paths of the sources, each judged by the bind
	// rules, with one read of Docker's data root.
	ResolveMany(srcs []string) ([]string, error)
	// Normalise is the freshly resolved form of an earlier recorded source (its real
	// path when it still exists, else the cleaned path). It never fails.
	Normalise(p string) string
}

// ContainerLister is what the overlap rule asks of Docker: *agentops.Client.
type ContainerLister interface {
	ContainerList(ctx context.Context) (agentops.ListResult, error)
}

// BindsOffMessage is why a bind mount is refused when no --bind-root is set.
const BindsOffMessage = "Bind mounts are off on this server: start ServerDock with --bind-root DIR (see docs/architecture.md, Bind mounts)"

// VolumeOut is one mount of a service as services.get shows it.
type VolumeOut struct {
	Kind     string `json:"kind" doc:"volume or bind"`
	Name     string `json:"name,omitempty" doc:"volume: the short name; Docker's name is sd-<install>-s<service>-<name>"`
	Path     string `json:"path,omitempty" doc:"bind: the host path as saved"`
	Target   string `json:"target" doc:"where it appears inside the container"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

func volumeOf(m SnapMount) VolumeOut {
	v := VolumeOut{Kind: m.Kind, Target: m.Target, ReadOnly: m.ReadOnly}
	if m.Kind == policy.MountBind {
		v.Path = m.Source
	} else {
		v.Name = m.Source
	}
	return v
}

func volumesOf(ms []SnapMount) []VolumeOut {
	if len(ms) == 0 {
		return nil
	}
	out := make([]VolumeOut, len(ms))
	for i, m := range ms {
		out[i] = volumeOf(m)
	}
	return out
}

// SetVolumesIn replaces a service's list of mounts.
type SetVolumesIn struct {
	Service string     `json:"service" doc:"<project>/<service>"`
	Volumes []VolumeIn `json:"volumes" doc:"the complete list (at most 10); an entry that is left out is detached, and its data is kept"`
}

// VolumeIn is one entry of the list.
type VolumeIn struct {
	Kind     string `json:"kind" doc:"volume or bind"`
	Name     string `json:"name,omitempty" doc:"volume: 1 to 30 characters, a lowercase letter first, then lowercase letters, digits and -"`
	Path     string `json:"path,omitempty" doc:"bind: an absolute host path under a --bind-root"`
	Target   string `json:"target" doc:"an absolute path inside the container"`
	ReadOnly bool   `json:"read_only,omitempty"`
}

// Validate implements actions.Validator: the shape of every entry, with no host
// access. Whether a bind path is allowed is decided where the host is known.
func (in SetVolumesIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if len(in.Volumes) > policy.MaxMounts {
		return fmt.Errorf("at most %d mounts", policy.MaxMounts)
	}
	targets, keys := map[string]bool{}, map[string]bool{}
	for i, v := range in.Volumes {
		var key string
		switch v.Kind {
		case policy.MountVolume:
			if v.Path != "" {
				return fmt.Errorf("volumes[%d]: a volume has a name, not a path", i)
			}
			if err := policy.ValidateVolumeName(v.Name); err != nil {
				return fmt.Errorf("volumes[%d].name: %w", i, err)
			}
			key = "v\x00" + v.Name
		case policy.MountBind:
			if v.Name != "" {
				return fmt.Errorf("volumes[%d]: a bind mount has a path, not a name", i)
			}
			if err := policy.ValidateBindSourceShape(v.Path); err != nil {
				return fmt.Errorf("volumes[%d].path: %w", i, err)
			}
			key = "b\x00" + v.Path
		default:
			return fmt.Errorf("volumes[%d].kind must be volume or bind", i)
		}
		if err := policy.ValidateMountTarget(v.Target); err != nil {
			return fmt.Errorf("volumes[%d].target: %w", i, err)
		}
		if targets[v.Target] {
			return fmt.Errorf("volumes[%d]: the target %s is used twice", i, v.Target)
		}
		if keys[key] {
			return fmt.Errorf("volumes[%d]: the same volume or path is listed twice", i)
		}
		targets[v.Target], keys[key] = true, true
	}
	return nil
}

// ---- the overlap rule's "existing" set ----

// bindSeen is every bind source recorded elsewhere, resolved afresh: those of other
// services (their current lists and every deploy that is queued, running, live or
// has a container) and those of the same service's own other deploys.
type bindSeen struct {
	others, same []string
}

// bindSources collects what the overlap rule must not overlap (plan 0005 step 8,
// "from step 4"): every other service's current list; the same service's live,
// running and queued deploys (blue-green: the old version against the new one);
// the queued and running deploys of every service; and the deploys of every
// container of this install in any state (a candidate or an old version kept for
// the resync, a stopped one too). self is the deploy being checked (its own
// record is not "elsewhere"); containerDeploys are the deploy ids that Docker's
// container list names. An unreadable record refuses (fail closed): the overlap
// rule is the only defence against a container that swaps a directory, so no
// source may be left out because its row could not be read.
func bindSources(ctx context.Context, q queryer, b BindPolicy, service, self int64, containerDeploys []int64, now time.Time) (bindSeen, error) {
	raw, err := bindRaw(ctx, q, service, self, containerDeploys, now)
	if err != nil {
		return bindSeen{}, err
	}
	return resolveSeen(b, raw, service), nil
}

// rawBind is one bind source as a row or a snapshot recorded it (not resolved).
type rawBind struct {
	service int64
	path    string
}

// recentFinish is how long a deploy that has just ended still counts: its container
// may be kept for the resync and the list of containers may not show it yet.
const recentFinish = 5 * time.Minute

// bindRaw reads the recorded sources from the database only (no filesystem access, so it
// may run inside a write transaction). The result is sorted, so two reads compare.
func bindRaw(ctx context.Context, q queryer, service, self int64, containerDeploys []int64, now time.Time) ([]rawBind, error) {
	var raw []rawBind
	rows, err := q.QueryContext(ctx, `SELECT service_id, host_path FROM service_volumes WHERE kind = 'bind' AND detached_at IS NULL AND service_id <> ?`, service)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s int64
		var p string
		if err := rows.Scan(&s, &p); err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, rawBind{s, p})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	query := `SELECT d.id, d.service_id, d.snapshot_json FROM deploys d
		WHERE d.id <> ? AND (d.status IN ('queued', 'running') OR d.finished_at >= ? OR d.id IN (SELECT active_deploy_id FROM services WHERE active_deploy_id IS NOT NULL)`
	args := []any{self, jobs.FormatTime(now.Add(-recentFinish))}
	if len(containerDeploys) > 0 {
		ids := slices.Clone(containerDeploys)
		slices.Sort(ids)
		ids = slices.Compact(ids)
		query += ` OR d.id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	query += `)`
	drows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	type rec struct {
		id, service int64
		snap        string
	}
	var recs []rec
	for drows.Next() {
		var r rec
		if err := drows.Scan(&r.id, &r.service, &r.snap); err != nil {
			drows.Close()
			return nil, err
		}
		recs = append(recs, r)
	}
	if err := drows.Err(); err != nil {
		drows.Close()
		return nil, err
	}
	drows.Close()
	for _, r := range recs {
		var s struct {
			Mounts []SnapMount `json:"mounts"`
		}
		if err := json.Unmarshal([]byte(r.snap), &s); err != nil {
			return nil, errors.New("a recorded deploy's settings cannot be read, so its bind mounts cannot be ruled out")
		}
		for _, m := range s.Mounts {
			if m.Kind == policy.MountBind {
				raw = append(raw, rawBind{r.service, m.Source})
			}
		}
	}
	slices.SortFunc(raw, func(a, b rawBind) int {
		if a.service != b.service {
			return int(a.service - b.service)
		}
		return strings.Compare(a.path, b.path)
	})
	return slices.Compact(raw), nil
}

// resolveSeen resolves every recorded source afresh (the filesystem is read here). Both the
// recorded path and what it resolves to now are kept: a recorded path is a real path
// (saving and the check stage refuse a link), but one that has become a link since still
// counts as itself AND as where it points.
func resolveSeen(b BindPolicy, raw []rawBind, service int64) bindSeen {
	var out bindSeen
	add := func(svc int64, p string) {
		if svc == service {
			if !slices.Contains(out.same, p) {
				out.same = append(out.same, p)
			}
		} else if !slices.Contains(out.others, p) {
			out.others = append(out.others, p)
		}
	}
	for _, e := range raw {
		add(e.service, e.path)
		if n := b.Normalise(e.path); n != e.path {
			add(e.service, n)
		}
	}
	return out
}

// checkBindOverlap applies policy.CheckBindOverlap to the candidate's real paths
// against everything recorded elsewhere. The same service's OWN other records may
// name the same path (a redeploy mounts the directory it already mounts, and the
// old version of a blue-green deploy has it read-only), so an equal path from the
// same service is not an overlap; a path that contains or is inside a candidate is
// (a changed list must not slip under the old version's mount). Another service's
// record that names the same path is refused like any other overlap.
func checkBindOverlap(candidate []string, seen bindSeen) error {
	existing := slices.Clone(seen.others)
	for _, p := range seen.same {
		if !slices.Contains(candidate, p) {
			existing = append(existing, p)
		}
	}
	return policy.CheckBindOverlap(candidate, existing)
}

// containerDeployIDs are the deploy ids that the labels of this install's
// containers name (any state).
func containerDeployIDs(list agentops.ListResult) []int64 {
	var ids []int64
	for _, c := range list.Containers {
		if c.Unowned {
			continue
		}
		if id, err := strconv.ParseInt(c.Labels.Deploy, 10, 64); err == nil && id > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

// ---- the action ----

func (d *svcDeps) setVolumes(ctx context.Context, in SetVolumesIn) (ServiceChangeOut, error) {
	var binds []string
	for _, v := range in.Volumes {
		if v.Kind == policy.MountBind {
			binds = append(binds, v.Path)
		}
	}
	var real []string
	var containerDeploys []int64
	var raw0 []rawBind
	now := d.Now() // one clock for both reads of the recorded binds
	var svcID int64
	if len(binds) > 0 {
		if d.Binds == nil || !d.Binds.On() {
			return ServiceChangeOut{}, actions.Conflict("%s", BindsOffMessage)
		}
		var err error
		if real, err = d.Binds.ResolveMany(binds); err != nil {
			return ServiceChangeOut{}, actions.InvalidInput("%v", err)
		}
		// What is recorded is what is mounted: a path that is a link (or resolves to another
		// directory than it spells) is refused, so the overlap rule never judges a name that
		// can be pointed elsewhere later.
		for i := range binds {
			if real[i] != binds[i] {
				return ServiceChangeOut{}, actions.InvalidInput("the bind path %s is not a real path (it resolves to %s): enter the real path", agent.CleanText(binds[i], 64), agent.CleanText(real[i], 64))
			}
		}
		// Containers kept for the resync (a candidate, an old version, a stopped one) count
		// as existing too, and only Docker knows them. Without an answer nothing is saved.
		if d.Containers == nil {
			return ServiceChangeOut{}, actions.Unavailable("bind mounts cannot be saved: this server cannot ask Docker which containers exist")
		}
		lctx, cancel := context.WithTimeout(ctx, ensureBound)
		list, err := d.Containers.ContainerList(lctx)
		cancel()
		if err != nil {
			return ServiceChangeOut{}, actions.Unavailable("Docker did not answer, so ServerDock cannot rule out an overlap with a running container; try again")
		}
		containerDeploys = containerDeployIDs(list)
		// The filesystem is read HERE, outside the write transaction (a slow or network
		// filesystem must not hold the single writer). The recorded rows are read again
		// inside it and must be the same.
		row, err := d.load(ctx, d.DB.R, in.Service)
		if err != nil {
			return ServiceChangeOut{}, err
		}
		svcID = row.id
		if raw0, err = bindRaw(ctx, d.DB.R, svcID, 0, containerDeploys, now); err != nil {
			return ServiceChangeOut{}, err
		}
		if err := checkBindOverlap(real, resolveSeen(d.Binds, raw0, svcID)); err != nil {
			return ServiceChangeOut{}, actions.Conflict("%v", err)
		}
	}
	var id int64
	err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		cur, err := d.load(ctx, tx, in.Service)
		if err != nil {
			return err
		}
		id = cur.id
		if len(in.Volumes) > 0 {
			if err := refuseStatic(ctx, tx, id); err != nil {
				return err
			}
		}
		if err := jobs.RefuseSwitching(ctx, tx, id); errors.Is(err, jobs.ErrDataSwitching) {
			return actions.Conflict("%s", dataSwitchingMessage)
		} else if err != nil {
			return err
		}
		if len(real) > 0 {
			// Judged on what the transaction sees: the recorded sources must be the ones the
			// check above resolved, or another save or deploy slipped in between.
			raw1, err := bindRaw(ctx, tx, cur.id, 0, containerDeploys, now)
			if err != nil {
				return err
			}
			if cur.id != svcID || !slices.Equal(raw0, raw1) {
				return actions.Conflict("the bind mounts recorded elsewhere changed while this was being saved; try again")
			}
		}
		now := d.stamp()
		// Every attached row is detached first, then the wanted ones come back: a swap of
		// two targets can never meet the unique index half way.
		if _, err := tx.ExecContext(ctx, `UPDATE service_volumes SET detached_at = ? WHERE service_id = ? AND detached_at IS NULL`, now, cur.id); err != nil {
			return err
		}
		for _, v := range in.Volumes {
			var ro int
			if v.ReadOnly {
				ro = 1
			}
			var res sql.Result
			if v.Kind == policy.MountVolume {
				res, err = tx.ExecContext(ctx, `UPDATE service_volumes SET target = ?, read_only = ?, detached_at = NULL WHERE service_id = ? AND kind = 'volume' AND name = ?`, v.Target, ro, cur.id, v.Name)
			} else {
				res, err = tx.ExecContext(ctx, `UPDATE service_volumes SET target = ?, read_only = ?, detached_at = NULL WHERE id = (SELECT id FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND host_path = ? ORDER BY id DESC LIMIT 1)`, v.Target, ro, cur.id, v.Path)
			}
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				continue
			}
			var name, path any
			if v.Kind == policy.MountVolume {
				name = v.Name
			} else {
				path = v.Path
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO service_volumes(service_id, kind, name, host_path, target, read_only, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				cur.id, v.Kind, name, path, v.Target, ro, now); err != nil {
				return err
			}
		}
		if err := d.checkMountsKeepFiles(ctx, tx, cur.id); err != nil {
			return err
		}
		if err := checkSavedShape(ctx, tx, cur.id); err != nil { // a writable mount allows one copy
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE services SET updated_at = ? WHERE id = ?`, now, cur.id)
		return err
	})
	if err != nil {
		return ServiceChangeOut{}, err
	}
	row, err := d.loadID(ctx, id)
	if err != nil {
		return ServiceChangeOut{}, err
	}
	so, oerr := d.out(ctx, row)
	if oerr != nil {
		return ServiceChangeOut{}, oerr
	}
	notice := "Saved. Deploy to apply."
	if so.EffectiveStrategy == "stop_first" && row.strategy != "stop_first" {
		notice += " This service has a writable volume, so its deploys stop the old version first: a short maintenance page while the new one starts."
	}
	// A cancelled or failed deploy leaves its image as the wanted one: whoever saves a folder
	// is told what will first run beside it.
	if len(binds) > 0 && row.activeDeploy.Valid {
		var live string
		if err := d.DB.R.QueryRowContext(ctx, `SELECT COALESCE(json_extract(snapshot_json, '$.image_ref'), '') FROM deploys WHERE id = ?`, row.activeDeploy.Int64).Scan(&live); err != nil {
			return ServiceChangeOut{}, err
		}
		if live != row.imageRef {
			notice += " The next deploy runs " + row.imageRef + ", not the image that is running now (" + live + ")."
		}
	}
	return ServiceChangeOut{Service: so, Applied: true, Notice: notice}, nil
}

// BindGateMessage is why an image change of a service with a bind mount is refused.
const BindGateMessage = "this service has a bind mount, so changing what runs in it (the image's repository or registry, its command or a worker's, a build, or a rollback to another repository) needs an administrator's signed-in session with fresh two-factor confirmation; API tokens cannot do it"

// bindGate is QM3b-11 (plan 0005, accepted by the maintainer): for a service that has a
// bind mount, an action that changes WHAT runs there (services.set_source,
// services.set_command, services.set_processes (a new or changed command), builds.start, an image change through services.update, and a services.rollback to a deploy of another
// repository) needs a signed-in administrator with fresh two-factor confirmation and denies
// every token and MCP client, because swapping the image is the easiest way to read the
// host files the bind exposes. It is a check inside the action (the action's own flag
// is fixed per action, and the same actions need none for a service without a bind).
// A refusal is a denial the caller sees as such (403, or "mfa_required" so the
// page asks for the code), and the action's intent and outcome rows record it.
func (d *svcDeps) bindGate(ctx context.Context, q queryer, c actions.Call, service int64) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND detached_at IS NULL`, service).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	return d.bindPerson(c)
}

// commandGate is bindGate for a command that runs in the live version: that one keeps a bind
// mount which was removed from the service since, until the next deploy.
func (d *svcDeps) commandGate(ctx context.Context, q queryer, c actions.Call, service int64) error {
	var live bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM services s JOIN deploys d ON d.id = s.active_deploy_id, json_each(d.snapshot_json, '$.mounts') m
		WHERE s.id = ? AND json_extract(m.value, '$.kind') = 'bind')`, service).Scan(&live); err != nil {
		return err
	}
	if live {
		return d.bindPerson(c)
	}
	return d.bindGate(ctx, q, c, service)
}

func (d *svcDeps) bindPerson(c actions.Call) error { return bindPersonAt(c, d.Now()) }

func bindPersonAt(c actions.Call, now time.Time) error {
	if c.Actor.Role() == actions.RoleMember {
		return &actions.DeniedError{Reason: MemberBindMessage}
	}
	if c.Actor.Kind() != actions.KindUser || !c.Actor.Admin() {
		return &actions.DeniedError{Reason: BindGateMessage}
	}
	if !c.Actor.MFAFreshUntil().After(now) {
		return &actions.DeniedError{Reason: "fresh two-factor confirmation required: " + BindGateMessage, Code: "mfa_required"}
	}
	return nil
}

// bindBuild is bindGate for the deploy a build queues, inside that transaction: who, not when.
// An administrator's session (the job kept the fresh window it was queued with, and a build can
// outlast it) or a webhook; no member and no token.
func bindBuild(ctx context.Context, q queryer, c actions.Call, service int64) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM service_volumes WHERE service_id = ? AND kind = 'bind' AND detached_at IS NULL`, service).Scan(&n); err != nil {
		return err
	}
	if n == 0 || c.Actor.Kind() == actions.KindWebhook || (c.Actor.Kind() == actions.KindUser && c.Actor.Admin()) {
		return nil
	}
	if c.Actor.Role() == actions.RoleMember {
		return &actions.DeniedError{Reason: MemberBindMessage}
	}
	return &actions.DeniedError{Reason: BindGateMessage}
}
