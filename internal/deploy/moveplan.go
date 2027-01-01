package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0046 A, "moves.plan" and every refusal. It changes nothing. moves.move asks it again in
// the transaction that makes the new app.

// localName is how an input names this server.
const localName = "local"

// defaultHoldMin is how long the app may be down before the move gives up.
const defaultHoldMin, maxHoldMin = 30, 360

const busyMessage = "a deploy, restart or other job of this app is queued or running"

// The ticks a move or a copy can ask for.
const (
	tickImage    = "image_unconfirmed"
	tickSiblings = "siblings"
	tickLeaves   = "leaves_shared"     // shared networks cannot follow to another server
	tickJoins    = "joins_network"     // a network of the same name in the project it moves into
	tickTwice    = "runs_twice"        // a copy only
	tickLive     = "files_may_not_fit" // a copy of volumes only
	tickSource   = "source_changed"
	tickShared   = "shared_differ"
	// tickLess is accepted after a try in which less than half of a volume arrived; no plan
	// asks for it.
	tickLess = "less_arrived"
)

// engineShown is how a warning names an engine that an image says it carries.
var engineShown = map[string]string{"postgres": "PostgreSQL", "mysql": "MySQL", "redis": "Redis", "mongodb": "MongoDB", "clickhouse": "ClickHouse"}

// The modes of app_moves.
const (
	modeMove = "move"
	modeCopy = "copy"
)

// MoveIn is the input of moves.plan and moves.move.
type MoveIn struct {
	Service     string   `json:"service" doc:"<project>/<service>"`
	Server      string   `json:"server" doc:"the server to move to; \"local\" is this one"`
	Project     string   `json:"project,omitempty" doc:"the new project's name; one is chosen when absent"`
	MaxMin      int      `json:"max_down_min,omitempty" doc:"give up and go on as before after this many minutes of outage (1 to 360, default 30)"`
	Accept      []string `json:"accept,omitempty" doc:"the keys of the ticks that the plan asks for"`
	Plan        string   `json:"plan,omitempty" doc:"moves.move: the plan value of the moves.plan answer that was read"`
	AcceptNames []string `json:"accept_names,omitempty" doc:"the names on other servers that a DNS check on the new server covers, as the refusal names_covered listed them"`
	KeepName    bool     `json:"keep_name,omitempty" doc:"the new project takes the old one's name, and the old one the new name: only when this is the last app of the project to move"`
	// Mode is what moves.plan is asked about; moves.move and moves.copy are one each.
	Mode    string `json:"mode,omitempty" enum:"move,copy" doc:"moves.plan only: move (the default) or copy"`
	Secrets string `json:"secrets,omitempty" enum:"copy,names" doc:"of a copy: copy (the default) takes the secret variables and files, names leaves them out"`
}

func (in MoveIn) mode() string {
	if in.Mode == "" {
		return modeMove
	}
	return in.Mode
}

// CopyIn is the input of moves.copy.
type CopyIn struct {
	Service string   `json:"service" doc:"<project>/<service>"`
	Server  string   `json:"server" doc:"the server to copy to; \"local\" is this one"`
	Project string   `json:"project,omitempty" doc:"the new project's name; one is chosen when absent"`
	Secrets string   `json:"secrets,omitempty" enum:"copy,names" doc:"copy (the default) takes the secret variables and files, names leaves them out"`
	Accept  []string `json:"accept,omitempty" doc:"the keys of the ticks that the plan asks for"`
	Plan    string   `json:"plan,omitempty" doc:"the plan value of the moves.plan answer (mode copy) that was read"`
}

func (in CopyIn) move() MoveIn {
	return MoveIn{Service: in.Service, Server: in.Server, Project: in.Project, Secrets: in.Secrets, Accept: in.Accept, Plan: in.Plan, Mode: modeCopy}
}

// Validate implements actions.Validator.
func (in CopyIn) Validate() error { return in.move().Validate() }

// Validate implements actions.Validator.
func (in MoveIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Server == "" || len(in.Server) > 64 {
		return errors.New("server must name a server, or \"local\"")
	}
	if in.Project != "" {
		if err := policy.ValidateName(in.Project); err != nil {
			return fmt.Errorf("project: %w", err)
		}
	}
	if len(in.AcceptNames) > domains.MaxTotal {
		return errors.New("accept_names holds more names than there can be")
	}
	if in.MaxMin < 0 || in.MaxMin > maxHoldMin {
		return errors.New("max_down_min must be 1 to 360")
	}
	if len(in.Plan) > 64 {
		return errors.New("plan is the value that moves.plan answered")
	}
	if len(in.Accept) > 8 {
		return errors.New("too many ticks")
	}
	switch {
	case in.mode() != modeMove && in.mode() != modeCopy:
		return errors.New("mode must be move or copy")
	case in.Secrets != "" && in.Secrets != CloneCopySecrets && in.Secrets != CloneSecretNames:
		return errors.New("secrets must be copy or names")
	case in.mode() == modeMove && in.Secrets == CloneSecretNames:
		return errors.New("a move takes the secret variables and files with it")
	case in.mode() == modeCopy && (in.KeepName || in.MaxMin != 0):
		return errors.New("a copy stops nothing and takes no name: keep_name and max_down_min are for a move")
	}
	return nil
}

func (in MoveIn) holdMin() int {
	// A copy stops nothing: it gets as long as one volume copy may take (agentops).
	if in.mode() == modeCopy {
		return maxHoldMin
	}
	if in.MaxMin == 0 {
		return defaultHoldMin
	}
	return in.MaxMin
}

// server is the target as projects.server_name holds it: "" is this server.
func (in MoveIn) server() string {
	if strings.EqualFold(in.Server, localName) {
		return ""
	}
	return in.Server
}

// MoveTick is a question that moves.move needs answered by its key.
type MoveTick struct {
	Key  string `json:"key"`
	Text string `json:"text"`
}

