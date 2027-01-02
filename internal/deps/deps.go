// Package deps is the dependency check of an app (plan 0061): off until an administrator
// switches it on, then the names and versions in the app's lock file are sent to OSV.dev
// after each deploy and once a day. An old, missing or unread list is "unknown", never "no
// known problems".
//
// Nothing runs by itself here: a job (deps_check), a daily housekeeping task that only
// queues jobs, and a hook after a deploy. Nothing of this package runs at load.
package deps

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/lockfile"
	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// SourceAlert is the alert source: one episode for each app.
const SourceAlert = "app_dependencies"

// TaskName is the daily housekeeping task: it only queues jobs.
const TaskName = "dependency_check"

const (
	maxTexts = 200
	stale    = 72 * time.Hour
)

// Queue is the part of the scheduler this package uses.
type Queue interface {
	EnqueueDeps(ctx context.Context, p jobs.DepsPayload) error
	Cancel(ctx context.Context, id int64, reason string) error
}

// Deps is what the check needs.
type Deps struct {
	DB    *store.Store
	Data  string
	Queue Queue
	OSV   *OSV
	// Files writes the lock files of folder, and of the root, of the service's repository
	// at commit into dir.
	Files func(ctx context.Context, service int64, commit, folder, dir string) ([]lockfile.File, error)
	// Read parses them; nil: in a child process.
	Read func(context.Context, lockfile.Task) (lockfile.Answer, error)
	// MayRead refuses the child on a server where it could harm the panel (plan 0059).
	MayRead func(context.Context) error
	// Used is CISA's list of problems used in attacks; known false: nothing is said.
	Used     func(context.Context) (map[string]string, bool)
	Episodes *shield.Episodes
	Log      *slog.Logger
	Now      func() time.Time
}

