// Package previews is the preview of a pull request (docs/plans/0045).
package previews

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/commitstatus"
	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Previews moves previews. cmd/serverdock makes the one.
type Previews struct {
	DB   *store.Store
	Jobs *jobs.Scheduler    // the Enqueue…Tx methods of the preview path
	Kit  *deploy.PreviewKit // the services' code, in settle's transaction
	Box  *secretbox.Box
	Log  *slog.Logger
	Now  func() time.Time
	// PanelDockerID is the id of the panel's own Docker, for the server of forks.
	PanelDockerID func(ctx context.Context) (string, error)
	// Alert and Resolve tell of a removal that fails, the only alert previews raise.
	Alert   func(key, title, detail string)
	Resolve func(key string)
	// run starts what a job's end asks for, which must not block; nil is a goroutine.
	run func(func())
	// Caches removes the build caches of the previews of every project but those in keep.
	Caches interface {
		RemoveUnused(ctx context.Context, keep []int64) error
	}
	// NewestBackup is the newest read-back backup of a database, and CopyData loads one of
	// them into another database (backup.Runner); nil: a preview that needs a copy fails.
	NewestBackup func(ctx context.Context, source int64) (int64, error)
	// begin records the copy and is called right before anything is loaded.
	CopyData func(ctx context.Context, source, target, backup int64, begin func() error) error
	// Routes sends a server's routes after a login changed; nil is Kit.SendRoutes.
	Routes func(ctx context.Context, service int64) error
	// ReadFile reads one file of a commit (deploy.BuildEngine); nil: a preview from a
	// Compose file fails.
	ReadFile func(ctx context.Context, in deploy.PreviewRead) (data []byte, found bool, err error)
	// HostMemory is the memory of the panel's machine in bytes, 0 or nil when unknown.
	HostMemory func() int64
	// Images is this server's Docker, for the built images of previews (images.go).
	Images Images
	// Status sends one commit status (status.go); nil sends none.
	Status   func(ctx context.Context, credential, installation int64, st commitstatus.Status) error
	statusMu sync.Mutex
	sending  sync.WaitGroup
	// Ctx is the server's context: statuses stop with it. nil: never.
	Ctx context.Context
	// Under retryMu (status.go): the previews whose report waits its turn, those whose last
	// status could not be sent, and the one timer that tries these again.
	retryMu sync.Mutex
	waiting map[int64]bool
	unsent  map[int64]*unsentStatus
	stop    func() bool
	due     time.Time // when the armed timer fires
	// after is time.AfterFunc; tests set it.
	after func(time.Duration, func()) (stop func() bool)
}

const (
	maxPerServer = 10
	// The reason a step is queued again only after a start of ServerDock, at most this often
	// for one commit.
	maxRetries = 2
	// interruptedText is the boot pass's word for a job a restart cut.
	interruptedText = "interrupted by restart"
	// How long the panel's Docker may take to answer with its id.
	panelBound = 5 * time.Second
	// How long the previews' part of the daily run may take.
	dailyBound = 3 * time.Minute
)

func (p *Previews) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func (p *Previews) log() *slog.Logger {
	if p.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return p.Log
}

// actor is who the copied settings are recorded as.
func (p *Previews) actor(base string) actions.Actor { return actions.WebhookActor("previews", base) }

// settling is one run of settle: the row, its settings and what follows the commit.
type settling struct {
	p             *Previews
	ctx           context.Context
	tx            *sql.Tx
	boot, retried bool
	// loginPending: the proxy does not have a changed login yet; sendLogin asks to send it.
	loginPending, sendLogin bool
	panelID                 string
	after                   []func()
	id, project             int64
	base, state             string
	reasonCode, reason      string
	headRef, head           string
	approved, applied       string
	appliedAt, updated      string
	readSHA, seededAt       string
	// seedStarted: a copy of data was begun, so data may be there, whole or not. seedFrom is
	// the backup each database's copy began with.
	seedStarted     string
	seedFrom        string
	fork            bool
	number, retries int
	// The base project and its settings; hasSettings false when they are gone.
	hasSettings, enabled, forks bool
	baseID                      int64
	repo, server, domain        string
	compose                     string
	wildcard                    int64
	maxOpen, memory, cpus       int
	seed                        []string
	loginUser, loginHash        string
	enabler, approver           bool
	fileRefused                 bool // the reader refused the kept file
}

// Settle brings the preview with this id in step with its row: it compares the row, the
// services and the jobs in one write transaction, queues what is missing and sets the state.
// It can run at any time and any number of times.
func (p *Previews) Settle(ctx context.Context, id int64) error {
	return p.settle(ctx, id, false, p.panelOnce(ctx))
}

// panelOnce asks for the id of the panel's Docker when it is first needed, for 5 s at most,
// and once: a Docker that hangs does not hold a start or a daily run for each preview.
func (p *Previews) panelOnce(ctx context.Context) func() string {
	return sync.OnceValue(func() string {
		if p.PanelDockerID == nil {
			return ""
		}
		ctx, cancel := context.WithTimeout(ctx, panelBound)
		defer cancel()
		id, _ := p.PanelDockerID(ctx) // empty refuses a server for forks
		return id
	})
}