// MovePlanOut is what a move would do.
type MovePlanOut struct {
	Service string `json:"service"`
	From    string `json:"from" doc:"the server it runs on"`
	To      string `json:"to"`
	Project string `json:"project" doc:"the project the app will be in"`
	// CanKeepName: the form offers the tick.
	CanKeepName bool             `json:"can_keep_name" doc:"this takes the last app of the project with it, so keep_name is possible"`
	Goes        []string         `json:"goes,omitempty" doc:"of a copy: the names of the secrets and what else holds some that go to the other server"`
	CanCopy     bool             `json:"can_copy" doc:"whether this ServerDock can copy an app (moves.copy), in either mode"`
	Ready       bool             `json:"ready" doc:"nothing blocks it"`
	Blocks      []string         `json:"blocks"`
	Ticks       []MoveTick       `json:"ticks"`
	Volumes     []string         `json:"volumes" doc:"the volumes whose contents are copied"`
	Sizes       map[string]int64 `json:"volume_bytes,omitempty" doc:"the size of each volume; one that is absent could not be read"`
	Free        *int64           `json:"free_bytes,omitempty" doc:"free on the new server's Docker disk"`
	Domains     []MoveDomain     `json:"domains" doc:"each domain: how the new server has its certificate and what happens to its DNS record"`
	Covered     []string         `json:"covered_names" doc:"names of apps on other servers that the new server could then get certificates for: send them back in accept_names"`
	Image       string           `json:"image" doc:"how the new server gets the image"`
	Outage      string           `json:"outage"`
	Stays       []string         `json:"stays" doc:"what stays behind"`
	Variables   int              `json:"variables" doc:"how many variables the new server will hold"`
	Secrets     int              `json:"secrets" doc:"how many of them are secret"`
	Files       int              `json:"files" doc:"how many config files the new server will hold"`
	Plan        string           `json:"plan" doc:"give it to moves.move or moves.copy: it is refused with plan_changed when the plan is another one by then"`
}

// moveSubject is what a plan found, for moves.move.
type moveSubject struct {
	app            int64
	project, name  string
	projectID      int64
	from, to       string // server names, "" is this server
	newProject     int64  // 0: to be made
	newName        string
	fromPin, toPin machine
	live           int64
	snap           Snapshot
	shared         sharedIDs // the shared variables a deploy of the app would use now
	destShared     sharedIDs // with keep_name: the current sets of the project it goes to
	ref            string    // the image reference the new server pulls
	commit         string    // set instead of ref: the recorded commit that is built again
	mode, secrets  string
	volumes        int
}

// machine pins the enrolled server a person confirmed; zero is this server.
type machine struct{ instance, serial string }

var errNoMachine = errors.New("the server is not enrolled, or was never connected")

// pinOf is the machine that the server's name means now.
func pinOf(ctx context.Context, q jobs.RowQuerier, server string) (machine, error) {
	var m machine
	if server == "" {
		return m, nil
	}
	var instance, serial sql.NullString
	err := q.QueryRowContext(ctx, `SELECT instance_id, cert_serial FROM servers WHERE name = ? AND state = 'enrolled'`, server).Scan(&instance, &serial)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (instance.String == "" || serial.String == "") {
		return m, errNoMachine
	}
	return machine{instance.String, serial.String}, err
}

func serverShown(s string) string {
	if s == "" {
		return localName
	}
	return s
}

type moveQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// judgeMove reads what a move of in.Service to in.Server would take, and every reason against
// it that the database knows. own is the move that asks again from its own job (0: none).
func (d *svcDeps) judgeMove(ctx context.Context, q moveQuerier, in MoveIn, own int64) (MovePlanOut, moveSubject, error) {
	out := MovePlanOut{Service: in.Service, Blocks: []string{}, Ticks: []MoveTick{}, Volumes: []string{}, Domains: []MoveDomain{}, Covered: []string{}, Stays: []string{
		"deploy history, builds, logs, metrics, old backups and kept volumes", "audit entries, alert routing, API tokens limited to this app, automatic update rules and the log access of AI clients to this project"}}
	var s moveSubject
	block := func(format string, a ...any) { out.Blocks = append(out.Blocks, fmt.Sprintf(format, a...)) }
	s.mode, s.secrets = in.mode(), cmp.Or(in.Secrets, CloneCopySecrets)
	out.CanCopy = d.Hooks != nil && d.Hooks.Copies
	app, err := d.load(ctx, q, in.Service)
	if err != nil {
		return out, s, err
	}
	s.app, s.project, s.name, s.to = app.id, app.project, app.name, in.server()
	out.From, out.To = "", serverShown(s.to)
	var fromServer, envOf sql.NullString
	var live, publicPort sql.NullInt64
	var attention sql.NullString
	var held, static bool
	if err := q.QueryRowContext(ctx, `SELECT p.id, p.server_name, p.environment_of, s.active_deploy_id, s.public_port, s.needs_attention, s.restore_hold, s.static_json IS NOT NULL
		FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, app.id).
		Scan(&s.projectID, &fromServer, &envOf, &live, &publicPort, &attention, &held, &static); err != nil {
		return out, s, err
	}
	s.from, s.live = fromServer.String, live.Int64
	switch saved, err := notDeployed(ctx, d, q, app); {
	case err != nil:
		return out, s, err
	// A queued copy froze its settings: what is saved on the original afterwards is not its.
	case saved && (own == 0 || s.mode == modeMove):
		block("the app has saved changes that are not deployed: deploy them first, or undo them")
	}
	out.From = serverShown(s.from)
	if strings.EqualFold(s.from, s.to) {
		block("the app already runs on %s", out.To)
	}
	for _, m := range []struct {
		server string
		pin    *machine
	}{{s.from, &s.fromPin}, {s.to, &s.toPin}} {
		pin, err := pinOf(ctx, q, m.server)
		switch {
		case errors.Is(err, errNoMachine):
			block("%s is not an enrolled server that has connected", agent.CleanText(m.server, 64))
		case err != nil:
			return out, s, err
		default:
			*m.pin = pin
		}
	}
	// The app itself. A database's files are not copied while it runs (plan 0042's rule).
	database := "a managed database cannot be moved"
	if s.mode == modeCopy {
		database = "a database is not copied by its files while it runs, and ServerDock cannot yet restore a backup of it into another database: dump it with its own tools and load the dump into the new one by hand"
	}
	for _, c := range []struct{ query, why string }{
		{`SELECT EXISTS (SELECT 1 FROM databases WHERE service_id = ?1)`, database},
		{`SELECT EXISTS (SELECT 1 FROM db_poolers WHERE service_id = ?1)`, "a database's connection pooler cannot be moved"},
		{`SELECT EXISTS (SELECT 1 FROM services WHERE id = ?1 AND stopped_at IS NOT NULL)`, stoppedMessage},
		{`SELECT EXISTS (SELECT 1 FROM compose_stacks c JOIN services s ON s.project_id = c.project_id WHERE s.id = ?1)`, "an app of a Compose project cannot be moved"},
		{`SELECT EXISTS (SELECT 1 FROM domains WHERE service_id = ?1 AND kind = 'panel')`, "the panel's domain does not move"},
		{`SELECT EXISTS (SELECT 1 FROM spare_volumes WHERE service_id = ?1 AND state = 'found')`, foundVolumeMessage},
		{`SELECT EXISTS (SELECT 1 FROM jobs WHERE lock_key = 'service:' || ?1 AND state IN ('queued', 'running'))`, busyMessage},
		{`SELECT EXISTS (SELECT 1 FROM previews v JOIN services s ON s.project_id = v.project_id WHERE s.id = ?1)`, "a preview cannot be moved"},
		{`SELECT EXISTS (SELECT 1 FROM preview_settings x JOIN services s ON s.project_id = x.project_id WHERE s.id = ?1 AND x.enabled)`, "previews are on for this project: turn them off first"},
		{`SELECT EXISTS (SELECT 1 FROM previews v JOIN projects p ON p.name = v.base_project JOIN services s ON s.project_id = p.id WHERE s.id = ?1 AND v.state <> 'closed')`, "this project has previews that are not closed: remove them first"},
	} {
		// A job of the app that was queued since the move was does not stop it: it waits for
		// the lock and is then refused.
		if own != 0 && c.why == busyMessage {
			continue
		}
		var yes bool
		if err := q.QueryRowContext(ctx, c.query, app.id).Scan(&yes); err != nil {
			return out, s, err
		}
		if yes {
			block("%s", c.why)
		}
	}
	var open sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT MIN(mode) FROM app_moves WHERE id <> ?2 AND state IN ('preparing', 'running', 'returning') AND (from_service_id = ?1 OR to_service_id = ?1)`,
		app.id, own).Scan(&open); err != nil {
		return out, s, err
	}
	switch open.String {
	case modeCopy:
		block("the app is being copied already")
	case modeMove:
		block("the app is being moved already")
	}
	if envOf.Valid {
		block("an app of an environment cannot be moved out of it: the new project would be production")
	}
	var h *jobs.HeldError
	if err := jobs.Held(ctx, q, app.id, 0); errors.As(err, &h) {
		block("%s", h.Error())
	} else if err != nil {
		return out, s, err
	}
	if attention.Valid {
		block("the app needs attention first")
	}
	if held {
		block("%s", RestoreHeldMessage)
	}
	// What an enrolled server cannot run.
	if s.to != "" {
		var binds, forwards bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM service_volumes WHERE service_id = ?1 AND kind = 'bind' AND detached_at IS NULL),
			EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ?1)`, app.id).Scan(&binds, &forwards); err != nil {
			return out, s, err
		}
		if binds {
			block("an app that mounts a folder of the server cannot move to an enrolled server")
		}
		// A copy gets no port.
		if s.mode == modeMove && (forwards || publicPort.Valid) {
			block("an app with a public port cannot move to an enrolled server")
		}
		if static {
			block("static sites cannot move to an enrolled server")
		}
		if fork, err := ForkServer(ctx, q, s.to); err != nil {
			return out, s, err
		} else if fork {
			block("%s is kept for the previews of forks", s.to)
		}
	}
	// A copy takes no name: the original keeps its own, and nothing is trusted for it.
	if s.mode == modeMove {
		domains, blocks, err := d.judgeDomains(ctx, q, app.id, s.from, s.to, false)
		if err != nil {
			return out, s, err
		}
		out.Domains = append(out.Domains, domains...)
		for _, why := range blocks {
			block("%s", why)
		}
		covered, err := d.coveredByMove(ctx, q, app.id, s.to)
		if ue := (*actions.UserError)(nil); errors.As(err, &ue) {
			block("%s", ue.Msg)
		} else if err != nil {
			return out, s, err
		}
		out.Covered = append(out.Covered, covered...)
		var token bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM git_sources WHERE service_id = ? AND status_credential_id IS NOT NULL)`, s.app).Scan(&token); err != nil {
			return out, s, err
		}
		if token {
			// The panel sends the statuses with it: nothing of it reaches a server.
			out.Stays = append(out.Stays, "the token for commit statuses stays in the panel: commit statuses go on for the new app")
		}
	}
	// The image.
	if !live.Valid {
		block("the app is not deployed: deploy it first")
	} else {
		var raw string
		var digest sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT snapshot_json, repo_digest FROM deploys WHERE id = ?`, live.Int64).Scan(&raw, &digest); err != nil {
			return out, s, err
		}
		if s.snap, err = ParseSnapshot(raw); err != nil {
			return out, s, err
		}
		// A digest the app itself names says which image: nothing a server reported is needed.
		pin, perr := policy.ParseRef(s.snap.ImageRef)
		switch {
		case perr == nil && pin.Digest != "" && !builtHere(s.snap.ImageRef):
			s.ref = pin.Repository() + "@" + pin.Digest
			out.Image = out.To + " pulls " + agent.CleanText(s.ref, 300)
		case builtHere(s.snap.ImageRef):
			// No image goes from one server to another: the recorded commit is built again.
			var again bool
			if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM builds WHERE service_id = ?1 AND commit_sha = ?2 AND status = 'succeeded' AND source = 'git')
				AND EXISTS (SELECT 1 FROM git_sources WHERE service_id = ?1)`, app.id, s.snap.Commit).Scan(&again); err != nil {
				return out, s, err
			}
			switch {
			case !again || d.Builds == nil && own == 0 || s.snap.Commit == "": // a running move has been built
				wayOut := "Deploy it once from a Git repository or a registry, then move it."
				if s.to == "" {
					wayOut = "Run `serverdock up` there as a new app."
				}
				block("the running version has no registry digest and no commit that can be built again (it was uploaded or promoted). %s", wayOut)
			default:
				s.commit = s.snap.Commit
				out.Image = fmt.Sprintf("%s gets a new build of commit %.7s. It can differ from the one that runs now, for example when a base image has changed since.", out.To, s.commit)
				changed, err := sourceChanged(ctx, q, app.id, s.snap.ImageRef, out.To)
				if err != nil {
					return out, s, err
				}
				if changed != "" {
					out.Ticks = append(out.Ticks, MoveTick{tickSource, changed})
				}
			}
		case digest.String == "":
			block("the running version has no registry digest and no commit to build: deploy it once from a registry, then move it")
		case !policy.SameRepository(s.snap.ImageRef, digest.String):
			// The server reported it: another repository is another image, which would get the
			// app's variables and data.
			block("the recorded digest %s is not of the app's image %s: use Deploy (not Redeploy), which pulls the image again, then move it. A tag may bring a newer version",
				agent.CleanText(digest.String, 300), agent.CleanText(s.snap.ImageRef, 300))
		default:
			s.ref = digest.String
			out.Image = out.To + " pulls " + agent.CleanText(digest.String, 300)
			// What an enrolled server reports is no proof.
			if s.from != "" {
				out.Ticks = append(out.Ticks, MoveTick{tickImage, agent.CleanText(s.from, 64) + " reported this version of the image, " + agent.CleanText(digest.String, 300) + ". ServerDock could not confirm it."})
			}
		}
	}
	// Volumes.
	rows, err := q.QueryContext(ctx, `SELECT name FROM service_volumes WHERE service_id = ? AND kind = 'volume' AND detached_at IS NULL ORDER BY name`, app.id)
	if err != nil {
		return out, s, err
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return out, s, err
		}
		out.Volumes = append(out.Volumes, n)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return out, s, err
	}
	s.volumes = len(out.Volumes)
	if err := d.judgeNetworks(ctx, q, &out, s); err != nil {
		return out, s, err
	}
	if s.mode == modeCopy {
		out.Outage = fmt.Sprintf("%s keeps running on %s; nothing of it is stopped or changed.", in.Service, out.From)
		if s.volumes > 0 {
			out.Ticks = append(out.Ticks, MoveTick{tickLive, "Its volumes are copied while it runs: files that change while they are copied may not fit together."})
		}
		with := "with the same variables and data"
		if s.secrets == CloneSecretNames {
			with = "with its settings and volumes, without its secret variables and files (what the volumes hold goes along, secrets included)"
		}
		out.Ticks = append(out.Ticks, MoveTick{tickTwice, fmt.Sprintf("The copy runs beside %s %s. From its first start, its processes and workers can work the same queues and send the same mail and webhooks a second time.", in.Service, with)})
		if err := copyStays(ctx, q, &out, s.app); err != nil {
			return out, s, err
		}
	} else if s.volumes > 0 {
		out.Outage = fmt.Sprintf("The app is down while its data goes from %s to %s. We don't know how long that takes. If the copy is not done after %d minutes, ServerDock gives up and starts the app on %s again, once %s is connected.",
			out.From, out.To, in.holdMin(), out.From, out.From)
	} else {
		out.Outage = "The old app runs until the new one is healthy."
	}
	if s.commit != "" {
		out.Outage = "First " + out.To + " gets a new build. The app keeps running meanwhile. " + out.Outage
	}
	if len(out.Domains) > 0 {
		out.Outage += " After that, visitors see the maintenance page until DNS has changed and, where one has to be ordered, the certificate is there."
	}
	// The job of the move asks only what speaks against the app: the rest is about making the
	// new one, which is there.
	if own != 0 {
		return out, s, nil
	}
	// Offered only after a run that ended for this: a part is otherwise never taken.
	var short bool
	if err := q.QueryRowContext(ctx, `SELECT ifnull((SELECT reason_code = ?4 FROM app_moves WHERE from_service_id = ?1 AND ifnull(to_server, '') = ?2 COLLATE NOCASE
		AND mode = ?3 ORDER BY id DESC LIMIT 1), 0)`, s.app, s.to, s.mode, tickLess).Scan(&short); err != nil {
		return out, s, err
	}
	if short {
		out.Ticks = append(out.Ticks, MoveTick{tickLess, "Last time less than half of a volume arrived, so the new app was not started. This time take what arrives, however little."})
	}
	if s.shared, _, err = currentSharedIDs(ctx, q, s.app); err != nil {
		return out, s, err
	}
	if err := d.moveHolds(ctx, q, &out, s.app); err != nil {
		return out, s, err
	}
	if err := d.moveSiblings(ctx, q, &out, s); err != nil {
		return out, s, err
	}
	if err := d.moveTarget(ctx, q, in, &out, &s); err != nil {
		return out, s, err
	}
	if s.newProject != 0 && s.newProject != s.projectID && d.Box != nil && in.KeepName {
		replaced, ids, err := d.sharedReplaced(ctx, q, s.projectID, s.newProject)
		if err != nil {
			return out, s, err
		}
		s.destShared = ids
		if len(replaced) > 0 {
			out.Ticks = append(out.Ticks, MoveTick{tickShared, "With the name, the shared variables of " + s.project + " replace those of " + s.newName + ": " + strings.Join(replaced[:min(len(replaced), 10)], ", ") + "."})
		}
	} else if s.newProject != 0 && s.newProject != s.projectID && d.Box != nil {
		differ, err := d.sharedMissing(ctx, q, s.app, s.newProject, s.shared)
		if err != nil {
			return out, s, err
		}
		if len(differ) > 0 {
			out.Ticks = append(out.Ticks, MoveTick{tickShared, "The project it goes to keeps its own shared variables: " + strings.Join(differ[:min(len(differ), 10)], "; ") + "."})
		}
	}
	if err := judgeKeepName(ctx, q, in, &out, s); err != nil {
		return out, s, err
	}
	var commands bool
	if err := q.QueryRowContext(ctx, `SELECT before_deploy_json IS NOT NULL OR after_deploy_json IS NOT NULL FROM services WHERE id = ?`, app.id).Scan(&commands); err != nil {
		return out, s, err
	}
	if commands {
		note := noCommandsNote
		if s.mode == modeCopy {
			note = "the commands before and after a deploy do not run at the copy's first start: it is the same version on copied data"
		}
		out.Stays = append(out.Stays, note)
	}
	out.Ready = len(out.Blocks) == 0
	return out, s, nil
}