func (d *Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

func (d *Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.New(slog.DiscardHandler)
}

// app is a service as the check sees it.
type app struct {
	id            int64
	project, name string
	repo, dir     string // repo "": it does not build from Git; dir: the folder that is read
	deploy        int    // the number of the active deploy, 0 none
	commit        string // "" when it is not known
}

func (a app) ref() string { return a.project + "/" + a.name }

// The commit of the active deploy is that of its snapshot, else that of the build that made
// its image. The folder is that build's too: one that is saved and not deployed does not
// count as what runs.
const appQuery = `SELECT s.id, p.name, s.name, COALESCE(g.repo_url, ''), 
	COALESCE((SELECT b.source_dir FROM builds b WHERE b.service_id = s.id AND b.image_id = d.image_id AND b.source_dir IS NOT NULL AND b.source <> 'upload' ORDER BY b.id DESC LIMIT 1),
		NULLIF(CASE WHEN g.static_folder THEN json_extract(s.static_json, '$.dir') END, ''), g.context_dir, ''), COALESCE(d.number, 0),
	COALESCE(NULLIF(json_extract(d.snapshot_json, '$.commit'), ''),
		(SELECT b.commit_sha FROM builds b WHERE b.service_id = s.id AND b.image_id = d.image_id AND b.commit_sha IS NOT NULL AND b.source <> 'upload' ORDER BY b.id DESC LIMIT 1), '')
	FROM services s JOIN projects p ON p.id = s.project_id
	LEFT JOIN git_sources g ON g.service_id = s.id
	LEFT JOIN deploys d ON d.id = s.active_deploy_id
	WHERE NOT EXISTS (SELECT 1 FROM previews v WHERE v.project_id = p.id)`

func (d *Deps) apps(ctx context.Context, where string, args ...any) ([]app, error) {
	rows, err := d.DB.R.QueryContext(ctx, appQuery+where+` ORDER BY p.name, s.name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []app
	for rows.Next() {
		var a app
		if err := rows.Scan(&a.id, &a.project, &a.name, &a.repo, &a.dir, &a.deploy, &a.commit); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

var errNoApp = errors.New("deps: no such app")

func (d *Deps) app(ctx context.Context, where string, args ...any) (app, error) {
	l, err := d.apps(ctx, where, args...)
	if err != nil {
		return app{}, err
	}
	if len(l) == 0 {
		return app{}, errNoApp
	}
	return l[0], nil
}

// row is dependency_checks. The list (folder, commit, ...) is what was last read; what is
// shown of results comes only from the result fields, written with the findings.
type row struct {
	repo, waiting, commit, folder, file      string
	problem, problemSHA, problemFolder       string
	incomplete, never                        string
	deploy, leftOut                          int
	wholeRepo                                bool
	resultDeploy, resultCount, resultLeftOut int
	resultCommit, resultFolder, resultFile   string
	resultIncomplete, askedAt                string
	resultWhole, partial                     bool
	packages                                 []byte
}

// load reports on false when the check is off for the service.
func (d *Deps) load(ctx context.Context, service int64) (r row, on bool, err error) {
	err = d.DB.R.QueryRowContext(ctx, `SELECT repo_url, waiting, commit_sha, folder, file, problem, problem_sha, problem_folder, incomplete, deploy_number, left_out, whole_repo,
		result_deploy, result_count, result_left_out, result_commit, result_folder, result_file, result_incomplete, COALESCE(asked_at, ''), result_whole, partial, packages, never_send
		FROM dependency_checks WHERE service_id = ?`, service).
		Scan(&r.repo, &r.waiting, &r.commit, &r.folder, &r.file, &r.problem, &r.problemSHA, &r.problemFolder, &r.incomplete, &r.deploy, &r.leftOut, &r.wholeRepo,
			&r.resultDeploy, &r.resultCount, &r.resultLeftOut, &r.resultCommit, &r.resultFolder, &r.resultFile, &r.resultIncomplete, &r.askedAt, &r.resultWhole, &r.partial, &r.packages, &r.never)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	return r, err == nil, err
}

// readOf reports whether the stored list is of what the app runs: the commit and the folder.
func (r row) readOf(a app) bool { return a.commit == r.commit && a.dir == r.folder }

// failedOn reports whether the file of exactly this commit and folder could not be read.
func (r row) failedOn(a app) bool {
	return a.commit != "" && a.commit == r.problemSHA && a.dir == r.problemFolder
}

// errOff ends a run whose check was switched off.
var errOff = errors.New("deps: the check was switched off")

// still is asked before every request: the check is on, and the names that stay here are
// the ones the list was made with.
func (d *Deps) still(service int64, never string) func(context.Context) error {
	return func(ctx context.Context) error {
		var n int
		if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM dependency_checks WHERE service_id = ? AND waiting = '' AND never_send = ?`, service, never).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return errOff
		}
		return nil
	}
}

func (d *Deps) exec(ctx context.Context, q string, args ...any) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, q, args...)
		return err
	})
}

// Run is the deps_check job.
func (d *Deps) Run(ctx context.Context, j jobs.Job) error {
	var p jobs.DepsPayload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return errors.New("deps: the job's payload is not readable")
	}
	err := d.check(ctx, p.Service, p.Read)
	if errors.Is(err, errOff) || errors.Is(err, errNoApp) {
		return nil
	}
	return err
}

// check reads the lock file when it must and asks about it. What goes wrong outside is
// recorded on the row, in fixed words; the job fails only when the panel itself does.
func (d *Deps) check(ctx context.Context, service int64, read bool) error {
	r, on, err := d.load(ctx, service)
	if err != nil || !on || r.waiting != "" {
		return err
	}
	a, err := d.app(ctx, ` AND s.id = ?`, service)
	if err != nil {
		return err
	}
	if a.repo != r.repo {
		return nil // waits for an administrator; status says so
	}
	problem := func(why, sha string) error {
		return d.exec(ctx, `UPDATE dependency_checks SET problem = ?, problem_sha = ?, problem_folder = ? WHERE service_id = ?`, why, sha, a.dir, service)
	}
	// A file that could not be read is not tried again by itself for the same commit.
	if r.failedOn(a) && !read {
		return nil
	}
	if read || r.packages == nil || !r.readOf(a) {
		if a.commit == "" {
			return problem("nocommit", "")
		}
		if err := d.read(ctx, a, r.never); err != nil {
			var rf readFailed
			if errors.As(err, &rf) {
				if rf.forever {
					return problem(rf.why, a.commit)
				}
				return problem(rf.why, "")
			}
			return err
		}
		if r, on, err = d.load(ctx, service); err != nil || !on {
			return err
		}
	}
	return d.ask(ctx, a, r)
}