func (p *Previews) settle(ctx context.Context, id int64, boot bool, panel func() string) error {
	// Whatever came of it, the provider is told where the preview now stands.
	defer p.reportSoon(id)
	// Asked before the transaction, and only for a fork's commit that is about to be applied.
	var ask bool
	if err := p.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM previews WHERE id = ? AND fork = 1 AND state NOT IN ('closed', 'removing')
		AND approved_sha IS NOT NULL AND ifnull(applied_sha, '') <> approved_sha)`, id).Scan(&ask); err != nil {
		return err
	}
	var panelID string
	if ask {
		panelID = panel()
	}
	var after []func()
	err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		s := &settling{p: p, ctx: ctx, tx: tx, id: id, boot: boot, panelID: panelID}
		after = nil
		found, err := s.load()
		if err != nil || !found {
			return err
		}
		if err := s.run(); err != nil {
			return err
		}
		if s.retried {
			if _, err := tx.ExecContext(ctx, `UPDATE previews SET retries = MIN(retries + 1, ?) WHERE id = ?`, maxRetries, id); err != nil {
				return err
			}
		}
		after = s.after
		if (s.sendLogin || s.loginPending) && s.project != 0 {
			after = append(after, func() { p.sendRoutes(id) })
		}
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			// Everything was rolled back. The row says so; the daily run tries again.
			if werr := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
				_, err := tx.ExecContext(ctx, `UPDATE previews SET state = 'failed', reason = ? WHERE id = ? AND state = 'creating'`,
					"it could not be made: see the log of ServerDock, then press Rebuild", id)
				return err
			}); werr != nil {
				p.log().Warn("a preview's failure could not be recorded", "preview", id, "err", agent.CleanText(werr.Error(), 200))
			}
		}
		return err
	}
	for _, f := range after {
		f()
	}
	return nil
}

func (s *settling) load() (bool, error) {
	var project sql.NullInt64
	err := s.tx.QueryRowContext(s.ctx, `SELECT base_project, number, project_id, state, ifnull(reason_code, ''), ifnull(reason, ''), fork, head_ref, head_sha,
		ifnull(approved_sha, ''), ifnull(applied_sha, ''), ifnull(applied_at, ''), updated_at, ifnull(read_sha, ''), ifnull(seeded_at, ''), ifnull(seed_started_at, ''), ifnull(seed_from, ''), login_pending > 0, retries,
		EXISTS (SELECT 1 FROM users u WHERE u.id = approved_by AND u.scope = 'admin' AND u.removed_at IS NULL)
		FROM previews WHERE id = ?`, s.id).
		Scan(&s.base, &s.number, &project, &s.state, &s.reasonCode, &s.reason, &s.fork, &s.headRef, &s.head,
			&s.approved, &s.applied, &s.appliedAt, &s.updated, &s.readSHA, &s.seededAt, &s.seedStarted, &s.seedFrom, &s.loginPending, &s.retries, &s.approver)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s.project = project.Int64
	var seed string
	var wildcard sql.NullInt64
	err = s.tx.QueryRowContext(s.ctx, `SELECT b.id, x.enabled, x.forks, x.repo_url, ifnull(x.server_name, ''), x.base_domain, ifnull(x.compose_path, ''), x.wildcard_id,
		x.max_open, x.memory_mb, x.cpus_milli, x.seed_json, ifnull(x.login_user, ''), ifnull(x.login_hash, ''),
		EXISTS (SELECT 1 FROM users u WHERE u.id = x.enabled_by AND u.scope = 'admin' AND u.removed_at IS NULL)
		FROM preview_settings x JOIN projects b ON b.id = x.project_id WHERE b.name = ?`, s.base).
		Scan(&s.baseID, &s.enabled, &s.forks, &s.repo, &s.server, &s.domain, &s.compose, &wildcard,
			&s.maxOpen, &s.memory, &s.cpus, &seed, &s.loginUser, &s.loginHash, &s.enabler)
	if errors.Is(err, sql.ErrNoRows) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	s.hasSettings, s.wildcard = true, wildcard.Int64
	// A project never changes its server: once there is one, it and not the settings says
	// where the preview is, and what is checked.
	if s.project != 0 {
		if err := s.tx.QueryRowContext(s.ctx, `SELECT ifnull(server_name, '') FROM projects WHERE id = ?`, s.project).Scan(&s.server); err != nil {
			return false, err
		}
	}
	return true, json.Unmarshal([]byte(seed), &s.seed)
}

// set writes the row's state and the sentence that goes with it, only when they change.
// updated_at does not move: it says since when a failed delete counts.
func (s *settling) set(state, reason string) error {
	return s.setCode(state, reason, "")
}

// codeStepFailed marks a reason that names only a service and the step of it that failed:
// the one reason that may leave this server, in a commit status (status.go).
const codeStepFailed = "step_failed"

// codeFileRefused marks a preview whose Compose file the reader refused.
const codeFileRefused = "file_refused"

// setCode is set with the reason's code. A removal's code says why it was asked for, and
// stays.
func (s *settling) setCode(state, reason, code string) error {
	reason = agent.CleanText(reason, 500)
	_, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET state = ?1, reason = NULLIF(?2, ''), reason_code = CASE WHEN ?1 = 'removing' THEN reason_code ELSE NULLIF(?4, '') END
		WHERE id = ?3 AND (state <> ?1 OR ifnull(reason, '') <> ?2 OR (?1 <> 'removing' AND ifnull(reason_code, '') <> ?4))`, state, reason, s.id, code)
	s.state, s.reason = state, reason
	return err
}

func (s *settling) run() error {
	switch {
	case s.state == "closed":
		return nil
	case !s.hasSettings && s.state != "removing":
		if err := endRow(s.ctx, s.tx, s.asRow(), reasonBaseGone, s.stamp()); err != nil {
			return err
		}
		found, err := s.load()
		if err != nil || !found || s.state != "removing" {
			return err
		}
		return s.remove()
	case s.state == "removing":
		return s.remove()
	case s.state == "limit":
		// Counted again: the reason stays true, and a free place is used.
		reason, err := s.limit()
		if err != nil {
			return err
		}
		if reason != "" {
			return s.set("limit", reason)
		}
		if err := s.set("creating", ""); err != nil {
			return err
		}
	}
	return s.make()
}

func (s *settling) stamp() string { return s.p.now().UTC().Format(timeLayout) }

func (s *settling) asRow() row {
	return row{id: s.id, base: s.base, state: s.state, reason: s.reasonCode, head: s.head, approved: s.approved,
		fork: s.fork, hasProject: s.project != 0, hasRead: s.readSHA != ""}
}