// copyContents names, never with a value, the secrets of the app that go to the other server
// and those that stay. It reads as the copy will, and writes nothing.
func (d *svcDeps) copyContents(ctx context.Context, tx *sql.Tx, out *MovePlanOut, s moveSubject) error {
	sources, swaps, err := d.cloneSources(ctx, tx, s.projectID, s.project)
	if err != nil {
		var ue *actions.UserError
		if !errors.As(err, &ue) {
			return err
		}
		out.Blocks = append(out.Blocks, ue.Msg)
		return nil
	}
	i := slices.IndexFunc(sources, func(c cloneSource) bool { return c.id == s.app })
	if i < 0 {
		return nil
	}
	note := func(format string, a ...any) {
		// A copy gets no new database, so there is no new password to set.
		out.Stays = append(out.Stays, strings.Replace(fmt.Sprintf(format, a...), " with the new one", "", 1))
	}
	if s.secrets != CloneSecretNames {
		swaps = nil
	} else if err := dropPasswords(ctx, tx, s.app, swaps, note, false); err != nil {
		return err
	}
	// A project made for the copy gets no shared variables with names only: say which.
	if s.newProject == 0 && s.secrets == CloneSecretNames && d.Box != nil {
		rows, err := loadSharedRows(ctx, tx, "id", s.projectID)
		if err != nil {
			return err
		}
		for _, scope := range sharedScopes {
			cur, err := currentShared(ctx, tx, d.Box, rows.owner(scope), scope)
			if err != nil {
				return err
			}
			var names []string
			for _, v := range cur.Doc.Vars {
				names = append(names, v.Name)
			}
			if len(names) > 0 {
				note("shared variables of the %s are not copied, set them again: %s", scope, strings.Join(names, ", "))
			}
		}
	}
	in := CloneIn{Secrets: s.secrets}
	vars, err := cloneVars(in, sources[i], swaps, note)
	if err != nil {
		return err
	}
	files, err := cloneFiles(in, sources[i], swaps, note)
	if err != nil {
		return err
	}
	if s.snap.ConfigFileID != 0 {
		if err := d.copyFile(ctx, tx, out, s, vars, swaps); err != nil {
			return err
		}
	} else if s.commit != "" {
		var reads bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM git_sources WHERE service_id = ? AND config_path IS NOT NULL)`, s.app).Scan(&reads); err != nil {
			return err
		}
		if reads {
			out.Goes = append(out.Goes, "serverdock.toml of the new build, if the repository has one, with the values it sets")
		}
	}
	out.Variables, out.Secrets, out.Files = len(vars), 0, len(files)
	for _, v := range vars {
		if v.Secret {
			out.Secrets++
			out.Goes = append(out.Goes, "the secret variable "+v.Name)
		}
	}
	for _, f := range files {
		if f.Secret {
			out.Goes = append(out.Goes, "the secret file "+f.Path)
		}
	}
	var logins, git bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM site_logins WHERE service_id = ?1),
		EXISTS (SELECT 1 FROM git_sources WHERE service_id = ?1 AND (credential_id IS NOT NULL OR github_installation IS NOT NULL))`, s.app).Scan(&logins, &git); err != nil {
		return err
	}
	if len(out.Volumes) > 0 {
		out.Goes = append(out.Goes, "the volumes, in full, with whatever secrets they hold")
	}
	if logins {
		out.Goes = append(out.Goes, "the site logins, with their password hashes")
	}
	if git {
		out.Goes = append(out.Goes, "the same saved Git access")
	}
	return nil
}

