package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// services.versions and services.remove_versions (plan 0019 D4): what a service keeps
// for rollback, and deleting some of it by hand. Both decide through keepSet; neither
// computes a keep rule of its own.

// Version states (VersionOut.State).
const (
	VersionLive          = "live"
	VersionInUse         = "in_use"
	VersionKept          = "kept"
	VersionKeptElsewhere = "kept_elsewhere"
	VersionOverLimit     = "over_limit"
	VersionMissing       = "missing"
	VersionForGoingBack  = "kept_for_going_back"
)

// MaxRemoveVersions bounds one services.remove_versions request.
const MaxRemoveVersions = 10

// BusyVersionsMessage is why no version can be deleted while a service job runs.
const BusyVersionsMessage = "A deploy, restart or delete is queued or running on this server: versions can be deleted when it ends"

// versionsNote says what the sizes are.
const versionsNote = "Sizes include layers shared with other images, so deleting frees at most this much."

// versionsTruncatedNote is added when Docker's image list was cut.
const versionsTruncatedNote = "Docker has more than 2,000 images; sizes may be missing for some versions."

// CodeVersionsChanged is the 409 code of a removal of all versions that would take others than the caller saw.
const CodeVersionsChanged = "versions_changed"

// VersionOut is one version (one image) of a service.
type VersionOut struct {
	ImageID     string   `json:"image_id"`
	Refs        []string `json:"refs" doc:"the image's tags, else the reference it was deployed as"`
	Deploys     []int    `json:"deploys" doc:"the numbers of the deploys that ran this image while live, newest first; the first names the version"`
	LastLiveAt  string   `json:"last_live_at,omitempty"`
	Size        *int64   `json:"size,omitempty" doc:"bytes Docker reports for the image (shared layers included: an upper bound); absent when Docker does not list it, never 0"`
	State       string   `json:"state" doc:"live; in_use (a queued or running deploy uses it); kept (in this service's newest versions); kept_elsewhere (outside this service's window, but another service keeps it, so the next cleanup keeps it); over_limit (no service keeps it: the next cleanup removes it); missing (the live image is gone from the server); kept_for_going_back (the app was moved, and this is the version that going back deploys)"`
	SharedWith  []string `json:"shared_with,omitempty" doc:"other services with a deploy of this image that was live"`
	Deletable   bool     `json:"deletable"`
	WhyNot      string   `json:"why_not,omitempty"`
	SchemaAhead int      `json:"schema_ahead,omitempty" doc:"how many later deploys ran a command that may have changed the database; a rollback to this version does not undo them. Left out for the live version"`
	Rollback    string   `json:"rollback,omitempty" doc:"the same as on deploys.list: ready for every listed version that is not live (its image is on this server); left out for the live version, which is not a rollback target, and for every version of an app that was moved"`
	IfDeleted   string   `json:"if_deleted" doc:"what deleting the version leaves: pull_again (every deploy of it has a registry digest that pulls it again) or unavailable (built here, or a deploy without a digest: it cannot be rolled back to once deleted)"`
}

// VersionsOut is the output of services.versions.
type VersionsOut struct {
	Service      string       `json:"service"`
	KeepVersions int          `json:"keep_versions"`
	LiveImageID  string       `json:"live_image_id,omitempty"`
	TotalBytes   int64        `json:"total_bytes" doc:"the sizes added up (an upper bound)"`
	Note         string       `json:"note"`
	Versions     []VersionOut `json:"versions" doc:"newest first: only images on this server, plus the live one"`
}

// RemoveVersionsIn is the input of services.remove_versions.
type RemoveVersionsIn struct {
	Service    string   `json:"service" doc:"<project>/<service>"`
	ImageIDs   []string `json:"image_ids,omitempty" doc:"1 to 10 image ids (sha256:...) of the service's versions, from services.versions. With all_but_live: every id you were shown as deletable"`
	AllButLive bool     `json:"all_but_live,omitempty" doc:"delete every version that can be deleted now (the live version stays). With image_ids, those are what you were shown: when others can be deleted now, nothing is removed (409 versions_changed). Without image_ids, whatever can be deleted when the call arrives"`
}