// want is the commit the preview should run: a fork's approved one, otherwise the newest.
func (s *settling) want() string {
	if s.fork {
		return s.approved
	}
	return s.head
}

// show is a state as the person sees it: a newer commit of a fork that waits shows as
// waiting and does not stop the approved one.
func (s *settling) show(state, reason string) error {
	if s.fork && s.approved != s.head && state != "failed" {
		state, reason = "waiting", ""
	}
	return s.set(state, reason)
}

// make is everything but removing: the project at the wanted commit, its databases, the
// data, then the other services.
func (s *settling) make() error {
	want := s.want()
	if want == "" {
		return s.set("waiting", "")
	}
	// What may not be done is said before anything is made or queued. Open previews of a
	// switched-off setting run on; nothing more is queued for them.
	switch {
	case !s.enabled:
		if s.state == "creating" {
			return s.set("failed", "previews are switched off")
		}
		return nil
	case s.fork && !s.forks:
		if s.state == "creating" {
			return s.set("failed", "previews of forks are switched off")
		}
		return nil
	case !s.enabler:
		if s.state == "active" {
			return nil // what runs stays; nothing more is queued for it
		}
		return s.set("failed", "the person who switched previews on is no longer an administrator: save the settings again, then press Rebuild")
	case s.fork && !s.approver:
		return s.set("waiting", "the person who approved this commit is no longer an administrator: approve it again")
	}
	// The same for a read, whose outcome counts from updated_at.
	if now := s.stamp(); s.updated > now {
		if _, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET updated_at = ? WHERE id = ?`, now, s.id); err != nil {
			return err
		}
		s.updated = now
	}
	if s.applied != want || s.project == 0 || s.compose != "" && s.readSHA != want {
		if done, err := s.apply(want); err != nil || !done {
			return err
		}
	}
	// A clock set back would leave every later deploy older than the apply, so that each one
	// queued the next for as long as the clock had to catch up.
	if now := s.stamp(); s.appliedAt > now {
		if _, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET applied_at = ? WHERE id = ?`, now, s.id); err != nil {
			return err
		}
		s.appliedAt = now
	}
	return s.deploy(want)
}

// refusal is an error a person can do something about: it becomes the preview's reason.
func refusal(err error) (string, bool) {
	var ue *actions.UserError
	var de *actions.DeniedError
	switch {
	case errors.As(err, &ue):
		return ue.Msg, true
	case errors.As(err, &de):
		return de.Reason, true
	}
	return "", false
}

// attempt runs fn and undoes what it wrote when it fails. A failure a person can act on is
// answered as reason.
func (s *settling) attempt(fn func() error) (reason string, err error) {
	if _, err := s.tx.ExecContext(s.ctx, `SAVEPOINT preview_step`); err != nil {
		return "", err
	}
	after := len(s.after)
	err = fn()
	if err != nil {
		if _, rerr := s.tx.ExecContext(s.ctx, `ROLLBACK TO preview_step`); rerr != nil {
			return "", rerr
		}
		s.after = s.after[:after]
	}
	if _, rerr := s.tx.ExecContext(s.ctx, `RELEASE preview_step`); rerr != nil {
		return "", rerr
	}
	if msg, ok := refusal(err); ok {
		return msg, nil
	}
	return "", err
}

// settleWaiting moves the previews on that wait for a place, the oldest first. base empty:
// all of them.
func (p *Previews) settleWaiting(ctx context.Context, base string) {
	ids, err := p.ids(ctx, `SELECT id FROM previews WHERE state = 'limit' AND (?1 = '' OR base_project = ?1) ORDER BY created_at, id`, base)
	if err != nil {
		return
	}
	panel := p.panelOnce(ctx)
	for _, id := range ids {
		p.try(ctx, id, false, panel)
	}
}

// limit says why one more preview may not be made now, "" when it may. It is counted in the
// transaction that makes the project.
func (s *settling) limit() (string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT number FROM previews WHERE base_project = ? AND project_id IS NOT NULL AND id <> ? ORDER BY number`, s.base, s.id)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var open []string
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			return "", err
		}
		open = append(open, fmt.Sprintf("#%d", n))
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(open) >= s.maxOpen {
		return fmt.Sprintf("%d of %d previews are open: %s", len(open), s.maxOpen, strings.Join(open, ", ")), nil
	}
	var there int
	if err := s.tx.QueryRowContext(s.ctx, `SELECT COUNT(*) FROM previews v JOIN projects pr ON pr.id = v.project_id
		WHERE v.id <> ? AND ifnull(pr.server_name, '') = ? COLLATE NOCASE`, s.id, s.server).Scan(&there); err != nil {
		return "", err
	}
	if there >= maxPerServer {
		return fmt.Sprintf("%d previews are on this server, the most there can be", maxPerServer), nil
	}
	return "", nil
}

// held says why the project may not be copied now, "" when it may: an adoption holds one of
// its services (plan 0044).
func (s *settling) held() (string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT id FROM services WHERE project_id = ?`, s.baseID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return "", err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	for _, id := range ids {
		var h *jobs.HeldError
		switch err := jobs.Held(s.ctx, s.tx, id, 0); {
		case errors.As(err, &h):
			return h.Error(), nil
		case err != nil:
			return "", err
		}
	}
	return "", nil
}

// apply makes or changes the preview's project for the commit want. done false: the row says
// what it waits for, and nothing more happens now.
func (s *settling) apply(want string) (bool, error) {
	if s.project == 0 {
		reason, err := s.limit()
		if err != nil {
			return false, err
		}
		if reason != "" {
			return false, s.set("limit", reason)
		}
	}
	if reason, err := s.held(); err != nil || reason != "" {
		if err != nil {
			return false, err
		}
		return false, s.set("failed", reason)
	}
	// The file of this commit was refused: it is not parsed again until a push, a Rebuild or
	// another path.
	if s.compose != "" && s.readSHA == want && s.state == "failed" && s.reasonCode == codeFileRefused {
		return false, nil
	}
	if s.compose != "" && s.readSHA != want {
		return false, s.step(jobs.KindPreviewRead, want, "reading the Compose file")
	}
	reason, err := s.attempt(func() error { return s.writeProject(want) })
	if err != nil {
		return false, err
	}
	if reason != "" {
		if s.fileRefused {
			return false, s.setCode("failed", reason, codeFileRefused)
		}
		return false, s.set("failed", reason)
	}
	return true, nil
}

