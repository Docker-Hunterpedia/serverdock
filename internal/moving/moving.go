// Package moving is the actions of moving in from another panel (plan 0056): the look at it
// and what was saved of the look. The rules on what was found are in package movein. Only a
// signed-in administrator may call them: no API token, AI client or member.
package moving

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Bounds on asking the old proxy's routes.
const (
	maxAsked  = 100
	askAtOnce = 8
	askBound  = 30 * time.Second
)

// Deps are what the actions need.
type Deps struct {
	DB *store.Store
	// Look is this server's agent.
	Look interface {
		OldLook(ctx context.Context) (movein.Report, error)
		OldRecords(ctx context.Context) (movein.Records, error)
	}
	// Box seals what of the records is a secret.
	Box *secretbox.Box
	// OnRead tells people that the old panel's database was read; nil: nobody is told.
	OnRead func()
	// Ask and Now are replaced by tests; nil: movein.Ask and the clock.
	Ask func(ctx context.Context, addr, host string) movein.Answer
	Now func() time.Time
}

// saved is the report_json column.
type saved struct {
	Report  movein.Report            `json:"report"`
	Answers map[string]movein.Answer `json:"answers,omitempty"`
	At      string                   `json:"looked_at"`
	// Records are the plain fields of the old panel's database: no hash and no command.
	Records *movein.Records `json:"records,omitempty"`
}

// NoInput is the input of movein.look and movein.get.
type NoInput struct{}

// Validate has nothing to check.
func (NoInput) Validate() error { return nil }

// View is the open move as the pages show it.
type View struct {
	// Open is false when no move was started: the rest is empty then.
	Open     bool                 `json:"open"`
	ID       int64                `json:"id,omitempty"`
	LookedAt string               `json:"looked_at,omitempty"`
	Report   movein.Report        `json:"report"`
	Apps     []movein.AppVerdict  `json:"apps"`
	Hosts    []movein.HostVerdict `json:"hosts"`
	Groups   [][]string           `json:"groups" doc:"the ids of the apps that move together"`
	// Records is nil until the old panel's database was read.
	Records *RecordsView `json:"records,omitempty"`
	// Chosen are the groups a person decided about, without any value.
	Chosen []GroupView `json:"chosen"`
}

// RecordsView is what of the database's records a browser gets: no hash and no command.
type RecordsView struct {
	ReadAt  string      `json:"read_at"`
	Cleanup movein.Fact `json:"cleanup" doc:"the old panel's nightly clean-up: yes, no or not known"`
	// Apps holds, by the id of an app of the report, what the database says about it.
	Apps         map[string]movein.RecordApp `json:"apps"`
	Logins       []LoginView                 `json:"logins"`
	Schedules    []ScheduleView              `json:"schedules"`
	Backups      []movein.RecordBackup       `json:"backups"`
	Redirects    []movein.RecordRedirect     `json:"redirects"`
	Ports        []movein.RecordPort         `json:"ports"`
	Destinations []string                    `json:"destinations"`
	Registries   []string                    `json:"registries"`
}

// LoginView is a login of an app: who, never a password or its hash.
type LoginView struct {
	AppName string `json:"app_name"`
	User    string `json:"user"`
}

// ScheduleView is a scheduled command without the command.
type ScheduleView struct {
	AppName string `json:"app_name,omitempty"`
	Name    string `json:"name"`
	Cron    string `json:"cron"`
	Enabled bool   `json:"enabled"`
}

// sealedRecords is the sealed column: the secrets of the records.
type sealedRecords struct {
	Logins    []movein.RecordLogin    `json:"logins,omitempty"`
	Schedules []movein.RecordSchedule `json:"schedules,omitempty"`
}

// keepFor is how long read records stay after their last use.
const keepFor = 30 * 24 * time.Hour

func sealedAAD(id int64) string { return "movein/" + strconv.FormatInt(id, 10) + "/sealed" }

