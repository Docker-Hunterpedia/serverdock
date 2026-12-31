package deploy

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// services.promote (plan 0038, track F): the exact image one service runs now goes live on another
// one, with that one's own variables, files, limits and domains. "It worked on staging, now production".

// CodeOtherImage is the 409 of a promote that would replace the program with another one.
const CodeOtherImage = "other_image"

// PromoteIn is the input of services.promote.
type PromoteIn struct {
	Start         bool   `json:"start,omitempty" doc:"of a stopped target: also start it. An API token has to say true; what an administrator stopped needs an administrator"`
	From          string `json:"from" doc:"<project>/<service> whose live version is copied"`
	To            string `json:"to" doc:"<project>/<service> that gets it"`
	Deploy        int    `json:"deploy,omitempty" doc:"the number of the live deploy of from that you saw; when another version runs there now, nothing is promoted (409 live_changed). A signed-in person has to send it, and so does everybody with ack_other_image; a token that leaves out both promotes whatever runs there when the call arrives"`
	AckOtherImage bool   `json:"ack_other_image,omitempty" doc:"needed when the image is another program than the one the target runs: a pulled image of another repository, or one built here that is not shown to be the same app built from the repository, Dockerfile and folder the target has now. It agrees to the version the refusal named: send its number as deploy"`
}

// Validate implements actions.Validator.
func (in PromoteIn) Validate() error {
	if in.Deploy < 0 {
		return errors.New("deploy is a deploy's number")
	}
	for _, ref := range []string{in.From, in.To} {
		if _, _, err := splitRef(ref); err != nil {
			return err
		}
	}
	if strings.EqualFold(in.From, in.To) {
		return errors.New("from and to are the same service: use services.redeploy")
	}
	return nil
}

// PromoteOut is the output of services.promote.
type PromoteOut struct {
	Service string `json:"service" doc:"the target, as <project>/<service>"`
	Deploy  int    `json:"deploy" doc:"the new deploy's number"`
	Job     int64  `json:"job"`
	Status  string `json:"status"`
	Image   string `json:"image" doc:"the image reference the live version of from was made with; the deploy runs exactly that image"`
	Notice  string `json:"notice"`
}

func builtHere(ref string) bool {
	r, err := policy.ParseRef(ref)
	return err == nil && strings.EqualFold(r.Host, build.ImageHost)
}