// writeProject makes or changes the project inside apply's savepoint.
func (s *settling) writeProject(want string) error {
	var file []byte
	var inFile []string
	if s.compose != "" {
		var err error
		if file, inFile, err = s.keptFile(want); err != nil {
			return err
		}
	}
	if yes, err := FromTemplate(s.ctx, s.tx, s.base); err != nil {
		return err
	} else if yes {
		return actions.Conflict("%s was made from a template, so it has no previews", s.base)
	}
	if s.fork {
		if _, err := checkServer(s.ctx, s.tx, s.server, s.panelID, true); err != nil {
			return err
		}
	}
	if !s.p.Kit.Ready() {
		return actions.Unavailable("previews are not available on this server")
	}
	base, err := servicesOf(s.ctx, s.tx, s.baseID)
	if err != nil {
		return err
	}
	// Asked again: the project may have changed since the settings were saved.
	if s.server != "" {
		if err := onEnrolled(s.ctx, s.tx, s.server, webhook.RepoKey(s.repo), s.fork, base); err != nil {
			return err
		}
	}
	created := s.project == 0
	name := projectName(s.base, s.baseID, s.number)
	if created {
		if err := s.p.Kit.Copy(s.ctx, s.tx, s.p.actor(s.base), s.base, name, fmt.Sprintf("pr-%d", s.number), s.server); err != nil {
			return err
		}
		if err := s.tx.QueryRowContext(s.ctx, `SELECT id FROM projects WHERE name = ?`, name).Scan(&s.project); err != nil {
			return err
		}
		if _, err := s.tx.ExecContext(s.ctx, `UPDATE previews SET project_id = ? WHERE id = ?`, s.project, s.id); err != nil {
			return err
		}
	}
	listed, err := (Deps{Box: s.p.Box}).openEnv(s.ctx, s.tx, s.baseID)
	if err != nil {
		return err
	}
	ids, err := s.services()
	if err != nil {
		return err
	}
	databases := map[string][]deploy.PreviewVar{}
	// Databases first: the others' variables are filled from theirs.
	slices.SortStableFunc(base, func(a, b baseService) int { return strings.Compare(b.engine, "") - strings.Compare(a.engine, "") })
	for _, b := range base {
		if b.engine == "" && slices.Contains(inFile, b.name) {
			continue // fileServices makes it
		}
		i := slices.IndexFunc(ids, func(x service) bool { return x.name == b.name })
		if i < 0 {
			continue // added to the project after the preview was made
		}
		id := ids[i].id
		var baseService int64
		if err := s.tx.QueryRowContext(s.ctx, `SELECT id FROM services WHERE project_id = ? AND name = ?`, s.baseID, b.name).Scan(&baseService); err != nil {
			return err
		}
		// A service that the file does not list, and that ran, stays as it is. Any other one is
		// the project's: what an earlier commit's file set does not stand.
		kept := s.compose != "" && b.engine == "" && ids[i].ran
		if b.engine == "" && !kept {
			if err := s.p.Kit.Restore(s.ctx, s.tx, id, baseService); err != nil {
				return err
			}
		}
		if err := s.p.Kit.Confine(s.ctx, s.tx, id, baseService, s.memory, s.cpus); err != nil {
			return err
		}
		var vars []deploy.PreviewVar
		if b.engine != "" {
			own, err := s.p.Kit.Env(s.ctx, s.tx, id)
			if err != nil {
				return err
			}
			// A database gets what its engine needs to start and be filled, whatever
			// the previews' limit says.
			mb, err := databaseMemoryMB(s.ctx, s.tx, baseService, b.engine, s.memory)
			if err != nil {
				return err
			}
			if _, err := s.tx.ExecContext(s.ctx, `UPDATE services SET memory_mb = ? WHERE id = ?`, mb, id); err != nil {
				return err
			}
			vars = databaseVars(own, b.engine, listed[b.name], s.fork)
			databases[b.name] = vars
		} else {
			if vars, err = s.p.Kit.RailpackPort(s.ctx, s.tx, id, serviceVars(listed[b.name], databases, s.fork)); err != nil {
				return err
			}
		}
		if !kept {
			if err := s.p.Kit.SetEnv(s.ctx, s.tx, s.p.actor(s.base), id, vars); err != nil {
				return err
			}
			if err := s.source(b, id); err != nil {
				return err
			}
		}
		if err := s.protect(b, id, baseService); err != nil {
			return err
		}
		if b.address {
			if err := s.address(b.name, id); err != nil {
				return err
			}
		}
	}
	var kept any // of the file, for the settles after this one
	if s.compose != "" {
		stack, err := s.fileServices(file, base, listed, databases)
		if err != nil {
			return err
		}
		data, err := json.Marshal(applied(stack))
		if err != nil {
			return err
		}
		kept = string(data)
	}
	// Copied data is never left without a password: the savepoint keeps the old login. A
	// copy that was only begun counts, as some of the data may be there.
	if s.seededAt != "" || s.seedStarted != "" {
		if open, err := s.openAddress(); err != nil {
			return err
		} else if open {
			return actions.Conflict("%s", seedNeedsLogin)
		}
	}
	at := s.stamp()
	_, err = s.tx.ExecContext(s.ctx, `UPDATE previews SET applied_sha = ?, applied_at = ?, applied_file = ? WHERE id = ?`, want, at, kept, s.id)
	s.applied, s.appliedAt = want, at
	return err
}