// thisServer is what the audit rows name.
func thisServer(NoInput) string { return "this server" }

// Register adds the actions.
func Register(r *actions.Registry, d Deps) {
	if d.Ask == nil {
		d.Ask = movein.Ask
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	var one sync.Mutex // one look or read at a time
	actions.Register(r, actions.Def[NoInput, View]{
		Name:    "movein.look",
		Summary: "Look at what another panel on this server runs, from Docker and its proxy's own files, and save the report without any value. Nothing of the other panel is changed.",
		Risk:    actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true, AuditRead: true,
		Execute: func(ctx context.Context, c actions.Call, _ NoInput) (View, error) {
			one.Lock()
			defer one.Unlock()
			rep, err := d.Look.OldLook(ctx)
			if err != nil {
				return View{}, err
			}
			prev, err := load(ctx, d)
			if err != nil {
				return View{}, err
			}
			s := saved{Report: rep, At: d.Now().UTC().Format(time.RFC3339)}
			if prev.Report.Kind == rep.Kind {
				s.Records = prev.Records // a new look keeps what was read
			}
			s.Answers = ask(ctx, d, s)
			if err := save(ctx, d, c.Actor.ID(), s); err != nil {
				return View{}, err
			}
			return read(ctx, d)
		},
	})
	actions.Register(r, actions.Def[NoInput, View]{
		Name: "movein.get", Summary: "The saved look at another panel: its apps, what each needs to move, and its host names.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ NoInput) (View, error) {
			return read(ctx, d)
		},
	})
	actions.Register(r, actions.Def[NoInput, View]{
		Name: "movein.read_records",
		Summary: "Read Dokploy's database, read only: names, sources, hosts, mounts, rules, ports, logins, schedules and backups. No variable is read. " +
			"Login passwords become hashes, which are kept sealed with the schedules' commands.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, RecentCode: true,
		Target: thisServer,
		Execute: func(ctx context.Context, _ actions.Call, _ NoInput) (View, error) {
			one.Lock()
			defer one.Unlock()
			return readRecords(ctx, d)
		},
	})
	actions.Register(r, actions.Def[ChooseIn, View]{
		Name: "movein.choose",
		Summary: "Say for one group of apps of the old panel what the new services are called, which stay, and type the values ServerDock cannot read. " +
			"Values are kept sealed and never returned. Nothing is made yet.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in ChooseIn) string { return in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in ChooseIn) (View, error) {
			one.Lock()
			defer one.Unlock()
			return choose(ctx, d, in)
		},
	})
	actions.Register(r, actions.Def[NoInput, View]{
		Name: "movein.forget_records", Summary: "Forget what was read from the old panel's database, the sealed hashes and commands included.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: thisServer,
		Execute: func(ctx context.Context, _ actions.Call, _ NoInput) (View, error) {
			one.Lock()
			defer one.Unlock()
			if err := forget(ctx, d, `state = 'open'`); err != nil {
				return View{}, err
			}
			return read(ctx, d)
		},
	})
}

// ask asks the old proxy, on this machine, what it answers for each host name without a
// login. A name that is not asked stays "not known".
func ask(ctx context.Context, d Deps, s saved) map[string]movein.Answer {
	rep := s.Report
	out := map[string]movein.Answer{}
	if rep.ProxyPort < 1 || rep.ProxyPort > 65535 {
		return out
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(rep.ProxyPort))
	var names []string
	_, facts := facts(s)
	for _, h := range movein.SignIns(rep, facts) {
		if len(names) < maxAsked {
			names = append(names, h.Name)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, askBound)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, askAtOnce)
	for _, name := range names {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			a := d.Ask(ctx, addr, name)
			mu.Lock()
			defer mu.Unlock()
			out[name] = a
		})
	}
	wg.Wait()
	return out
}

// facts are what the verdicts take beside the report.
func facts(s saved) (map[string]movein.Record, movein.HostFacts) {
	f := movein.HostFacts{Answers: s.Answers}
	if s.Records == nil {
		return nil, f
	}
	byApp, hosts, _ := movein.Attach(s.Report, *s.Records)
	f.Records = hosts
	return byApp, f
}