// Validate implements actions.Validator.
func (in RemoveVersionsIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if len(in.ImageIDs) == 0 && !in.AllButLive {
		return errors.New("give image_ids or all_but_live:true")
	}
	seen := map[string]bool{}
	for _, id := range in.ImageIDs {
		if !imageIDShape(id) {
			return errors.New("image_ids must be sha256:<64 hex>")
		}
		seen[id] = true
	}
	if in.AllButLive && len(seen) > maxSeenNames || !in.AllButLive && len(seen) > MaxRemoveVersions {
		return fmt.Errorf("at most %d image ids", MaxRemoveVersions)
	}
	return nil
}

// RemovedVersionOut is what happened to one version.
type RemovedVersionOut struct {
	ImageID string `json:"image_id"`
	Deploys []int  `json:"deploys"`
	Size    *int64 `json:"size,omitempty"`
	Outcome string `json:"outcome" doc:"removed, gone (it was already missing), removed_unrecorded (removed, but the record could not be written: its rollback may show Ready until the next cleanup) or refused (Docker kept it: a container uses it, or it also has a name ServerDock did not give it)"`
}

// RemoveVersionsOut is the output of services.remove_versions.
type RemoveVersionsOut struct {
	Service    string              `json:"service"`
	Versions   []RemovedVersionOut `json:"versions"`
	FreedBytes int64               `json:"freed_bytes" doc:"the sizes of the removed images added up (an upper bound)"`
	Summary    string              `json:"summary"`
}

// svcVersions is one service's versions as services.versions and remove_versions read
// them. present says whether the image is in Docker's list.
type svcVersions struct {
	out     VersionsOut
	present map[string]bool
	numbers map[string][]int
	sizes   map[string]int64
	busy    bool
	ps      planState
	server  string // the enrolled server the service runs on; "" is this one
}