// sameRepo: the service builds from the pull request's repository.
func (s *settling) sameRepo(b baseService) bool {
	return b.repo != "" && webhook.RepoKey(b.repo) == webhook.RepoKey(s.repo)
}

// source points a service that is built at the pull request's branch; any other one from Git
// or an upload runs the image the project runs now.
func (s *settling) source(b baseService, id int64) error {
	if s.sameRepo(b) {
		branch := s.headRef
		if s.fork {
			branch = "pull-request" // a fork's branch name is a stranger's: its ref is by number
		}
		// The build fetches the commit from this ref of the project's own repository.
		ref, err := pullRef(s.fork, s.provider(), s.headRef, s.number)
		if err != nil {
			return actions.Conflict("%v", err)
		}
		_, err = s.tx.ExecContext(s.ctx, `UPDATE git_sources SET branch = ?, pinned_ref = ?, auto_deploy = 0, status_provider = NULL, status_credential_id = NULL,
			credential_id = CASE WHEN ?3 = 1 THEN NULL WHEN kind = 'git' THEN COALESCE((SELECT credential_id FROM preview_settings WHERE project_id = ?4), credential_id) END
			WHERE service_id = ?5`, branch, ref, s.fork, s.baseID, id)
		return err
	}
	if b.repo == "" && !b.built() {
		return nil // an image: the deploy takes the digest the project runs
	}
	if s.server != "" {
		return actions.Conflict("service %s runs an image that only the panel's server has", b.name)
	}
	_, err := s.tx.ExecContext(s.ctx, `DELETE FROM git_sources WHERE service_id = ?`, id)
	return err
}

// pullRef is the ref of the project's own repository a pull request's commit is fetched
// from.
func pullRef(fork bool, provider, headRef string, number int) (string, error) {
	switch {
	case !fork && build.ValidBranch(headRef) != nil:
		return "", errors.New("the branch's name cannot be used")
	case !fork:
		return "refs/heads/" + headRef, nil
	case strings.HasPrefix(provider, "gitlab"):
		return fmt.Sprintf("refs/merge-requests/%d/head", number), nil
	}
	return fmt.Sprintf("refs/pull/%d/head", number), nil
}

func (s *settling) provider() (p string) {
	_ = s.tx.QueryRowContext(s.ctx, `SELECT provider FROM previews WHERE id = ?`, s.id).Scan(&p)
	return p
}

