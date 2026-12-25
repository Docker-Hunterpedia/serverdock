package backup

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
	"github.com/Docker-Hunterpedia/serverdock/internal/databases"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The check and the try before a major-version upgrade (plan 0042, D, "Before the upgrade").

// UpgradeOps is what an upgrade asks the local agent besides Ops: *agentops.Client has it.
type UpgradeOps interface {
	DBCheck(ctx context.Context, a agentops.DBCheckArgs) (agentops.DBCheckResult, error)
	ImagePull(ctx context.Context, ref string, stall time.Duration, onProgress func(agentops.PullProgress)) (agentops.PullResult, error)
	ServerInfo(ctx context.Context) (agent.ServerInfoResult, json.RawMessage, error)
}

// TryValid is how long a passed try of a version allows the upgrade to it.
const TryValid = 7 * 24 * time.Hour

// UpgradeCheckIn is the input of databases.upgrade_check and databases.upgrade_try.
type UpgradeCheckIn struct {
	Service string `json:"service" doc:"<project>/<service> of a database"`
}

// Validate implements actions.Validator.
func (in UpgradeCheckIn) Validate() error {
	if !strings.Contains(in.Service, "/") {
		return errors.New("service must look like <project>/<service>")
	}
	return nil
}

// UpgradeCheckOut is the output of databases.upgrade_check.
type UpgradeCheckOut struct {
	Service string   `json:"service"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Image   string   `json:"image" doc:"the image of the new version"`
	Facts   []string `json:"facts" doc:"what holds for every upgrade: downtime, the kept volume, what a failed one does"`
	// Problems stop the upgrade; an empty list means it can be tried.
	Problems []string        `json:"problems"`
	Losses   []string        `json:"losses" doc:"what would not come along; databases.upgrade needs every line in acknowledged"`
	Notes    []string        `json:"notes,omitempty" doc:"what the check could not find out; nothing here stops the upgrade"`
	TriedAt  string          `json:"tried_at,omitempty" doc:"when a try of this version last passed, within the last 7 days"`
	Try      *RestoreTestOut `json:"try,omitempty" doc:"the newest try of this version, whatever its state; absent: never tried"`
}

func (d *Deps) upgradeOps() (UpgradeOps, error) {
	ops, ok := d.Ops.(UpgradeOps)
	if !ok {
		return nil, actions.Unavailable("the local agent is not available")
	}
	return ops, nil
}

// upgradable is the database and the versions of its upgrade.
func (d *Deps) upgradable(ctx context.Context, ref string) (databases.Info, databases.EngineVersion, databases.EngineVersion, error) {
	var from, to databases.EngineVersion
	info, err := d.db(ctx, ref)
	if err != nil {
		return info, from, to, err
	}
	var version, server sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT x.engine_version, p.server_name FROM databases x JOIN services s ON s.id = x.service_id
		JOIN projects p ON p.id = s.project_id WHERE x.service_id = ?`, info.ServiceID).Scan(&version, &server); err != nil {
		return info, from, to, err
	}
	if server.Valid {
		return info, from, to, actions.Conflict("upgrades are not available for a database on an enrolled server")
	}
	from, to, err = databases.UpgradeOf(info.Engine, version.String)
	if err != nil {
		return info, from, to, actions.Conflict("%s", err)
	}
	return info, from, to, nil
}