// load is the saved report of the open move of this server; empty when there is none.
func load(ctx context.Context, d Deps) (saved, error) {
	var s saved
	var body string
	err := d.DB.R.QueryRowContext(ctx, `SELECT report_json FROM movein WHERE state = 'open' AND server_name IS NULL`).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	} else if err != nil {
		return s, err
	}
	if json.Unmarshal([]byte(body), &s) != nil {
		return saved{}, nil // a new look replaces what cannot be read
	}
	return s, nil
}

// readRecords reads the old panel's database into the open move.
func readRecords(ctx context.Context, d Deps) (View, error) {
	s, err := load(ctx, d)
	if err != nil {
		return View{}, err
	}
	if s.Report.Kind != "dokploy" {
		return View{}, actions.Conflict("look at the server first: records are read from Dokploy only")
	}
	rec, err := d.Look.OldRecords(ctx)
	if err != nil {
		return View{}, readError(err)
	}
	if d.OnRead != nil {
		d.OnRead()
	}
	var secret sealedRecords
	for i, l := range rec.Logins {
		secret.Logins = append(secret.Logins, l)
		rec.Logins[i].Hash = ""
	}
	for i, c := range rec.Schedules {
		secret.Schedules = append(secret.Schedules, c)
		rec.Schedules[i].Command = ""
	}
	plain, err := json.Marshal(secret)
	if err != nil {
		return View{}, errors.New("movein: the records could not be kept")
	}
	s.Records = &rec
	s.Answers = ask(ctx, d, s)
	body, err := json.Marshal(s)
	if err != nil {
		return View{}, errors.New("movein: the records could not be kept")
	}
	cleanup := map[movein.Fact]string{movein.Yes: "on", movein.No: "off"}[rec.Cleanup]
	if cleanup == "" {
		cleanup = "unknown"
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM movein WHERE state = 'open' AND server_name IS NULL`).Scan(&id); err != nil {
			return err
		}
		sealed, err := d.Box.Seal(sealedAAD(id), plain)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE movein SET report_json = ?, sealed = ?, records_at = ?, cleanup = ? WHERE id = ?`,
			string(body), sealed, d.Now().UTC().Format(time.RFC3339), cleanup, id)
		return err
	})
	if err != nil {
		return View{}, err
	}
	return read(ctx, d)
}

// readError is what a failed read says: one of the fixed sentences, never other text of the
// agent or of anything behind it.
func readError(err error) error {
	said := []string{movein.RecordsTooLarge, movein.RecordsNoDatabase, movein.RecordsTwoDatabases, movein.RecordsUnknownVersion}
	if oe := (*agent.OpError)(nil); errors.As(err, &oe) && slices.Contains(said, oe.Msg) {
		return actions.Conflict("%s", oe.Msg)
	}
	return actions.Unavailable("%s", movein.RecordsFailed)
}

// forgotten is report_json without the records and without the answers, which name hosts
// the records told of. A report that cannot be read is dropped whole.
const forgotten = `CASE WHEN json_valid(report_json) THEN json_remove(report_json, '$.records', '$.answers') ELSE '{}' END`