// sendRoutes has the proxy read the logins of a preview again. Until it has them the
// preview does not count as behind a login, and each settle tries again. With no service
// live there is nothing to send: the deploy takes the login with it.
func (p *Previews) sendRoutes(preview int64) {
	p.async(func() {
		ctx := p.serverContext()
		var pending, service int64
		if err := p.DB.R.QueryRowContext(ctx, `SELECT v.login_pending, ifnull((SELECT s.id FROM services s WHERE s.project_id = v.project_id AND s.active_deploy_id IS NOT NULL LIMIT 1), 0)
			FROM previews v WHERE v.id = ?`, preview).Scan(&pending, &service); err != nil || pending == 0 {
			return
		}
		if service != 0 {
			send := p.Routes
			if send == nil {
				send = p.Kit.SendRoutes
			}
			if err := send(ctx, service); err != nil {
				p.log().Warn("a preview's login could not be sent to the proxy", "preview", preview, "err", agent.CleanText(err.Error(), 200))
				return
			}
		}
		// A change made meanwhile stays pending.
		if err := p.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE previews SET login_pending = 0 WHERE id = ? AND login_pending = ?`, preview, pending)
			return err
		}); err != nil {
			p.log().Warn("a sent login could not be recorded", "preview", preview, "err", agent.CleanText(err.Error(), 200))
		}
	})
}

// protect copies the logins; where the original has none, the preview login.
func (s *settling) protect(b baseService, id, base int64) (err error) {
	now := s.p.now().Unix()
	logins := func() (all string, err error) {
		err = s.tx.QueryRowContext(s.ctx, `SELECT ifnull(group_concat(username || ':' || password_hash, ','), '') FROM
			(SELECT username, password_hash FROM site_logins WHERE service_id = ? ORDER BY username)`, id).Scan(&all)
		return all, err
	}
	before, err := logins()
	if err != nil {
		return err
	}
	// A login that changed under a running preview reaches the proxy now, not with a deploy.
	defer func() {
		after, aerr := logins()
		if aerr != nil || after == before {
			return
		}
		if _, werr := s.tx.ExecContext(s.ctx, `UPDATE previews SET login_pending = login_pending + 1 WHERE id = ?`, s.id); werr != nil && err == nil {
			err = werr
		}
		s.sendLogin = true
	}()
	if _, err := s.tx.ExecContext(s.ctx, `DELETE FROM site_logins WHERE service_id = ?`, id); err != nil {
		return err
	}
	if b.login {
		_, err := s.tx.ExecContext(s.ctx, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at)
			SELECT ?, username, password_hash, ?, ? FROM site_logins WHERE service_id = ?`, id, now, now, base)
		return err
	}
	if b.address && s.loginUser != "" {
		_, err := s.tx.ExecContext(s.ctx, `INSERT INTO site_logins(service_id, username, password_hash, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
			id, s.loginUser, s.loginHash, now, now)
		return err
	}
	return nil
}

// address gives the service its name, once.
func (s *settling) address(name string, id int64) error {
	var has bool
	if err := s.tx.QueryRowContext(s.ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE service_id = ?)`, id).Scan(&has); err != nil || has {
		return err
	}
	// A service without internet gets no address: it keeps that setting (plan 0053 D7).
	var offline bool
	if err := s.tx.QueryRowContext(s.ctx, `SELECT no_internet FROM services WHERE id = ?`, id).Scan(&offline); err != nil || offline {
		return err
	}
	// Asked again in the transaction that adds a fork's name.
	if s.fork {
		if shared, err := SharedSite(s.ctx, s.tx, s.domain); err != nil {
			return err
		} else if shared != "" {
			return actions.Conflict("previews of forks need a domain of their own: %s now shares it with %s", s.domain, shared)
		}
	}
	return s.p.Kit.Address(s.ctx, s.tx, id, addressName(s.number, name, s.base, s.domain), s.wildcard)
}

// service is one service of the preview's project.
type service struct {
	id                 int64
	name, engine       string
	built              bool
	active             bool
	ran                bool // it went live once, whatever it does now
	liveAt, liveCommit string
}

func (s *settling) services() ([]service, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT sv.id, sv.name, ifnull(db.engine, ''), EXISTS (SELECT 1 FROM git_sources g WHERE g.service_id = sv.id),
		a.id IS NOT NULL, a.id IS NOT NULL OR EXISTS (SELECT 1 FROM deploys r WHERE r.service_id = sv.id AND r.status = 'succeeded'), ifnull(a.created_at, ''), ifnull(CASE WHEN json_valid(a.snapshot_json) THEN json_extract(a.snapshot_json, '$.commit') END, '')
		FROM services sv LEFT JOIN databases db ON db.service_id = sv.id LEFT JOIN deploys a ON a.id = sv.active_deploy_id
		WHERE sv.project_id = ? ORDER BY db.engine IS NULL, sv.name`, s.project)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []service
	for rows.Next() {
		var x service
		if err := rows.Scan(&x.id, &x.name, &x.engine, &x.built, &x.active, &x.ran, &x.liveAt, &x.liveCommit); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

func (s *settling) exists(query string, args ...any) (yes bool, err error) {
	err = s.tx.QueryRowContext(s.ctx, "SELECT EXISTS ("+query+")", args...).Scan(&yes)
	return yes, err
}

// outcome is what the newest try of a step came to.
type outcome int

const (
	stepNone   outcome = iota // nothing counts: queue it
	stepGood                  // it succeeded
	stepFailed                // it failed or was cancelled: not repeated
	stepCut                   // a restart cut it
)

func outcomeOf(status, code string) outcome {
	switch {
	case status == "" || status == "superseded":
		return stepNone
	case status == "succeeded":
		return stepGood
	case status == "failed" && (code == "interrupted" || code == deploy.CodeServerOffline || code == deploy.CodeServerDisconnected || code == deploy.CodeServerSyncing):
		return stepCut
	case status == "failed" || status == "cancelled":
		return stepFailed
	}
	return stepNone
}

// newest is the outcome of the newest row of table (deploys or builds) of the service since
// the commit was applied.
func (s *settling) newest(query string, args ...any) (outcome, error) {
	var status, code string
	err := s.tx.QueryRowContext(s.ctx, query, args...).Scan(&status, &code)
	if errors.Is(err, sql.ErrNoRows) {
		return stepNone, nil
	}
	return outcomeOf(status, code), err
}

// again reports whether a cut step is queued again: only at a start, at most twice a commit.
func (s *settling) again() bool {
	if s.boot && s.retries < maxRetries {
		s.retried = true
		return true
	}
	return false
}

// deploy queues what the applied project still misses at commit want and says where it
// stands.
func (s *settling) deploy(want string) error {
	services, err := s.services()
	if err != nil {
		return err
	}
	var failed, code string
	waiting := false
	fail := func(text, textCode string) {
		if failed == "" {
			failed, code = text, textCode
		}
	}
	// A copy that broke off, of a database the settings no longer name: nothing starts on
	// what is half there.
	if s.seededAt == "" && (s.halfCopied() || s.seedFrom != "" && slices.ContainsFunc(services, func(x service) bool { return x.engine == "" && x.ran })) {
		return s.set("failed", seedCut)
	}
	// Data is copied only under programs that never ran: what people did in a preview that
	// ran is not overwritten when copies are switched on later.
	ran := slices.ContainsFunc(services, func(x service) bool { return x.engine == "" && x.ran })
	databasesLive := true
	note := ""
	var inFile, notes []string
	var deps map[string][]string // of the file: who waits for whom
	if s.compose != "" {
		var kept appliedFile
		var data string
		if err := s.tx.QueryRowContext(s.ctx, `SELECT ifnull(applied_file, '') FROM previews WHERE id = ?`, s.id).Scan(&data); err != nil {
			return err
		}
		if data == "" {
			// Applied before this was kept: every service counts as the file's, with no order.
			for _, x := range services {
				kept.Services = append(kept.Services, appliedService{Name: x.name})
			}
		} else if err := json.Unmarshal([]byte(data), &kept); err != nil {
			return err
		}
		notes = kept.Notes
		// Databases first, then each after what it depends on (the reader's order).
		deps = map[string][]string{}
		at := map[string]int{}
		for i, svc := range kept.Services {
			inFile, at[svc.Name] = append(inFile, svc.Name), i
			// A database waits for nothing: every app waits for it.
			if slices.ContainsFunc(services, func(x service) bool { return x.name == svc.Name && x.engine == "" }) {
				deps[svc.Name] = svc.DependsOn
			}
		}
		slices.SortStableFunc(services, func(a, b service) int {
			if a.engine != "" || b.engine != "" {
				return strings.Compare(b.engine, a.engine)
			}
			return cmp.Compare(at[a.name], at[b.name])
		})
	}
	var left, dropped []string // apps left as they are: not the project's, and no longer in the file
	up := map[string]bool{}    // live at this commit
	broken := map[string]bool{}
	var waits []string
	for _, x := range services {
		if x.engine == "" && !databasesLive {
			waiting = true
			continue
		}
		if x.engine == "" && len(s.seed) > 0 && !s.fork && s.seededAt == "" { // a fork never gets a copy
			if ran {
				note = seedTooLate // no copy, and the preview goes on as before
			} else {
				// The data comes before the programs that read it.
				ok, err := s.seeded(want)
				if err != nil {
					return err
				}
				if !ok {
					return nil // seeded has set the state
				}
			}
		}
		// A database that runs is left alone; anything else must run this commit, or at least
		// a deploy made since the commit was applied.
		live := x.active && (x.engine != "" || x.liveAt >= s.appliedAt && (!x.built || x.liveCommit == want))
		busy, err := s.exists(`SELECT 1 FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, jobs.LockKey(x.id))
		if err != nil {
			return err
		}
		if x.engine == "" && !slices.Contains(inFile, x.name) {
			// One the project does not have is of an earlier commit's file, or was deleted from
			// the project: nothing is made of it.
			ours, err := s.exists(`SELECT 1 FROM services WHERE project_id = ? AND name = ?`, s.baseID, x.name)
			if err != nil {
				return err
			}
			switch {
			case !ours:
				left = append(left, x.name)
				live = true
			case s.compose != "" && x.ran:
				dropped = append(dropped, x.name)
				live = true
			}
		}
		if live && !busy {
			up[x.name] = true
			continue
		}
		if x.engine != "" {
			databasesLive = false
		}
		if busy {
			waiting = true
			continue
		}
		// Nothing is started before what it depends on runs, and not at all when that failed:
		// the reason shown is that one's.
		if i := slices.IndexFunc(deps[x.name], func(d string) bool { return !up[d] }); i >= 0 {
			if d := deps[x.name][i]; broken[d] {
				broken[x.name] = true
			} else if !slices.ContainsFunc(services, func(y service) bool { return y.name == d }) {
				fail(x.name+" depends on "+d+", which the project got after this preview was made: remove the preview, then press Rebuild", "")
				broken[x.name] = true
			} else {
				waiting = true
				waits = append(waits, x.name+" waits for "+d)
			}
			continue
		}
		last, step, err := s.lastStep(x, want)
		if err != nil {
			return err
		}
		if last == stepCut && s.again() {
			last = stepNone
		}
		switch last {
		case stepFailed, stepCut:
			fail(x.name+": the "+step+" failed", codeStepFailed)
			broken[x.name] = true
			continue
		}
		reason, err := s.attempt(func() error { return s.queue(x, want, slices.Contains(inFile, x.name)) })
		if err != nil {
			return err
		}
		if reason != "" {
			fail(x.name+": "+reason, "")
			broken[x.name] = true
			continue
		}
		waiting = true
	}
	switch {
	case failed != "":
		return s.setCode("failed", failed, code)
	case waiting:
		return s.show("creating", strings.Join(waits, "; "))
	}
	if len(left) > 0 {
		notes = append(notes, strings.Join(left, ", ")+": not in the project or its Compose file, and left as it is")
	}
	if len(dropped) > 0 {
		notes = append(notes, strings.Join(dropped, ", ")+": no longer in the Compose file, and left as it is")
	}
	if note != "" {
		notes = append(notes, note)
	}
	var offline string
	if err := s.tx.QueryRowContext(s.ctx, `SELECT ifnull(group_concat(name, ', '), '') FROM services v WHERE v.project_id = ? AND v.no_internet = 1
			AND NOT EXISTS (SELECT 1 FROM databases d WHERE d.service_id = v.id)`, s.project).Scan(&offline); err != nil {
		return err
	}
	if offline != "" {
		notes = append(notes, offline+": without internet, as in the project, so no address")
	}
	return s.show("active", strings.Join(notes, "; "))
}