// triedAt is when a try of the version last passed, if it is still valid.
func (d *Deps) triedAt(ctx context.Context, service int64, version string) (string, error) {
	var at sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT max(finished_at) FROM restore_tests WHERE service_id = ? AND engine_version = ? AND state = 'passed' AND finished_at > ?`,
		service, version, d.Now().Add(-TryValid).UTC().Format(timeLayout)).Scan(&at)
	return at.String, err
}

// checkEnv are the variables db_check signs in with: the template's, from the live version.
func checkEnv(info databases.Info, live map[string]string) []string {
	t, _ := databases.TemplateFor(info.Engine)
	var env []string
	for _, n := range []string{t.UserVar, t.PassVar, t.DBVar, t.RootVar} {
		if n != "" && live[n] != "" {
			env = append(env, n+"="+live[n])
		}
	}
	return env
}

// liveContainer is the running container of the database's live deploy.
func (d *Deps) liveContainer(ctx context.Context, service, deployID int64) (string, error) {
	list, err := d.Ops.ContainerList(ctx)
	if err != nil {
		return "", actions.Unavailable("Docker could not list the containers")
	}
	svc, want := strconv.FormatInt(service, 10), strconv.FormatInt(deployID, 10)
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != want {
			continue
		}
		if st, err := d.Ops.ContainerInspect(ctx, c.ID); err == nil && st.Owned && st.Running {
			return c.ID, nil
		}
	}
	return "", actions.Conflict("the database is not running: deploy it first")
}

// upgradeCheck looks at everything an upgrade needs without changing the database. Looking
// at an SFTP target that was never used sets its folder up with the marker file.
func (d *Deps) upgradeCheck(ctx context.Context, in UpgradeCheckIn) (UpgradeCheckOut, error) {
	var out UpgradeCheckOut
	info, from, to, err := d.upgradable(ctx, in.Service)
	if err != nil {
		return out, err
	}
	ops, err := d.upgradeOps()
	if err != nil {
		return out, err
	}
	out = UpgradeCheckOut{Service: in.Service, From: from.Version, To: to.Version, Image: to.Image, Problems: []string{}, Losses: []string{}, Facts: deploy.UpgradeFacts(info.Engine, from.Version)}
	pooler, err := deploy.PoolerNotes(ctx, d.DB.R, info.ServiceID)
	if err != nil {
		return out, err
	}
	out.Facts = append(out.Facts, pooler...)
	problem := func(format string, a ...any) {
		out.Problems = append(out.Problems, agent.CleanText(fmt.Sprintf(format, a...), 300))
	}

	var imageRef sql.NullString
	if err := d.DB.R.QueryRowContext(ctx, `SELECT json_extract(d.snapshot_json, '$.image_ref') FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`,
		info.ServiceID).Scan(&imageRef); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, err
	}
	live, err := deploy.Live(ctx, d.DB, d.Box, info.ServiceID)
	switch {
	case errors.Is(err, deploy.ErrNotLive):
		problem("the database has no live version: deploy it first")
	case err != nil:
		return out, actions.Conflict("the database's variables cannot be read")
	case deploy.CheckPGData(info.Engine, live.Env) != nil:
		problem("%s", deploy.CheckPGData(info.Engine, live.Env))
	case imageRef.String != from.Image:
		problem("it runs %s: only ServerDock's own image of version %s (%s) can be upgraded", imageRef.String, from.Version, from.Image)
	default:
		container, err := d.liveContainer(ctx, info.ServiceID, live.Deploy)
		if err != nil {
			problem("%s", userMessage(err))
			break
		}
		res, err := ops.DBCheck(ctx, agentops.DBCheckArgs{Container: container, Service: info.ServiceID, Engine: info.Engine, Env: agentops.Hide(checkEnv(info, live.Env))})
		switch {
		case err != nil:
			problem("the database could not be asked: %s", opText(err))
		case !res.OK:
			problem("the stored password does not work: %s", res.Detail)
		default:
			out.Losses = databases.Losses(res)
			for _, n := range res.NoLoad {
				problem("cannot be loaded into MySQL 9.7: %s uses MD5(), SHA1() or SHA(), which it does not allow there. Change it first (SHA2() stays)", n)
			}
			for _, b := range res.Blockers {
				role, _, _ := strings.Cut(b, " owns ")
				// Longer than the others: what helps, and what it means, must not be cut off.
				out.Problems = append(out.Problems, agent.CleanText(fmt.Sprintf("the role %s: loading the data would run its code with all rights. Upgrade by hand, or read what it owns and then run REASSIGN OWNED BY %s TO %s in each database named. That does not make the code safe: it becomes the database user's own, and a SECURITY DEFINER function then runs with all rights for whoever may call it", b, role, info.User), 600))
			}
		}
	}

	size, err := d.newestSize(ctx, info.ServiceID)
	if err != nil {
		return out, err
	}
	if p := d.targetAnswers(ctx, info.ServiceID); p != "" {
		problem("%s", p)
	}
	if size == 0 {
		out.Notes = append(out.Notes, "the size of the data is not known, as there is no verified backup: whether the disk is large enough shows only during the upgrade")
	}
	// The dump is loaded into a second copy of the data, beside the old one.
	if si, _, err := ops.ServerInfo(ctx); err != nil || si.DockerRootFreeBytes == agent.FreeUnknown {
		problem("the free disk space of Docker cannot be read")
	} else if need := size*agentops.DiskFactor(info.Engine) + agentops.MinFreeBytes; si.DockerRootFreeBytes < need {
		problem("not enough disk space: about %d MB are needed for the new copy of the data and %d MB are free", need>>20, si.DockerRootFreeBytes>>20)
	}
	if out.TriedAt, err = d.triedAt(ctx, info.ServiceID, to.Version); err != nil {
		return out, err
	}
	if out.Try, err = d.newestTest(ctx, `engine_version = ?`, info.ServiceID, to.Version); err != nil {
		return out, err
	}
	return out, nil
}

// newestSize is the raw size of the newest verified backup, 0 when there is none.
func (d *Deps) newestSize(ctx context.Context, service int64) (int64, error) {
	var n sql.NullInt64
	err := d.DB.R.QueryRowContext(ctx, `SELECT raw_bytes FROM backups WHERE service_id = ? AND state = 'verified' ORDER BY id DESC LIMIT 1`, service).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n.Int64, err
}

// targetAnswers is "" when the database's backup target answers, else why not: the upgrade
// writes its backup there before anything else.
func (d *Deps) targetAnswers(ctx context.Context, service int64) string {
	t, err := d.targetFor(ctx, service)
	if err != nil {
		return "there is no usable backup target: " + d.clean(err, "")
	}
	// An SFTP folder never used yet is set up here, as the first backup would.
	if err := d.ensurePlaced(ctx, &t); err != nil {
		return "the backup target cannot be used: " + d.clean(err, t.secret())
	}
	o, err := d.openTarget(t)
	if err != nil {
		return "the backup target cannot be used: " + d.clean(err, t.secret())
	}
	defer o.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if _, err := o.HeadObject(ctx, t.Prefix+"serverdock-test-probe"); err != nil {
		return "the backup target did not answer: " + d.clean(err, t.secret())
	}
	return ""
}

func userMessage(err error) string {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return ue.Msg
	}
	return "it failed"
}

func opText(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Msg
	}
	return "no answer"
}

// queueTry queues a restore test of the newest backup with the new version's image.
func (d *Deps) queueTry(ctx context.Context, c actions.Call, in UpgradeCheckIn) (QueuedOut, error) {
	info, from, to, err := d.upgradable(ctx, in.Service)
	if err != nil {
		return QueuedOut{}, err
	}
	if _, err := d.upgradeOps(); err != nil {
		return QueuedOut{}, err
	}
	if err := d.needTarget(ctx, info.ServiceID); err != nil {
		return QueuedOut{}, err
	}
	var backup int64
	err = d.DB.R.QueryRowContext(ctx, `SELECT id FROM backups WHERE service_id = ? AND state = 'verified' AND missing_at IS NULL
		AND COALESCE(engine_version, ?) = ? ORDER BY id DESC LIMIT 1`, info.ServiceID, from.Version, from.Version).Scan(&backup)
	if errors.Is(err, sql.ErrNoRows) {
		return QueuedOut{}, actions.Conflict("%s has no verified backup of version %s to try with: back it up first", in.Service, from.Version)
	}
	if err != nil {
		return QueuedOut{}, err
	}
	if pending, err := d.testPending(ctx, info.ServiceID); err != nil {
		return QueuedOut{}, err
	} else if pending {
		return QueuedOut{}, actions.Conflict("a restore test of %s is already queued or running", in.Service)
	}
	payload, _ := json.Marshal(jobs.RestoreTestPayload{Service: info.ServiceID, Backup: backup, Version: to.Version})
	job, err := d.Jobs.Enqueue(ctx, jobs.NewJob{Kind: jobs.KindRestoreTest, LockKey: jobs.RestoreTestLockKey, Actor: jobs.ActorOf(c.Actor),
		Payload: payload, TimeoutS: jobs.BackupJobTimeoutS})
	if err != nil {
		return QueuedOut{}, err
	}
	return QueuedOut{Service: in.Service, Job: job, Status: "queued"}, nil
}

// tryImage pulls the image of the version that is tried and returns its id.
func (d *Deps) tryImage(ctx context.Context, engine, version string) (string, string, error) {
	i := slices.IndexFunc(databases.Versions(engine), func(v databases.EngineVersion) bool { return v.Version == version })
	ops, ok := d.Ops.(UpgradeOps)
	if i < 0 || !ok {
		return "", "", notRunf("this version cannot be tried")
	}
	ref := databases.Versions(engine)[i].Image
	res, err := ops.ImagePull(ctx, ref, 0, nil)
	if err != nil {
		return "", "", notRunf("the image %s could not be pulled: %s", ref, agent.CleanText(opText(err), 200))
	}
	return res.ImageID, ref, nil
}

func registerUpgradeChecks(r *actions.Registry, d *Deps) {
	actions.Register(r, actions.Def[UpgradeCheckIn, UpgradeCheckOut]{
		Name: "databases.upgrade_check", Summary: "Check whether a database can be upgraded to the next major version ServerDock offers: it signs in to the live database with the stored password and lists what would not come along, and looks at the backup target and the free disk space. Changes nothing in the database; an SFTP folder that was never used is set up with a small marker file.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, Target: func(in UpgradeCheckIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in UpgradeCheckIn) (UpgradeCheckOut, error) {
			return d.upgradeCheck(ctx, in)
		},
	})
	actions.Register(r, actions.Def[UpgradeCheckIn, QueuedOut]{
		Name: "databases.upgrade_try", Summary: "Try an upgrade without downtime: the newest backup is restored into a throwaway container of the new version, which has no network, read back and removed. Poll backups.list.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in UpgradeCheckIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in UpgradeCheckIn) (QueuedOut, error) {
			return d.queueTry(ctx, c, in)
		},
	})
	registerUpgrade(r, d)
}