// forget removes the records of every move that where selects. where is a fixed text.
func forget(ctx context.Context, d Deps, where string, args ...any) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE movein SET report_json = `+forgotten+`, sealed = NULL, records_at = NULL,
			cleanup = 'unknown' WHERE `+where, args...)
		return err
	})
}

// Sweep forgets records that were not used for 30 days, and those of a move that ended. It
// runs at the start and with the daily job.
func Sweep(ctx context.Context, d Deps) error {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	// The values a person typed go when their move is over.
	if _, err := d.DB.W.ExecContext(ctx, `UPDATE movein_groups SET sealed_choices = NULL
		WHERE sealed_choices IS NOT NULL AND movein_id IN (SELECT id FROM movein WHERE state != 'open')`); err != nil {
		return err
	}
	return forget(ctx, d, `records_at IS NOT NULL AND (state != 'open' OR records_at < ?)`, now().Add(-keepFor).UTC().Format(time.RFC3339))
}

// save keeps the report in the open move of this server, or starts one.
func save(ctx context.Context, d Deps, actor string, s saved) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	kind := s.Report.Kind
	if !slices.Contains([]string{"dokploy", "coolify", "docker"}, kind) {
		return errors.New("movein: unknown kind of panel")
	}
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// A look keeps the records' time current: it is a use of them. Records of another
		// panel than the one seen now are dropped with their secrets.
		res, err := tx.ExecContext(ctx, `UPDATE movein SET kind = ?1, old_version = ?2, report_json = ?3,
			sealed = CASE WHEN ?4 THEN sealed END, records_at = CASE WHEN ?4 THEN ?5 END, cleanup = CASE WHEN ?4 THEN cleanup ELSE 'unknown' END
			WHERE state = 'open' AND server_name IS NULL`, kind, s.Report.OldVersion, string(b), s.Records != nil, s.At)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n > 0 {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO movein (kind, old_version, report_json, created_by, created_at) VALUES (?, ?, ?, ?, ?)`,
			kind, s.Report.OldVersion, string(b), actor, s.At)
		return err
	})
}

// read is the open move of this server, with the rules applied to what was saved.
func read(ctx context.Context, d Deps) (View, error) {
	v := View{Report: movein.Report{Apps: []movein.App{}, Hosts: []movein.Host{}}, Apps: []movein.AppVerdict{}, Hosts: []movein.HostVerdict{}, Groups: [][]string{}, Chosen: []GroupView{}}
	var body string
	err := d.DB.R.QueryRowContext(ctx, `SELECT id, report_json FROM movein WHERE state = 'open' AND server_name IS NULL`).Scan(&v.ID, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return v, nil
	} else if err != nil {
		return v, err
	}
	var s saved
	if err := json.Unmarshal([]byte(body), &s); err != nil {
		return v, errors.New("movein: the saved report cannot be read: look again")
	}
	v.Open, v.LookedAt, v.Report = true, s.At, s.Report
	groups, err := groupsOf(ctx, d.DB.R, v.ID)
	if err != nil {
		return v, err
	}
	for _, g := range groups {
		v.Chosen = append(v.Chosen, g.GroupView)
	}
	byApp, f := facts(s)
	if s.Records != nil {
		rec := *s.Records
		_, _, of := movein.Attach(s.Report, rec)
		rv := &RecordsView{Cleanup: rec.Cleanup, Apps: of, Logins: []LoginView{}, Schedules: []ScheduleView{}, Backups: orEmpty(rec.Backups),
			Redirects: orEmpty(rec.Redirects), Ports: orEmpty(rec.Ports), Destinations: orEmpty(rec.Destinations), Registries: orEmpty(rec.Registries)}
		for _, l := range rec.Logins {
			rv.Logins = append(rv.Logins, LoginView{AppName: l.AppName, User: l.User})
		}
		for _, c := range rec.Schedules {
			rv.Schedules = append(rv.Schedules, ScheduleView{AppName: c.AppName, Name: c.Name, Cron: c.Cron, Enabled: c.Enabled})
		}
		if err := d.DB.R.QueryRowContext(ctx, `SELECT coalesce(records_at, '') FROM movein WHERE id = ?`, v.ID).Scan(&rv.ReadAt); err != nil {
			return v, err
		}
		v.Records = rv
	}
	v.Apps = movein.Verdicts(s.Report, byApp, f)
	v.Hosts = movein.SignIns(s.Report, f)
	v.Groups = movein.Groups(s.Report.Apps)
	if v.Groups == nil {
		v.Groups = [][]string{}
	}
	return v, nil
}

func orEmpty[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}