// lastStep is what the newest build or deploy of want came to for x, which is not live.
func (s *settling) lastStep(x service, want string) (outcome, string, error) {
	const deployOf = `SELECT status, ifnull(reason_code, '') FROM deploys WHERE service_id = ?1 AND created_at >= ?2 AND (?3 = '' OR json_extract(snapshot_json, '$.commit') = ?3) ORDER BY id DESC LIMIT 1`
	commit := ""
	if x.built {
		commit = want
	}
	d, err := s.newest(deployOf, x.id, s.appliedAt, commit)
	if err != nil {
		return 0, "", err
	}
	// A deploy that succeeded and is not live was replaced by hand: it is made again.
	if d == stepGood {
		return stepNone, "", nil
	}
	if d != stepNone || !x.built {
		return d, "deploy", nil
	}
	b, err := s.newest(`SELECT status, ifnull(reason_code, '') FROM builds WHERE service_id = ? AND commit_sha = ? AND created_at >= ? ORDER BY id DESC LIMIT 1`, x.id, want, s.appliedAt)
	if err != nil {
		return 0, "", err
	}
	if b == stepGood { // built, and its deploy was never queued
		superseded, err := s.exists(`SELECT 1 FROM deploys WHERE service_id = ? AND created_at >= ? AND status = 'superseded'`, x.id, s.appliedAt)
		if err != nil || superseded {
			return stepNone, "", err
		}
		return stepFailed, "deploy", nil
	}
	return b, "build", nil
}

// queue queues the build of a service that is built, or the deploy of any other. inFile: the
// Compose file lists it.
func (s *settling) queue(x service, want string, inFile bool) error {
	step := jobs.PreviewStep{Preview: s.id, Commit: want}
	if x.built {
		set, err := build.LoadSettings(s.ctx, s.tx)
		if err != nil {
			return err
		}
		ref := s.headRef
		if s.fork {
			ref = "pull-request"
		}
		_, after, err := s.p.Jobs.EnqueuePreviewBuildTx(s.ctx, s.tx, step, jobs.NewBuild{ServiceID: x.id, Ref: ref, Trigger: jobs.TriggerWebhook,
			TimeoutS: deploy.BuildJobTimeout(set)})
		if err != nil {
			return err
		}
		s.after = append(s.after, after)
		return nil
	}
	// A database keeps the image it has; anything else takes the one the project runs.
	// So does one whose image the Compose file leaves as the project has it.
	var from int64
	var theirs, ours string
	err := s.tx.QueryRowContext(s.ctx, `SELECT b.id, b.image_ref, s.image_ref FROM services b, services s WHERE b.project_id = ? AND b.name = ? AND s.id = ?`, s.baseID, x.name, x.id).Scan(&from, &theirs, &ours)
	switch {
	case errors.Is(err, sql.ErrNoRows) && s.compose != "":
		from = 0 // one the file added
	case errors.Is(err, sql.ErrNoRows):
		return actions.Conflict("the project no longer has this service")
	case err != nil:
		return err
	case inFile && ours != theirs:
		from = 0
	}
	n, err := s.p.Kit.Deploy(s.ctx, s.tx, x.id, from)
	if err != nil {
		return err
	}
	_, after, err := s.p.Jobs.EnqueuePreviewDeployTx(s.ctx, s.tx, step, n)
	if err != nil {
		return err
	}
	s.after = append(s.after, after)
	return nil
}