// copyFile says what the serverdock.toml of the version that runs means for a copy: it goes
// along as it is. With names only (swaps are the passwords to keep back), it must hold none
// of them, and must not require a variable that stays.
func (d *svcDeps) copyFile(ctx context.Context, tx *sql.Tx, out *MovePlanOut, s moveSubject, vars []envDocVar, swaps []swap) error {
	out.Goes = append(out.Goes, "serverdock.toml of the version that runs, with the values it sets")
	if s.secrets != CloneSecretNames {
		return nil
	}
	data, err := openConfig(ctx, tx, d.Box, s.app, s.snap.ConfigFileID)
	if err != nil {
		return err
	}
	file, err := appconfig.Read(data, appconfig.Options{Stored: true})
	if err != nil {
		return actions.Conflict("%v", err)
	}
	if why := fileHolds(file, data, swaps); why != "" {
		out.Blocks = append(out.Blocks, why)
	}
	// As the copy itself judges the file, so that a plan that is ready is not refused after all.
	if err := checkRefs(file, s.snap, vars); err != nil {
		out.Blocks = append(out.Blocks, err.Error()+": a variable stays behind, so copy with the secrets")
	}
	have := map[string]bool{}
	for _, v := range vars {
		have[v.Name] = true
	}
	var missing []string
	for _, name := range file.Require {
		if _, set := file.Env[name]; !set && !have[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		out.Blocks = append(out.Blocks, fmt.Sprintf("serverdock.toml requires %s, which stays behind: copy with the secrets", strings.Join(missing, ", ")))
	}
	return nil
}

// fileHolds says that a serverdock.toml that goes along holds a database password, or "".
func fileHolds(file appconfig.File, data []byte, swaps []swap) string {
	var holding []string
	for name, value := range file.Env {
		if len(holders(value, swaps)) > 0 {
			holding = append(holding, name)
		}
	}
	slices.Sort(holding)
	switch {
	case len(holding) > 0:
		return fmt.Sprintf("serverdock.toml sets %s with a database password, and the file goes along: copy with the secrets, or take the password out of the file", strings.Join(holding, ", "))
	case len(holders(string(data), swaps)) > 0:
		return "serverdock.toml holds a database password, and the file goes along: copy with the secrets, or take the password out of the file"
	}
	return ""
}

// builtFileHolds is fileHolds for the file of a copy's new build: it can be another one than
// that of the version that runs, which the plan looked at.
func (d *svcDeps) builtFileHolds(ctx context.Context, tx *sql.Tx, move, service, config int64) error {
	var project int64
	err := tx.QueryRowContext(ctx, `SELECT p.id FROM app_moves m JOIN projects p ON p.id = json_extract(m.choices_json, '$.from_project')
		WHERE m.id = ? AND m.mode = 'copy' AND json_extract(m.choices_json, '$.secrets') = ?`, move, CloneSecretNames).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	_, swaps, err := d.cloneSources(ctx, tx, project, "the original")
	if err != nil {
		return err
	}
	data, err := openConfig(ctx, tx, d.Box, service, config)
	if err != nil {
		return err
	}
	file, err := appconfig.Read(data, appconfig.Options{Stored: true})
	if err != nil {
		return actions.Conflict("%v", err)
	}
	if why := fileHolds(file, data, swaps); why != "" {
		return actions.Conflict("%s", why)
	}
	return nil
}

// copyStays names what the original keeps and the copy does not get.
func copyStays(ctx context.Context, q moveQuerier, out *MovePlanOut, app int64) error {
	out.Stays = []string{"deploy history, builds, logs, metrics, backups and kept volumes", "audit entries, alert routing and API tokens limited to this app"}
	for _, c := range []struct{ query, text string }{
		{`SELECT name FROM domains WHERE service_id = ? ORDER BY name`, "the domain %s: the copy has no address of its own"},
		{`SELECT 'webhook' FROM webhooks WHERE service_id = ?`, "the %s address: pushes go to the original"},
		{`SELECT 'deploy hook of CI' FROM image_hooks WHERE service_id = ?`, "the %s"},
		{`SELECT branch FROM git_sources WHERE service_id = ? AND auto_deploy = 1`, "automatic deploys of branch %s: off on the copy"},
		{`SELECT c.name FROM git_sources g JOIN git_credentials c ON c.id = g.status_credential_id WHERE g.service_id = ?`, "commit statuses with the token %s"},
		{`SELECT name FROM cron_jobs WHERE service_id = ? ORDER BY name`, "the scheduled job %s is copied switched off"},
		{`SELECT volume FROM volume_schedules WHERE service_id = ? AND schedule_cron IS NOT NULL ORDER BY volume`, "the backup schedule of volume %s"},
		{`SELECT level FROM auto_update_policies WHERE service_id = ? AND enabled = 1`, "automatic updates (%s)"},
		{`SELECT upper(proto) || ' ' || public_port FROM port_forwards WHERE service_id = ? ORDER BY public_port`, "the public port %s"},
		{`SELECT public_port FROM services WHERE id = ? AND public_port IS NOT NULL`, "the public port %s"},
	} {
		rows, err := q.QueryContext(ctx, c.query, app)
		if err != nil {
			return err
		}
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				_ = rows.Close()
				return err
			}
			out.Stays = append(out.Stays, fmt.Sprintf(c.text, agent.CleanText(v, 128)))
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	return nil
}

// moveHolds counts what the new server will be given to hold. The old one keeps it all.
func (d *svcDeps) moveHolds(ctx context.Context, q moveQuerier, out *MovePlanOut, app int64) error {
	var env, file sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT env_version_id, file_version_id FROM services WHERE id = ?`, app).Scan(&env, &file); err != nil {
		return err
	}
	if env.Valid {
		_, doc, err := openEnvVersion(ctx, q, d.Box, app, env.Int64)
		if err != nil {
			return errEnvUnreadable()
		}
		out.Variables = len(doc.Vars)
		for _, v := range doc.Vars {
			if v.Secret {
				out.Secrets++
			}
		}
	}
	if file.Valid {
		_, list, err := openFileVersion(ctx, q, d.Box, app, file.Int64)
		if err != nil {
			return errFilesUnreadable()
		}
		out.Files = len(list)
	}
	return nil
}

// moveSiblings asks for a tick when variables name another app of the project: apps find each
// other by name on the project's own network, and there is none between servers. Only names
// are shown.
func (d *svcDeps) moveSiblings(ctx context.Context, q moveQuerier, out *MovePlanOut, s moveSubject) error {
	type app struct {
		id      int64
		name    string
		version sql.NullInt64
	}
	rows, err := q.QueryContext(ctx, `SELECT id, name, env_version_id FROM services WHERE project_id = ? ORDER BY name`, s.projectID)
	if err != nil {
		return err
	}
	var apps []app
	for rows.Next() {
		var a app
		if err := rows.Scan(&a.id, &a.name, &a.version); err != nil {
			rows.Close()
			return err
		}
		apps = append(apps, a)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var found []string
	for _, a := range apps {
		if len(apps) == 1 || !a.version.Valid {
			continue
		}
		if d.Box == nil {
			return errEnvUnreadable()
		}
		_, doc, err := openEnvVersion(ctx, q, d.Box, a.id, a.version.Int64)
		if err != nil {
			return errEnvUnreadable()
		}
		for _, v := range resolvedNow(ctx, q, d.Box, a.id, doc.Vars) {
			for _, other := range apps {
				if other.id == a.id || (a.id != s.app && other.id != s.app) || !namesHost(v.Value, other.name) {
					continue
				}
				// The original stays where its siblings find it.
				if a.id != s.app && s.mode == modeCopy {
					continue
				}
				if a.id == s.app {
					found = append(found, v.Name+" names "+other.name+", which stays")
				} else {
					found = append(found, a.name+"'s "+v.Name+" names this app")
				}
			}
		}
	}
	if len(found) > 0 {
		slices.Sort(found)
		found = slices.Compact(found)
		out.Ticks = append(out.Ticks, MoveTick{tickSiblings, strings.Join(found[:min(len(found), 10)], "; ") + ". They will not reach each other across servers."})
	}
	return nil
}

func namesOf(ctx context.Context, q moveQuerier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// judgeTarget asks the new server whether it can keep what the app has: Docker's version for
// "no internet", and whether it filters between containers at all.
func (d *svcDeps) judgeTarget(ctx context.Context, out *MovePlanOut, s moveSubject) {
	if d.NetLook == nil || s.to == s.from {
		return
	}
	var own, offline bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM network_members m JOIN networks n ON n.id = m.network_id WHERE m.service_id = ?1 AND n.project_id IS NOT NULL),
		(SELECT no_internet FROM services WHERE id = ?1)`, s.app).Scan(&own, &offline); err != nil || !own && !offline {
		if err != nil {
			out.Blocks = append(out.Blocks, "the app's networks could not be read")
		}
		return
	}
	res, err := d.NetLook(ctx, s.to)
	switch {
	case err != nil:
		out.Blocks = append(out.Blocks, cmpOr(s.to, "this server")+" did not say whether it can keep the app's networks")
	case offline && !policy.InternalDNSSafe(res.Filtering.Engine):
		out.Blocks = append(out.Blocks, cmpOr(s.to, "this server")+": "+agentops.MsgDockerTooOld)
	case res.Filtering.FilterOff != "":
		out.Blocks = append(out.Blocks, "networks do not separate anything on "+cmpOr(s.to, "this server")+": "+agent.CleanText(res.Filtering.FilterOff, 200))
	}
}