func (d *svcDeps) promote(ctx context.Context, c actions.Call, in PromoteIn) (PromoteOut, error) {
	from, err := d.load(ctx, d.DB.R, in.From)
	if err != nil {
		return PromoteOut{}, err
	}
	to, err := d.load(ctx, d.DB.R, in.To)
	if err != nil {
		return PromoteOut{}, err
	}
	if !strings.EqualFold(from.server.String, to.server.String) {
		return PromoteOut{}, actions.Conflict("%s and %s run on different servers: a version can be promoted on one server only", in.From, in.To)
	}
	for _, r := range []svcRow{from, to} {
		if r.database {
			return PromoteOut{}, actions.Conflict("%s/%s is a database: a database is not promoted", r.project, r.name)
		}
	}
	if !from.activeDeploy.Valid {
		return PromoteOut{}, actions.Conflict("%s has no live version to promote; deploy it first", in.From)
	}
	// A person confirms one version in a dialog, and an acknowledgement agrees to the one version
	// that was named: no other one is promoted for them.
	if (c.Actor.Kind() == actions.KindUser || in.AckOtherImage) && in.Deploy == 0 {
		return PromoteOut{}, actions.ConflictCode(CodeLiveChanged, "say which live deploy of %s you were shown (deploy), or reload the page: nothing was promoted", in.From)
	}
	if err := liveAsSeen(in.From, from, in.Deploy); err != nil {
		return PromoteOut{}, err
	}
	src, err := d.sourceByNumber(ctx, d.DB.R, from.id, int(from.activeNumber.Int64))
	if err != nil {
		return PromoteOut{}, err
	}
	live, err := pinned(src.snapshot, src.imageID, src.repoDigest)
	if err != nil {
		return PromoteOut{}, err
	}
	f, err := loadFrozen(ctx, d.DB.R, to.id)
	if err != nil {
		return PromoteOut{}, err
	}
	if err := f.refuseLost(); err != nil {
		return PromoteOut{}, err
	}
	// The target's own settings, and the image of the source: only what says which program runs is copied.
	snap := d.snapshotOf(to, live.ImageRef, f)
	snap.ImageID, snap.RepoDigest, snap.Commit = live.ImageID, live.RepoDigest, live.Commit
	unused, err := d.promoteFile(ctx, from, to, live, &snap, f)
	if err != nil {
		return PromoteOut{}, err
	}
	if err := snap.Validate(); err != nil {
		return PromoteOut{}, actions.InvalidInput("%v", err)
	}

	// The same rule as for changing the image (services.set_source): another program needs an admin who
	// says so. sameProgram says what the same program is.
	rules := func(q queryer, targetImage string) (other bool, err error) {
		same, cause, err := d.sameProgram(ctx, q, to.id, targetImage, live.ImageRef, live.ImageID)
		if err != nil || same {
			return false, err
		}
		why := "the live version of " + in.From + " is from another image repository than " + in.To
		again := ""
		if cause != "" {
			why = "ServerDock cannot show that the live version of " + in.From + " is the same program as " + in.To + " (" + cause + ")"
			again = ": build it again"
		}
		if !isAdmin(c.Actor) {
			if again != "" {
				again += ", or"
			} else {
				again = ":"
			}
			return true, &actions.DeniedError{Reason: why + again + " promoting it needs an administrator"}
		}
		if !in.AckOtherImage {
			return true, actions.ConflictCode(CodeOtherImage, "%s: promoting it may replace the program. It would be deploy #%d of %s (%s). Send ack_other_image with deploy %d to go on",
				why, from.activeNumber.Int64, in.From, live.ImageRef, from.activeNumber.Int64)
		}
		return true, nil
	}
	if _, err := rules(d.DB.R, to.imageRef); err != nil {
		return PromoteOut{}, err
	}
	if err := d.bindGate(ctx, d.DB.R, c, to.id); err != nil {
		return PromoteOut{}, err
	}

	notice := ""
	q, err := d.queueFrom(ctx, c, to, "deploy", 0, snap, f, true, func(ctx context.Context, tx *sql.Tx, _ frozen) error {
		// Again, on what both services are now: the live version of the source and the image and mounts of the target.
		var liveID sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT active_deploy_id FROM services WHERE id = ?`, from.id).Scan(&liveID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if liveID.Int64 != src.id {
			return actions.ConflictCode(CodeLiveChanged, "the live version of %s changed while this request was being queued; try again", in.From)
		}
		// The source is only read, but a moved app's version is not the one to hand on.
		if err := mayRun(ctx, tx, d.Hooks, from.id, 0, nil); err != nil {
			return err
		}
		var image string
		if err := tx.QueryRowContext(ctx, `SELECT image_ref FROM services WHERE id = ?`, to.id).Scan(&image); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return actions.NotFound("the service no longer exists")
			}
			return err
		}
		other, err := rules(tx, image)
		if err != nil {
			return err
		}
		if err := d.bindGate(ctx, tx, c, to.id); err != nil {
			return err
		}
		if err := accessGate(ctx, tx, c, to.id, d.Now()); err != nil {
			return err
		}
		if other {
			if err := autoupdate.TurnOff(ctx, tx, to.id, "a version of "+in.From+" was promoted, which is from another image repository"); err != nil {
				return err
			}
		}
		git, err := hasGit(ctx, tx, to.id)
		switch {
		case err != nil:
			return err
		case git:
			notice = "The next build of " + in.To + " replaces this version."
			return nil
		case builtHere(live.ImageRef):
			notice = "The next plain deploy of " + in.To + " uses its own image again: an image built here cannot be pulled."
			return nil
		}
		if image != live.ImageRef {
			notice = "The image of " + in.To + " is now " + live.ImageRef + ": its next plain deploy pulls what that name points to then."
		}
		_, err = tx.ExecContext(ctx, `UPDATE services SET image_ref = ?, updated_at = ? WHERE id = ?`, live.ImageRef, d.stamp(), to.id)
		return err
	})
	if err != nil {
		return PromoteOut{}, err
	}
	if unused {
		notice = strings.TrimSpace(notice + " " + in.To + " does not read serverdock.toml, so the version runs without the settings of its file.")
	}
	return PromoteOut{Service: q.Service, Deploy: q.Deploy, Job: q.Job, Status: q.Status, Image: live.ImageRef, Notice: notice}, nil
}

// promoteFile gives the target the file of the promoted version, when it reads one: a copy of
// the source's, sealed for the target. unused: the version has a file and the target does not
// read it.
func (d *svcDeps) promoteFile(ctx context.Context, from, to svcRow, live Snapshot, snap *Snapshot, target frozen) (unused bool, err error) {
	if live.ConfigFileID == 0 {
		return false, nil
	}
	source, err := loadFrozen(ctx, d.DB.R, from.id)
	if err != nil {
		return false, err
	}
	upload, err := fromUpload(ctx, d.DB.R, live.ImageID)
	if err != nil {
		return false, err
	}
	// Without a Git source the file counts for an uploaded version, as long as it did not
	// come from a service that has one.
	if !target.configOn(upload && !source.git) {
		return true, nil
	}
	if target.git {
		path := ""
		if !upload && source.configPath != nil {
			path = *source.configPath
		}
		if path != *target.configPath {
			return false, actions.Conflict("%s/%s and %s/%s keep serverdock.toml in different places; give them the same path, or switch it off on %s/%s", from.project, from.name, to.project, to.name, to.project, to.name)
		}
	}
	data, err := openConfig(ctx, d.DB.R, d.Box, from.id, live.ConfigFileID)
	if err != nil {
		return false, err
	}
	var id int64
	if err := d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		id, err = storeConfig(ctx, tx, d.Box, to.id, data, d.stamp())
		return err
	}); err != nil {
		return false, err
	}
	return false, d.applyFile(ctx, to.id, id, snap, target, false)
}

// CodeLiveChanged is the 409 code of an action on a live version that is not the live one any more.
const CodeLiveChanged = "live_changed"

// liveAsSeen refuses when the caller saw another live deploy of ref than the one of r (0: it says none).
func liveAsSeen(ref string, r svcRow, seen int) error {
	if seen == 0 || r.activeNumber.Valid && r.activeNumber.Int64 == int64(seen) {
		return nil
	}
	return actions.ConflictCode(CodeLiveChanged, "Deploy #%d of %s is not the live one any more: nothing was changed. Look at it again", seen, ref)
}

func registerPromoteActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[PromoteIn, PromoteOut]{
		Name: "services.promote", Summary: "Deploy the exact image one service runs now on another service of the same server, with the target's own variables, files, limits and domains. Another program needs an administrator and ack_other_image. An image built here is the same program only when the same app built it, in an environment of the same project, from the repository, Dockerfile and folder the target has now.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, Target: func(in PromoteIn) string { return in.To },
		Execute: func(ctx context.Context, c actions.Call, in PromoteIn) (PromoteOut, error) {
			return d.promote(withStart(ctx, in.Start), c, in)
		},
	})
	actions.Register(r, actions.Def[CloneIn, CloneOut]{
		Name: "projects.clone", Summary: "Make a new project with the same services: settings, variables, files and empty volumes. Nothing is deployed; domains, public ports, bind mounts, data and histories are not copied, databases get new passwords. Needs a signed-in session; API tokens cannot run it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, Target: func(in CloneIn) string { return in.To },
		Execute: func(ctx context.Context, c actions.Call, in CloneIn) (CloneOut, error) { return d.clone(ctx, c, in) },
	})
}