type readFailed struct {
	why     string
	forever bool // not tried again until the next commit or "Check now"
}

func (e readFailed) Error() string { return e.why }

// read reads the lock file at the app's commit and stores the list.
func (d *Deps) read(ctx context.Context, a app, never string) error {
	if d.MayRead != nil {
		if err := d.MayRead(ctx); err != nil {
			return readFailed{why: err.Error()}
		}
	}
	base := filepath.Join(d.Data, "deps")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return readFailed{why: "disk"}
	}
	// One check runs at a time: what is there is left over from a crash.
	if old, err := filepath.Glob(filepath.Join(base, "read-*")); err == nil {
		for _, p := range old {
			_ = os.RemoveAll(p)
		}
	}
	dir, err := os.MkdirTemp(base, "read-*")
	if err != nil {
		return readFailed{why: "disk"}
	}
	defer os.RemoveAll(dir)
	if err := d.still(a.id, never)(ctx); err != nil {
		return err
	}
	files, err := d.Files(ctx, a.id, a.commit, a.dir, dir)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, deploy.ErrBuiltElsewhere) {
			return readFailed{why: "elsewhere"}
		}
		d.log().Warn("dependencies: the repository could not be read", "service", a.ref(), "err", err.Error())
		return readFailed{why: "git"}
	}
	if len(files) == 0 {
		return readFailed{why: "nofile", forever: true}
	}
	parse := d.Read
	if parse == nil {
		parse = lockfile.ReadInChild
	}
	ans, err := parse(ctx, lockfile.Task{Files: files, Owner: owner(a.repo)})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return readFailed{why: "Could not be read", forever: true}
	}
	var used, bad []string
	for _, f := range ans.Files {
		if f.Why == "" {
			used = append(used, f.Name)
		} else {
			bad = append(bad, fileProblem(f.Name, f.Why))
		}
	}
	if len(used) == 0 {
		if len(bad) == 0 {
			return readFailed{why: "nofile", forever: true}
		}
		return readFailed{why: strings.Join(bad, "; "), forever: true}
	}
	// Before the list is stored: what stays here is never in it.
	kept := withhold(ans.Packages, strings.Fields(never))
	ans.LeftOut += len(ans.Packages) - len(kept)
	ans.Packages = kept
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if err := json.NewEncoder(z).Encode(ans.Packages); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	return d.exec(ctx, `UPDATE dependency_checks SET commit_sha = ?, folder = ?, deploy_number = ?, file = ?, whole_repo = ?, packages = ?, package_count = ?, left_out = ?,
		read_at = ?, incomplete = ?, problem = '', problem_sha = '', problem_folder = '' WHERE service_id = ? AND never_send = ?`,
		a.commit, a.dir, a.deploy, strings.Join(used, ", "), ans.WholeRepo, buf.Bytes(), len(ans.Packages), ans.LeftOut, jobs.FormatTime(d.now()), strings.Join(bad, "; "), a.id, never)
}

// withhold is list without the names that begin with one of the prefixes. Case does not
// count, and for PyPI "_", "." and "-" are one letter, as PyPI has it.
func withhold(list []lockfile.Package, prefixes []string) []lockfile.Package {
	if len(prefixes) == 0 {
		return list
	}
	return slices.DeleteFunc(list, func(p lockfile.Package) bool {
		form := strings.ToLower
		if p.Ecosystem == lockfile.PyPI {
			form = pypiRuns
		}
		name := form(p.Name)
		return slices.ContainsFunc(prefixes, func(x string) bool { return strings.HasPrefix(name, form(x)) })
	})
}