const seedNeedsLogin = "a copy of a database needs a password: a service has an address and no login"

const (
	seedTooLate = "made before copying was switched on; remove it and press Rebuild to get a copy"
	seedCut     = "a copy of data broke off: remove the preview, then press Rebuild"
)

// halfCopied: a copy was begun for a database the settings do not ask a copy of any more.
func (s *settling) halfCopied() bool {
	if s.seedFrom == "" {
		return false
	}
	began := map[string]int64{}
	if json.Unmarshal([]byte(s.seedFrom), &began) != nil {
		return true
	}
	for name := range began {
		if !slices.Contains(s.seed, name) {
			return true
		}
	}
	return false
}

// openAddress reports whether a service of the preview has an address and no login.
func (s *settling) openAddress() (bool, error) {
	return s.exists(`SELECT 1 FROM services sv WHERE sv.project_id = ?1 AND EXISTS (SELECT 1 FROM domains d WHERE d.service_id = sv.id)
		AND NOT EXISTS (SELECT 1 FROM site_logins l WHERE l.service_id = sv.id)`, s.project)
}

// seeded reports whether the chosen databases hold their data; when not, it queues the copy
// or records that it failed.
func (s *settling) seeded(want string) (bool, error) {
	// A build or deploy from before copies were switched on could go live during the copy.
	if busy, err := s.exists(`SELECT 1 FROM jobs j JOIN services sv ON j.lock_key = 'service:' || sv.id WHERE sv.project_id = ?1
		AND sv.id NOT IN (SELECT service_id FROM databases) AND j.state IN ('queued', 'running')`, s.project); err != nil {
		return false, err
	} else if busy {
		return false, s.show("creating", "")
	}
	open, err := s.openAddress()
	if err != nil {
		return false, err
	}
	if open {
		return false, s.set("failed", seedNeedsLogin)
	}
	if reason, err := s.held(); err != nil || reason != "" {
		if err != nil {
			return false, err
		}
		return false, s.set("failed", reason)
	}
	for _, name := range s.seed {
		there, err := s.exists(`SELECT 1 FROM backups b JOIN services sv ON sv.id = b.service_id
			WHERE sv.project_id = ?1 AND sv.name = ?2 AND b.state = 'verified' AND b.missing_at IS NULL`, s.baseID, name)
		if err != nil {
			return false, err
		}
		if !there {
			return false, s.set("failed", "there is no backup of the database "+name+" that was read back")
		}
	}
	// A copy that cannot fit is said now, not found out when the database is killed.
	total, _, err := previewMemoryMB(s.ctx, s.tx, s.baseID, s.memory, s.compose != "" && !s.fork)
	if err != nil {
		return false, err
	}
	have, err := serverMemoryBytes(s.ctx, s.tx, s.server, s.p.HostMemory)
	if err != nil {
		return false, err
	}
	if reason := tooSmall(total, have); reason != "" {
		return false, s.set("failed", reason)
	}
	return false, s.step(jobs.KindPreviewSeed, want, "copying the data")
}

// step queues a preview_read or a preview_seed, once per commit: the newest try counts.
func (s *settling) step(kind, want, what string) error {
	// One such job at a time: a push during it waits for its end.
	if busy, err := s.exists(`SELECT 1 FROM jobs WHERE lock_key = ? AND state IN ('queued', 'running')`, jobs.PreviewLockKey(s.id)); err != nil {
		return err
	} else if busy {
		return s.show("creating", "")
	}
	var state, text string
	// A read queued before the row was last touched does not count: Rebuild and a change of
	// the settings ask for the file again, also while the old read still runs.
	since := s.appliedAt
	if kind == jobs.KindPreviewRead {
		since = s.updated
	}
	err := s.tx.QueryRowContext(s.ctx, `SELECT state, ifnull(error, '') FROM jobs WHERE lock_key = ? AND kind = ? AND json_extract(payload_json, '$.commit') = ? AND created_at >= ?
		ORDER BY id DESC LIMIT 1`, jobs.PreviewLockKey(s.id), kind, want, since).Scan(&state, &text)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case state == jobs.StateSucceeded && kind == jobs.KindPreviewRead: // read, and the file was dropped since
	case state == jobs.StateFailed && text == interruptedText && s.again():
	default:
		if text != "" && text != interruptedText {
			return s.set("failed", what+" failed: "+text) // the jobs' own sentences (read.go, seed.go)
		}
		return s.set("failed", what+" failed")
	}
	var after func()
	reason, err := s.attempt(func() (err error) {
		timeout := 3600
		if kind == jobs.KindPreviewSeed {
			timeout = jobs.BackupJobTimeoutS // a large database takes as long as its restore
		}
		_, after, err = s.p.Jobs.EnqueuePreviewJobTx(s.ctx, s.tx, kind, jobs.PreviewStep{Preview: s.id, Commit: want}, timeout)
		return err
	})
	if err != nil {
		return err
	}
	if reason != "" {
		return s.set("failed", reason)
	}
	s.after = append(s.after, after)
	return s.show("creating", "")
}
