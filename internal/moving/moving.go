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
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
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
	}
	// Ask and Now are replaced by tests; nil: movein.Ask and the clock.
	Ask func(ctx context.Context, addr, host string) movein.Answer
	Now func() time.Time
}

// saved is the report_json column.
type saved struct {
	Report  movein.Report            `json:"report"`
	Answers map[string]movein.Answer `json:"answers,omitempty"`
	At      string                   `json:"looked_at"`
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
}

// Register adds the actions.
func Register(r *actions.Registry, d Deps) {
	if d.Ask == nil {
		d.Ask = movein.Ask
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	var one sync.Mutex // one look at a time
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
			s := saved{Report: rep, Answers: ask(ctx, d, rep), At: d.Now().UTC().Format(time.RFC3339)}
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
}

// ask asks the old proxy, on this machine, what it answers for each host name without a
// login. A name that is not asked stays "not known".
func ask(ctx context.Context, d Deps, rep movein.Report) map[string]movein.Answer {
	out := map[string]movein.Answer{}
	if rep.ProxyPort < 1 || rep.ProxyPort > 65535 {
		return out
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(rep.ProxyPort))
	var names []string
	for _, h := range movein.SignIns(rep, movein.HostFacts{}) {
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
		res, err := tx.ExecContext(ctx, `UPDATE movein SET kind = ?, old_version = ?, report_json = ? WHERE state = 'open' AND server_name IS NULL`,
			kind, s.Report.OldVersion, string(b))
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
	v := View{Report: movein.Report{Apps: []movein.App{}, Hosts: []movein.Host{}}, Apps: []movein.AppVerdict{}, Hosts: []movein.HostVerdict{}, Groups: [][]string{}}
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
	f := movein.HostFacts{Answers: s.Answers}
	v.Apps = movein.Verdicts(s.Report, nil, f)
	v.Hosts = movein.SignIns(s.Report, f)
	v.Groups = movein.Groups(s.Report.Apps)
	if v.Groups == nil {
		v.Groups = [][]string{}
	}
	return v, nil
}