// versions reads one service's versions: indexed queries, keepSet and one image list.
func (h *Housekeeping) versions(ctx context.Context, ref string) (svcVersions, error) {
	var sv svcVersions
	if h.Ops == nil {
		return sv, actions.Unavailable("versions need the local agent")
	}
	project, name, err := splitRef(ref)
	if err != nil {
		return sv, actions.InvalidInput("%v", err)
	}
	var svcID int64
	var keep int
	var live, server, goingBack sql.NullString
	var moved bool
	err = h.DB.R.QueryRowContext(ctx, `SELECT s.id, s.keep_versions, (SELECT image_id FROM deploys WHERE id = s.active_deploy_id), p.server_name,
		(SELECT image_id FROM deploys WHERE id = `+keptVersion("s.id")+`), EXISTS (SELECT 1 FROM app_moves m WHERE m.from_service_id = s.id AND m.state IN `+appWaits+`)
		FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&svcID, &keep, &live, &server, &goingBack, &moved)
	if errors.Is(err, sql.ErrNoRows) {
		return sv, actions.NotFound("no service %s", ref)
	}
	if err != nil {
		return sv, err
	}
	if server.String != "" {
		// Everything below reads this server's Docker, which does not hold the app's images.
		sv.server = server.String
		sv.out = VersionsOut{Service: ref, KeepVersions: keep, LiveImageID: live.String, Versions: []VersionOut{},
			Note: "This app runs on " + sv.server + ". The images kept there are not listed here, and cannot be deleted from here."}
		return sv, nil
	}
	busyN, err := busyJobs(ctx, h.DB.R)
	if err != nil {
		return sv, err
	}
	sv.busy = busyN > 0
	ks, err := keepSet(ctx, h.DB.R)
	if err != nil {
		return sv, err
	}

	// The service's versions: one per image, newest committed deploy first. The live image
	// is always included, also when it was marked removed (it is then "missing").
	type group struct {
		image, lastLive, ref string
		numbers              []int
		pullable             bool // every deploy of the image passes digestPullable (decided per deploy, as rollback does)
	}
	var groups []*group
	byImage := map[string]*group{}
	rows, err := h.DB.R.QueryContext(ctx, `SELECT image_id, number, committed_at, json_extract(snapshot_json, '$.image_ref'), snapshot_json, repo_digest
		FROM deploys WHERE service_id = ? AND committed_at IS NOT NULL AND image_id IS NOT NULL AND (image_removed_at IS NULL OR image_id = ?)
		ORDER BY number DESC`, svcID, live.String)
	if err != nil {
		return sv, err
	}
	for rows.Next() {
		var img, committed, snap string
		var n int
		var iref, digest sql.NullString
		if err := rows.Scan(&img, &n, &committed, &iref, &snap, &digest); err != nil {
			rows.Close()
			return sv, err
		}
		g := byImage[img]
		if g == nil {
			g = &group{image: img, lastLive: committed, ref: iref.String, pullable: true}
			byImage[img] = g
			groups = append(groups, g)
		}
		g.numbers = append(g.numbers, n)
		if !digestPullable(snap, sql.NullString{String: img, Valid: true}, digest) {
			g.pullable = false
		}
	}
	if err := rows.Close(); err != nil {
		return sv, err
	}

	// Who else has a version of the same image.
	shared := map[string][]string{}
	srows, err := h.DB.R.QueryContext(ctx, `SELECT DISTINCT d.image_id, p.name || '/' || s.name FROM deploys d
		JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id
		WHERE d.service_id <> ? AND d.committed_at IS NOT NULL AND d.image_removed_at IS NULL AND d.server_name IS NULL
		AND d.image_id IN (SELECT image_id FROM deploys WHERE service_id = ? AND image_id IS NOT NULL) ORDER BY 1, 2`, svcID, svcID)
	if err != nil {
		return sv, err
	}
	for srows.Next() {
		var img, who string
		if err := srows.Scan(&img, &who); err != nil {
			srows.Close()
			return sv, err
		}
		shared[img] = append(shared[img], who)
	}
	if err := srows.Close(); err != nil {
		return sv, err
	}

	// managed_images BEFORE the list (readImages): the repair compares against this set.
	ps, list, err := h.readImages(ctx)
	if err != nil {
		return sv, err
	}
	ps.keep = ks
	sv.ps = ps
	imgs := make(map[string]agentops.ImageEntry, len(list.Images))
	for _, e := range list.Images {
		imgs[e.ID] = e
	}

	sv.present, sv.numbers, sv.sizes = map[string]bool{}, map[string][]int{}, map[string]int64{}
	out := VersionsOut{Service: ref, KeepVersions: keep, LiveImageID: live.String, Note: versionsNote, Versions: []VersionOut{}}
	if list.Truncated {
		out.Note += " " + versionsTruncatedNote
	}
	for _, g := range groups {
		e, listed := imgs[g.image]
		isLive := g.image == live.String
		if !listed && !isLive && !list.Truncated {
			continue // not on this server: the Deploys table shows it as deleted
		}
		v := VersionOut{ImageID: g.image, Deploys: g.numbers, LastLiveAt: g.lastLive, SharedWith: shared[g.image], Refs: []string{}}
		if listed {
			sv.present[g.image] = true
			v.Refs = append(v.Refs, e.RepoTags...)
			size := e.Size
			v.Size = &size
			sv.sizes[g.image] = size
			out.TotalBytes += size
		}
		if len(v.Refs) == 0 {
			r := g.ref
			if r == "" {
				r = sv.ps.managed[g.image]
			}
			if r != "" {
				v.Refs = []string{r}
			}
		}
		w := ks[g.image]
		switch {
		case isLive && !listed && !list.Truncated:
			v.State = VersionMissing
		case isLive:
			v.State = VersionLive
		case g.image == goingBack.String:
			v.State = VersionForGoingBack
		case w != nil && w.InUse:
			v.State = VersionInUse
		case w != nil && containsID(w.Window, svcID):
			v.State = VersionKept
		case w != nil:
			v.State = VersionKeptElsewhere
		default:
			v.State = VersionOverLimit
		}
		// Same contract as deploys.list (D6): a listed version that is not live is Ready (its
		// image is on this server; the ones marked removed are not here), the live version
		// carries none. IfDeleted is the warning for deleting it.
		if !isLive && !moved {
			v.Rollback = RollbackReady
			if v.SchemaAhead, err = releasesAfter(ctx, h.DB.R, svcID, g.numbers[0]); err != nil {
				return sv, err
			}
		}
		v.IfDeleted = RollbackUnavailable
		if g.pullable {
			v.IfDeleted = RollbackPullAgain
		}
		_, recorded := sv.ps.managed[g.image]
		switch {
		case v.State == VersionForGoingBack:
			v.WhyNot = "Kept for going back"
		case isLive || (w != nil && w.Live):
			v.WhyNot = "Live versions and versions a deploy is using are never deleted"
		case !recorded:
			v.WhyNot = "ServerDock has no record of pulling this image, so it never deletes it"
		case sv.busy:
			v.WhyNot = BusyVersionsMessage
		case v.State == VersionInUse:
			v.WhyNot = "Live versions and versions a deploy is using are never deleted"
		case len(v.SharedWith) > 0:
			v.WhyNot = "Also used by " + strings.Join(v.SharedWith, ", ") + ": delete it there, or lower that service's setting"
		case w != nil:
			// Another app's newest upload, which may never have been live there (so it is not in
			// SharedWith, and not listed there): removing it here would leave its Deploy without it.
			who, err := h.otherServices(ctx, w.Upload, svcID)
			if err != nil {
				return sv, err
			}
			if len(who) > 0 {
				names := strings.Join(who, ", ")
				v.WhyNot = "Also the newest upload of " + names + ", which Deploy there runs: kept until it has a newer upload"
			}
		}
		v.Deletable = v.WhyNot == ""
		sv.numbers[g.image] = g.numbers
		out.Versions = append(out.Versions, v)
	}
	sv.out = out
	return sv, nil
}

// otherServices names the services in ids, leaving out self.
func (h *Housekeeping) otherServices(ctx context.Context, ids []int64, self int64) ([]string, error) {
	var out []string
	for _, id := range ids {
		if id == self {
			continue
		}
		var name string
		if err := h.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, id).Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, nil
}

func containsID(ids []int64, id int64) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// chosen returns the versions a remove request names, or the refusal. all_but_live takes
// every deletable version; an id the service does not have is NotFound, one that cannot
// be deleted is a Conflict (nothing is removed either way).
func (sv svcVersions) chosen(in RemoveVersionsIn) ([]VersionOut, error) {
	if sv.server != "" {
		return nil, actions.Conflict("%s runs on %s: its images there cannot be deleted from here", in.Service, sv.server)
	}
	if sv.busy {
		return nil, actions.Conflict("%s", BusyVersionsMessage)
	}
	if in.AllButLive {
		var out []VersionOut
		for _, v := range sv.out.Versions {
			if v.Deletable {
				out = append(out, v)
			}
		}
		if len(in.ImageIDs) > 0 {
			ids := make([]string, len(out))
			for i, v := range out {
				ids[i] = v.ImageID
			}
			if !sameSet(ids, in.ImageIDs) {
				return nil, actions.ConflictCode(CodeVersionsChanged, "The versions that can be deleted are not the ones you were shown: nothing was removed. Look at them again")
			}
		}
		return out, nil
	}
	have := map[string]VersionOut{}
	for _, v := range sv.out.Versions {
		have[v.ImageID] = v
	}
	var out []VersionOut
	seen := map[string]bool{}
	for _, id := range in.ImageIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		v, ok := have[id]
		if !ok {
			return nil, actions.NotFound("%s is not a version of %s", shortImageID(id), in.Service)
		}
		if _, recorded := sv.ps.managed[id]; !recorded {
			return nil, actions.Conflict("%s is not an image ServerDock recorded from a deploy", shortImageID(id))
		}
		if !v.Deletable {
			return nil, actions.Conflict("version #%d (%s) cannot be deleted: %s", v.Deploys[0], shortImageID(id), v.WhyNot)
		}
		out = append(out, v)
	}
	return out, nil
}

func versionLabel(v VersionOut) string {
	s := fmt.Sprintf("#%d", v.Deploys[0])
	if len(v.Deploys) > 1 {
		also := make([]string, 0, len(v.Deploys)-1)
		for _, n := range v.Deploys[1:] {
			also = append(also, fmt.Sprintf("#%d", n))
		}
		s += ", also " + strings.Join(also, ", ")
	}
	return s
}

func (h *Housekeeping) versionsAction(ctx context.Context, in ServiceRefIn) (VersionsOut, error) {
	sv, err := h.versions(ctx, in.Service)
	if err != nil {
		return VersionsOut{}, err
	}
	return sv.out, nil
}

func (h *Housekeeping) removeVersionsPlan(ctx context.Context, in RemoveVersionsIn) (actions.Plan, error) {
	sv, err := h.versions(ctx, in.Service)
	if err != nil {
		return actions.Plan{}, err
	}
	pl := actions.Plan{}
	if sv.busy {
		return pl, actions.Conflict("%s", BusyVersionsMessage)
	}
	chosen, err := sv.chosen(in)
	if err != nil {
		return pl, err
	}
	var total int64
	for _, v := range chosen {
		step := fmt.Sprintf("remove image %s (%s", shortImageID(v.ImageID), versionLabel(v))
		if v.Size != nil {
			step += "; up to " + sizeText(*v.Size)
			total += *v.Size
		}
		pl.Steps = append(pl.Steps, step+")")
	}
	if in.AllButLive {
		for _, v := range sv.out.Versions {
			if !v.Deletable {
				pl.Steps = append(pl.Steps, fmt.Sprintf("kept: %s (%s)", versionLabel(v), v.WhyNot))
			}
		}
	}
	pl.Summary = fmt.Sprintf("%s would be removed (up to %s).", plural(len(chosen), "version", "versions"), sizeText(total))
	return pl, nil
}

func (h *Housekeeping) removeVersions(ctx context.Context, in RemoveVersionsIn) (RemoveVersionsOut, error) {
	out := RemoveVersionsOut{Service: in.Service, Versions: []RemovedVersionOut{}}
	unlock, err := h.LockRemovals(ctx, false)
	if err != nil {
		return out, err
	}
	defer unlock()
	defer h.removed()
	sv, err := h.versions(ctx, in.Service)
	if err != nil {
		return out, err
	}
	// The busy rule first (R4): any queued or running service job, of any service.
	chosen, err := sv.chosen(in)
	if err != nil {
		return out, err
	}
	// Repair what Docker no longer lists, after the busy check passed (R3).
	rep := h.repairRemoved(ctx, sv.ps)

	removed, gone, refused, unrecorded := 0, 0, 0, rep.failed
	goneUnrecorded := 0
	stopped := rep.stopped
	if stopped {
		chosen = nil
	}
	left := ""
	for _, v := range chosen {
		// The busy rule before EACH removal: a deploy may have started since the check.
		n, berr := busyJobs(ctx, h.DB.R)
		if berr != nil {
			return out, berr
		}
		if n > 0 {
			stopped = true
			left = fmt.Sprintf("a deploy started: %d removed, the rest is left for the next run", removed)
			break
		}
		r := RemovedVersionOut{ImageID: v.ImageID, Deploys: v.Deploys, Size: v.Size}
		err := h.Ops.ImageRemove(ctx, v.ImageID) // never forced
		switch {
		case err == nil:
			r.Outcome = "removed"
		case agentops.IsCode(err, agent.CodeNotFound):
			r.Outcome = "gone"
			gone++
		case agentops.IsCode(err, agent.CodeConflict):
			r.Outcome = "refused"
			refused++
			out.Versions = append(out.Versions, r)
			continue
		default:
			if ctx.Err() != nil {
				return out, ctx.Err()
			}
			return out, actions.Unavailable("Docker did not remove image %s; %d removed before it", shortImageID(v.ImageID), removed)
		}
		wasGone := r.Outcome == "gone"
		if err := h.markRemoved(ctx, v.ImageID); err != nil {
			h.log().Warn("housekeeping: a removed version could not be recorded", "image", shortImageID(v.ImageID), "err", agent.CleanText(err.Error(), 200))
			r.Outcome = "removed_unrecorded"
			unrecorded++
			if wasGone {
				goneUnrecorded++
			}
		}
		if !wasGone {
			removed++
			if v.Size != nil {
				out.FreedBytes += *v.Size
			}
		}
		out.Versions = append(out.Versions, r)
	}
	if stopped && left == "" {
		left = "a deploy started: 0 removed, the rest is left for the next run"
	}
	s := fmt.Sprintf("%s removed (up to %s)", plural(removed, "version", "versions"), sizeText(out.FreedBytes))
	if goneOK := gone - goneUnrecorded; goneOK > 0 {
		s += fmt.Sprintf("; %d already gone from the server", goneOK)
	}
	if goneUnrecorded > 0 {
		s += fmt.Sprintf("; %d already gone, but not recorded", goneUnrecorded)
	}
	if refused > 0 {
		s += fmt.Sprintf("; %d kept: Docker refused it", refused)
	}
	if rep.incomplete {
		s += "; " + repairIncompleteNote
	}
	if left != "" {
		s += "; " + left
	}
	if unrecorded-goneUnrecorded > 0 {
		s += fmt.Sprintf("; %s removed, but not recorded: their rollback may show Ready until the next cleanup records them", plural(unrecorded-goneUnrecorded, "version", "versions"))
	}
	out.Summary = s + "."
	return out, nil
}