// pypiRuns writes every run of "-", "_" and "." as one "-". The one at the end stays: it is
// part of what a beginning says.
func pypiRuns(s string) string {
	var b strings.Builder
	dash := false
	for _, c := range strings.ToLower(s) {
		if c == '-' || c == '_' || c == '.' {
			if !dash {
				b.WriteByte('-')
			}
			dash = true
			continue
		}
		dash = false
		b.WriteRune(c)
	}
	return b.String()
}

func fileProblem(name, why string) string {
	if why == lockfile.ErrOtherSource.Error() {
		return name + " uses another package source; nothing of it was sent"
	}
	if why == lockfile.ErrUnsafe.Error() {
		return "cannot read " + name + " safely; nothing of it was sent"
	}
	return name + ": " + why
}

// owner is "host/owner" of a repository address, without a port: module paths have none.
func owner(repo string) string {
	r, err := build.ParseRepoURL(repo)
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(r.Path, "/"), "/")
	return r.Host + "/" + first
}

func packages(b []byte) ([]lockfile.Package, error) {
	if b == nil {
		return nil, nil
	}
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var out []lockfile.Package
	err = json.NewDecoder(io.LimitReader(z, 4<<20)).Decode(&out)
	return out, err
}

// found is one finding before it is stored.
type found struct {
	id string
	p  lockfile.Package
}

// ask asks OSV about the stored list and replaces the findings.
func (d *Deps) ask(ctx context.Context, a app, r row) error {
	list, err := packages(r.packages)
	if err != nil {
		return fmt.Errorf("deps: the stored list: %w", err)
	}
	fail := func(err error) error {
		if errors.Is(err, errOff) || ctx.Err() != nil {
			return err
		}
		return d.exec(ctx, `UPDATE dependency_checks SET problem = 'osv' WHERE service_id = ?`, a.id)
	}
	keys := make([]Key, len(list))
	for i, p := range list {
		keys[i] = Key{p.Ecosystem, p.Name, p.Version}
	}
	before := d.still(a.id, r.never)
	refs, complete, err := d.OSV.Query(ctx, keys, before)
	if err != nil {
		return fail(err)
	}
	var finds []found
	modified := map[string]string{}
	for i, p := range list {
		for _, ref := range refs[keys[i]] {
			finds = append(finds, found{ref.ID, p})
			modified[ref.ID] = ref.Modified
		}
	}
	now := jobs.FormatTime(d.now())
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// An answer that is not complete never moves "asked": it cannot say "none". What is
		// said of the results is written with them, here and nowhere else.
		res, err := tx.ExecContext(ctx, `UPDATE dependency_checks SET result_deploy = ?, result_count = ?, result_left_out = ?, result_commit = ?, result_folder = ?,
			result_file = ?, result_whole = ?, result_incomplete = ?, partial = ?, problem = '', asked_at = CASE WHEN ? THEN ? ELSE asked_at END
			WHERE service_id = ? AND waiting = ''`, r.deploy, len(list), r.leftOut, r.commit, r.folder, r.file, r.wholeRepo, r.incomplete, !complete, complete, now, a.id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return errOff
		}
		first := map[string]string{}
		rows, err := tx.QueryContext(ctx, `SELECT osv_id || ' ' || ecosystem || ' ' || package, first_seen FROM dependency_findings WHERE service_id = ?`, a.id)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k, at string
			if err := rows.Scan(&k, &at); err != nil {
				rows.Close()
				return err
			}
			first[k] = at
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM dependency_findings WHERE service_id = ?`, a.id); err != nil {
			return err
		}
		for _, f := range finds {
			at := first[f.id+" "+f.p.Ecosystem+" "+f.p.Name]
			if at == "" {
				at = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO dependency_findings(service_id, osv_id, package, version, ecosystem, dev, first_seen) VALUES (?, ?, ?, ?, ?, ?, ?)`,
				a.id, f.id, f.p.Name, f.p.Version, f.p.Ecosystem, f.p.Dev, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// The answer about the packages is stored; the texts come after, so a slow line or one
	// bad text never costs the findings.
	if err := d.texts(ctx, modified, before); err != nil {
		return err
	}
	d.alert(ctx, a)
	return nil
}