// judgeNetworks says what a move or copy does to the app's networks (plan 0053 D7): own
// networks go along, shared ones cannot, and the new server must be able to keep them.
func (d *svcDeps) judgeNetworks(ctx context.Context, q moveQuerier, out *MovePlanOut, s moveSubject) error {
	var own, shared, offline int
	if err := q.QueryRowContext(ctx, `SELECT count(n.project_id), count(*) - count(n.project_id), (SELECT no_internet FROM services WHERE id = ?1)
		FROM network_members m JOIN networks n ON n.id = m.network_id WHERE m.service_id = ?1`, s.app).Scan(&own, &shared, &offline); err != nil {
		return err
	}
	if (own > 0 || offline > 0) && s.to != "" && s.to != s.from && d.Gate != nil {
		if err := d.Gate.Check(ctx, RemoteServer(s.to), agent.CapDeploy, agent.CapNetworks); err != nil {
			out.Blocks = append(out.Blocks, "the app has networks of its own or no internet, and "+s.to+" cannot keep that: update its agent")
		}
	}
	// Into a project that exists, the app joins that project's networks of the same names.
	if own > 0 && s.newProject != 0 && s.newProject != s.projectID {
		joined, err := namesOf(ctx, q, `SELECT n.name || ' (with ' || ifnull((SELECT group_concat(v.name, ', ') FROM network_members o JOIN services v ON v.id = o.service_id
				WHERE o.network_id = n.id), 'nothing else') || ')' FROM networks n WHERE n.project_id = ?2 AND n.name IN
				(SELECT x.name FROM network_members m JOIN networks x ON x.id = m.network_id WHERE m.service_id = ?1 AND x.project_id IS NOT NULL) ORDER BY n.name`, s.app, s.newProject)
		if err != nil {
			return err
		}
		if len(joined) > 0 {
			out.Ticks = append(out.Ticks, MoveTick{tickJoins, "In that project it joins the network " + strings.Join(joined, ", ") + ": they reach each other."})
		}
	}
	// A shared network is never joined by a move, not even one of the same name over there.
	if s.to != s.from {
		same, err := namesOf(ctx, q, `SELECT n.name FROM networks n WHERE n.project_id IS NULL AND ifnull(n.server_name, '') = ?2 COLLATE NOCASE AND n.name IN
				(SELECT x.name FROM network_members m JOIN networks x ON x.id = m.network_id WHERE m.service_id = ?1 AND x.project_id IS NULL) ORDER BY n.name`, s.app, s.to)
		if err != nil {
			return err
		}
		for _, name := range same {
			out.Stays = append(out.Stays, "membership of shared networks: "+cmpOr(s.to, "this server")+" has one called "+name+" too, which the app does not join by itself")
		}
	}
	if shared == 0 || s.mode == modeCopy {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT n.name, ifnull((SELECT group_concat(p.name || '/' || v.name, ', ') FROM network_members o JOIN services v ON v.id = o.service_id
			JOIN projects p ON p.id = v.project_id WHERE o.network_id = n.id AND o.service_id <> ?1), 'nothing else')
		FROM network_members m JOIN networks n ON n.id = m.network_id WHERE m.service_id = ?1 AND n.project_id IS NULL ORDER BY n.name`, s.app)
	if err != nil {
		return err
	}
	defer rows.Close()
	var lost []string
	for rows.Next() {
		var name, others string
		if err := rows.Scan(&name, &others); err != nil {
			return err
		}
		lost = append(lost, "the shared network "+name+" (with "+others+")")
	}
	if len(lost) > 0 {
		out.Ticks = append(out.Ticks, MoveTick{tickLeaves, "It leaves " + strings.Join(lost, ", ") + ". They will not reach each other across servers."})
	}
	return rows.Err()
}

// namesHost reports whether value names the app as a host: the name with no other letter,
// digit or hyphen beside it.
func namesHost(value, app string) bool {
	return regexp.MustCompile(`(^|[^a-zA-Z0-9-])` + regexp.QuoteMeta(app) + `($|[^a-zA-Z0-9-])`).MatchString(value)
}

// moveTarget chooses or checks the project the app will be in: a new one, or the one that
// apps of the same project moved to before.
func (d *svcDeps) moveTarget(ctx context.Context, q moveQuerier, in MoveIn, out *MovePlanOut, s *moveSubject) error {
	var earlier sql.NullString
	// Apps that went the same way share a project, so that they find each other: moved ones
	// with moved ones, copies with copies. By the project's id: a name swap gives a name to
	// another project, and ids are never given again. So the project is found also when the
	// app that was moved or copied from here was deleted since.
	err := q.QueryRowContext(ctx, `SELECT p.name FROM app_moves m JOIN services t ON t.id = m.to_service_id JOIN projects p ON p.id = t.project_id
		WHERE m.mode = ?3 AND m.state IN ('switched', 'done') AND json_extract(m.choices_json, '$.from_project') = ?1
		AND ifnull(m.to_server, '') = ?2 COLLATE NOCASE
		ORDER BY m.id DESC LIMIT 1`, s.projectID, s.to, s.mode).Scan(&earlier)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	name := in.Project
	if name == "" {
		name = earlier.String
	}
	for n := 2; name == "" && n < 100; n++ {
		candidate := fmt.Sprintf("%s-%d", s.project, n)
		var taken bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE name = ?)`, candidate).Scan(&taken); err != nil {
			return err
		}
		if !taken {
			name = candidate
		}
	}
	s.newName, out.Project = name, name
	if err := policy.ValidateName(name); err != nil {
		out.Blocks = append(out.Blocks, "give the new project a name: "+err.Error())
		return nil
	}
	var id int64
	err = q.QueryRowContext(ctx, `SELECT id FROM projects WHERE name = ?`, name).Scan(&id)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	case !strings.EqualFold(name, earlier.String):
		out.Blocks = append(out.Blocks, "a project named "+name+" already exists")
		return nil
	}
	s.newProject = id
	var environment bool
	if err := q.QueryRowContext(ctx, `SELECT environment_of IS NOT NULL FROM projects WHERE id = ?`, id).Scan(&environment); err != nil {
		return err
	}
	if environment {
		out.Blocks = append(out.Blocks, name+" is an environment of another project: choose another name")
		return nil
	}
	var taken bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE project_id = ? AND name = ?)`, id, s.name).Scan(&taken); err != nil {
		return err
	}
	if taken {
		out.Blocks = append(out.Blocks, name+" has an app named "+s.name+" already")
	}
	return nil
}

// sourceChanged says how the source the app has now differs from the one its live image was
// built from, or "". The new build uses the present one, so it can be another program, and it
// gets the app's volumes.
func sourceChanged(ctx context.Context, q jobs.RowQuerier, app int64, image, to string) (string, error) {
	var repo, file, dir sql.NullString
	var nowRepo, nowFile, nowDir string
	if err := q.QueryRowContext(ctx, `SELECT repo_url, dockerfile, context_dir FROM git_sources WHERE service_id = ?`, app).Scan(&nowRepo, &nowFile, &nowDir); err != nil {
		return "", err
	}
	err := q.QueryRowContext(ctx, `SELECT source_repo, source_dockerfile, source_dir FROM builds WHERE image_tag = ? AND status = 'succeeded' ORDER BY id DESC LIMIT 1`, image).
		Scan(&repo, &file, &dir)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if !repo.Valid {
		return fmt.Sprintf("There is no record of what the running version was built from. %s builds it from %s, %s in folder %s.",
			to, agent.CleanText(nowRepo, 200), agent.CleanText(nowFile, 100), agent.CleanText(nowDir, 100)), nil
	}
	var differs []string
	for _, c := range []struct {
		what, was, now string
		same           bool
	}{{"repository", repo.String, nowRepo, sameRepoURL(repo.String, nowRepo)}, {"Dockerfile", file.String, nowFile, file.String == nowFile}, {"folder", dir.String, nowDir, dir.String == nowDir}} {
		if !c.same {
			differs = append(differs, fmt.Sprintf("the %s is now %s, it was %s", c.what, agent.CleanText(c.now, 200), agent.CleanText(c.was, 200)))
		}
	}
	if len(differs) == 0 {
		return "", nil
	}
	return fmt.Sprintf("The source changed since the running version was built: %s. %s builds from the new one, which can be another program, and it gets the app's data.",
		strings.Join(differs, "; "), to), nil
}

// judgeKeepName says whether the old project's name can go along, and blocks a move that asks
// for it when it cannot.
func judgeKeepName(ctx context.Context, q moveQuerier, in MoveIn, out *MovePlanOut, s moveSubject) error {
	can, err := canKeepName(ctx, q, s.projectID, s.app, s.newProject, 0)
	if err != nil {
		return err
	}
	out.CanKeepName = can
	if !in.KeepName {
		return nil
	}
	if !can {
		out.Blocks = append(out.Blocks, "the name "+s.project+" can only go along with the last app of the project, when all others moved to the same new project")
		return nil
	}
	var busy int
	if err := q.QueryRowContext(ctx, otherProjectJobs, s.projectID, s.newProject, 0).Scan(&busy); err != nil {
		return err
	}
	if busy > 0 {
		out.Blocks = append(out.Blocks, "a job of one of the two projects is queued or running: the names cannot be swapped beside it")
	}
	return nil
}

// judgeServers is what only the servers can say: whether each enrolled side is connected,
// synced and new enough. Nothing starts with half of what is needed.
func (d *svcDeps) judgeServers(ctx context.Context, out *MovePlanOut, s moveSubject) {
	if why := d.siteGate(ctx, s.to, out.Domains); why != "" {
		out.Blocks = append(out.Blocks, why)
	}
	caps := []string{agent.CapDeploy}
	if s.volumes > 0 {
		// The size of a volume is asked with the Docker ops (plan 0046 C).
		caps = append(caps, agent.CapVolumeStream, agent.CapServerOps)
	}
	reachable := true
	for _, server := range []string{s.from, s.to} {
		if server == "" {
			continue
		}
		if d.Gate == nil {
			out.Blocks = append(out.Blocks, "this ServerDock cannot reach other servers")
			reachable = false
			continue
		}
		if err := d.Gate.Check(ctx, RemoteServer(server), caps...); err != nil {
			out.Blocks = append(out.Blocks, agent.CleanText(err.Error(), 300))
			reachable = false
		}
	}
	if reachable {
		d.judgeTarget(ctx, out, s)
	}
	// Room for the data, while nothing is stopped yet.
	if s.volumes > 0 && reachable {
		room := MoveRoom{Free: -1, Why: "this ServerDock cannot ask for it"}
		if d.Hooks != nil && d.Hooks.MoveRoom != nil {
			room = d.Hooks.MoveRoom(ctx, s.app, s.from, s.to)
		}
		out.Sizes = room.Sizes
		if room.Free >= 0 {
			out.Free = &room.Free
		}
		out.Blocks = append(out.Blocks, roomBlocks(out.Volumes, room, out.From, out.To)...)
	}
	// An app that runs a database by hand, not as a managed one, gets the stronger warning.
	if s.mode == modeCopy && s.volumes > 0 && reachable && d.Hooks != nil && d.Hooks.MoveEngines != nil {
		if engines := d.Hooks.MoveEngines(ctx, s.live, s.from); len(engines) > 0 {
			name := cmp.Or(engineShown[engines[0]], "a database")
			for i := range out.Ticks {
				if out.Ticks[i].Key == tickLive {
					out.Ticks[i].Text = "This looks like " + name + ": a copy of its files made while it runs may not start or may be damaged."
				}
			}
		}
	}
	// A builder of the target's processor, and room for the image there.
	if s.commit != "" {
		if err := d.Builds.checkPlace(ctx, s.to); err != nil {
			out.Blocks = append(out.Blocks, agent.CleanText(err.Error(), 300))
		}
	}
	out.Ready = len(out.Blocks) == 0
}

// siteGate says why server cannot serve names with the certificates it holds, "" if it can
// or none needs that. Its agent would otherwise leave them out without a word.
func (d *svcDeps) siteGate(ctx context.Context, server string, names []MoveDomain) string {
	if server == "" || d.Gate == nil {
		return ""
	}
	for _, m := range names {
		if len(m.caps) > 0 && errors.Is(d.Gate.Check(ctx, RemoteServer(server), m.caps...), ErrAgentTooOld) {
			return m.Name + ": the agent of " + agent.CleanText(server, 64) + " cannot serve it (it needs " + strings.Join(m.caps, ", ") + "): upgrade it, or start it with --proxy"
		}
	}
	i := slices.IndexFunc(names, func(m MoveDomain) bool { return m.site })
	if i < 0 || !errors.Is(d.Gate.Check(ctx, RemoteServer(server), agent.CapSiteCerts), ErrAgentTooOld) {
		return ""
	}
	return names[i].Name + " is served with a certificate made on " + agent.CleanText(server, 64) + ", and its agent cannot do that: upgrade its agent"
}

// planMove is moves.plan.
func (d *svcDeps) planMove(ctx context.Context, _ actions.Call, in MoveIn) (MovePlanOut, error) {
	out, s, err := d.judgeMove(ctx, d.DB.R, in, 0)
	if err != nil {
		return out, err
	}
	if s.mode != modeCopy {
		d.judgeServers(ctx, &out, s)
		out.Plan = movePlanHash(out, s, in.KeepName)
		return out, nil
	}
	tx, err := d.DB.R.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	err = d.copyContents(ctx, tx, &out, s)
	_ = tx.Rollback()
	if err != nil {
		return out, err
	}
	// Before the servers are asked: moves.copy compares what it can read again itself.
	out.Plan = copyPlanHash(out, s)
	d.judgeServers(ctx, &out, s)
	return out, nil
}