// textsReserve is how long before the job's limit the reading of texts stops.
const textsReserve = 30 * time.Second

// texts reads and stores, one by one, the records that are new or changed, at most maxTexts
// in a run. One that cannot be read is shown by its id and tried again the next day; the
// next run goes on with the ones that are missing.
func (d *Deps) texts(ctx context.Context, modified map[string]string, before func(context.Context) error) error {
	ids := make([]string, 0, len(modified))
	for id := range modified {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	until := ctx
	if end, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		until, cancel = context.WithDeadline(ctx, end.Add(-textsReserve))
		defer cancel()
	}
	read := 0
	for _, id := range ids {
		if read == maxTexts || until.Err() != nil {
			break
		}
		var have string
		err := d.DB.R.QueryRowContext(ctx, `SELECT modified FROM osv_records WHERE osv_id = ?`, id).Scan(&have)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && have == modified[id] {
			continue
		}
		if err := before(ctx); err != nil {
			return err
		}
		read++
		rec, err := d.OSV.Record(until, id)
		if err != nil {
			continue
		}
		fixed, err := json.Marshal(rec.Fixed)
		if err != nil {
			return err
		}
		if err := d.exec(ctx, `INSERT INTO osv_records(osv_id, modified, cve, summary, severity, withdrawn, fixed) VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(osv_id) DO UPDATE SET modified = excluded.modified, cve = excluded.cve, summary = excluded.summary,
			severity = excluded.severity, withdrawn = excluded.withdrawn, fixed = excluded.fixed`,
			rec.ID, modified[id], rec.CVE, rec.Summary, rec.Severity, rec.Withdrawn, string(fixed)); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// AfterDeploy queues the check of the app whose deploy just ended well. It only queues, so
// a deploy is neither slower nor failed by it; a missed one is made up by the daily task.
func (d *Deps) AfterDeploy(ctx context.Context, job int64) {
	var service int64
	err := d.DB.R.QueryRowContext(ctx, `SELECT d.service_id FROM deploys d JOIN dependency_checks c ON c.service_id = d.service_id WHERE d.job_id = ? AND d.status = 'succeeded' AND c.waiting = ''`, job).Scan(&service)
	if err != nil {
		return
	}
	a, err := d.app(ctx, ` AND s.id = ?`, service)
	if err != nil {
		return
	}
	r, on, err := d.load(ctx, service)
	if err != nil || !on || a.commit != "" && r.readOf(a) {
		return
	}
	if err := d.Queue.EnqueueDeps(ctx, jobs.DepsPayload{Service: service, Read: true}); err != nil {
		d.log().Warn("dependencies: the check could not be queued", "service", a.ref(), "err", err.Error())
	}
}

// Task is the daily run: it compares what was read with what runs, oldest asked first, and
// only queues.
func (d *Deps) Task(ctx context.Context) (string, error) {
	if err := d.exec(ctx, `DELETE FROM osv_records WHERE osv_id NOT IN (SELECT osv_id FROM dependency_findings)`); err != nil {
		return "", err
	}
	d.closeGone(ctx)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT service_id FROM dependency_checks WHERE waiting = '' ORDER BY COALESCE(asked_at, ''), service_id`)
	if err != nil {
		return "", err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return "", err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if len(ids) == 0 {
		return "No app has the check switched on.", nil
	}
	n := 0
	for _, id := range ids {
		a, err := d.app(ctx, ` AND s.id = ?`, id)
		if errors.Is(err, errNoApp) {
			continue
		}
		if err != nil {
			return "", err
		}
		r, on, err := d.load(ctx, id)
		if err != nil {
			return "", err
		}
		if !on || a.repo != r.repo {
			continue
		}
		d.alert(ctx, a) // an answer that grew old stays as it is; a removed app's is closed below
		if err := d.Queue.EnqueueDeps(ctx, jobs.DepsPayload{Service: id, Read: !r.readOf(a) && !r.failedOn(a)}); err != nil {
			return "", err
		}
		n++
	}
	return fmt.Sprintf("Queued %d checks.", n), nil
}
