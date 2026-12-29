package uptime

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/probe"
)

// The actions of the uptime checks (plan 0063). Who sees how much of an address is decided
// here, by showFor, and nowhere else.

// NameIn names one check.
type NameIn struct {
	Name string `json:"name" doc:"the check's name"`
}

// Validate implements actions.Validator.
func (in NameIn) Validate() error {
	if !ValidName(in.Name) {
		return errors.New("name is the check's name")
	}
	return nil
}

// ListIn has nothing.
type ListIn struct{}

// Validate implements actions.Validator.
func (ListIn) Validate() error { return nil }

// SaveIn is what a check is made of.
type SaveIn struct {
	Name      string `json:"name" doc:"letters, digits, spaces, dot, dash or underscore; at most 60"`
	Kind      string `json:"kind" doc:"http or tcp"`
	Address   string `json:"address,omitempty" sd:"secret" doc:"http: http(s)://host/path; tcp: host:port. No user name or password. An update without it keeps the address. It may hold a token, so it is stored sealed"`
	Expected  string `json:"expected,omitempty" doc:"http: the expected status, such as 200 or 200-399 (default 200-399)"`
	Word      string `json:"word,omitempty" sd:"secret" doc:"http: a word the answer must contain, at most 200 characters"`
	IntervalS int    `json:"interval_s,omitempty" doc:"30, 60 (default), 300, 600 or 1800"`
	Server    string `json:"server,omitempty" doc:"the connected server that asks; empty: the panel's own"`
	Project   string `json:"project,omitempty" doc:"the project the check belongs to, or empty"`
	Private   bool   `json:"allow_private,omitempty" doc:"also ask private network addresses"`
}

// check reads the settings out of in; address is the one kept when in has none.
func (in SaveIn) settings(address string) (Settings, error) {
	s := Settings{Name: in.Name, Kind: in.Kind, Address: in.Address, Word: in.Word, IntervalS: in.IntervalS, Server: in.Server, AllowPrivate: in.Private, FailAfter: 3}
	if s.Address == "" {
		s.Address = address
	}
	if s.IntervalS == 0 {
		s.IntervalS = 60
	}
	var err error
	s.StatusMin, s.StatusMax, err = parseStatus(in.Expected)
	if err != nil {
		return s, err
	}
	return s, nil
}

// Validate implements actions.Validator. Its errors never repeat the address or the word.
func (in SaveIn) Validate() error {
	if !ValidName(in.Name) {
		return errors.New("give the check a name: letters, digits, spaces, dot, dash or underscore, at most 60")
	}
	if in.Kind != probe.KindHTTP && in.Kind != probe.KindTCP {
		return errors.New("kind must be http or tcp")
	}
	if in.Address != "" {
		if _, err := probe.ParseAddress(in.Kind, in.Address); err != nil {
			return err
		}
	}
	if in.IntervalS != 0 && !slices.Contains(Intervals[:], in.IntervalS) {
		return errors.New("interval_s must be 30, 60, 300, 600 or 1800")
	}
	if len(in.Word) > probe.MaxWord || in.Kind == probe.KindTCP && (in.Word != "" || in.Expected != "") {
		return errors.New("the word is at most 200 characters; a TCP check has no word and no status")
	}
	if len(in.Server) > 63 || len(in.Project) > 63 {
		return errors.New("the server or the project name is too long")
	}
	_, _, err := parseStatus(in.Expected)
	return err
}

// UpdateIn changes a check.
type UpdateIn struct {
	Check string `json:"check" doc:"the check's name now"`
	SaveIn
}

// Validate implements actions.Validator.
func (in UpdateIn) Validate() error {
	if !ValidName(in.Check) {
		return errors.New("check is the check's name")
	}
	return in.SaveIn.Validate()
}

// CreateIn makes a check.
type CreateIn struct{ SaveIn }

// Validate implements actions.Validator.
func (in CreateIn) Validate() error {
	if in.Address == "" {
		return errors.New("give the address")
	}
	return in.SaveIn.Validate()
}

// CheckOut is one check as a caller may see it.
type CheckOut struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Project string `json:"project,omitempty"`
	// Address: all of it for an administrator's session, without the query for members,
	// scheme and host for tokens, nothing for AI clients.
	Address string `json:"address,omitempty"`
	Word    string `json:"word,omitempty"`
	// Service is "<project>/<service>" of the app whose domain the address has.
	Service       string   `json:"service,omitempty"`
	DomainRemoved bool     `json:"domain_removed,omitempty"`
	Server        string   `json:"server,omitempty" doc:"the server that asks; empty: the panel's own"`
	Expected      string   `json:"expected,omitempty"`
	IntervalS     int      `json:"interval_s"`
	Private       bool     `json:"allow_private,omitempty"`
	Paused        bool     `json:"paused"`
	State         string   `json:"state" doc:"up, down or unknown"`
	Since         string   `json:"state_since,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	ReasonText    string   `json:"reason_text,omitempty"`
	MS            *int     `json:"ms" doc:"the last good answer's time; null when unknown"`
	CertEnds      string   `json:"certificate_ends,omitempty"`
	CertDays      *int     `json:"certificate_days,omitempty"`
	Bars          string   `json:"bars" doc:"90 days, oldest first: - no data, u up, d an outage, p down in planned work, ? unknown"`
	Share90       *float64 `json:"uptime_90d" doc:"percent of answered questions that were good; null without answers"`
}

// ListOut is uptime.list.
type ListOut struct {
	Checks []CheckOut `json:"checks"`
	// Failing are the servers whose checks all fail ("" is the panel's own).
	Failing []string `json:"servers_failing"`
}

// SlotOut is one half hour.
type SlotOut struct {
	At     string `json:"at"`
	Good   int    `json:"good"`
	Failed int    `json:"failed"`
	MSAvg  *int   `json:"ms_avg"`
	MSMax  *int   `json:"ms_max"`
}

// OutageOut is one outage.
type OutageOut struct {
	Started    string `json:"started"`
	Ended      string `json:"ended,omitempty"`
	Seconds    int64  `json:"seconds"`
	ReasonText string `json:"reason_text"`
}

// GetOut is uptime.get.
type GetOut struct {
	Check   CheckOut    `json:"check"`
	Slots   []SlotOut   `json:"slots"`
	Days    []Day       `json:"days"`
	Outages []OutageOut `json:"outages"`
}

// SavedOut answers a change.
type SavedOut struct {
	Name string `json:"name"`
	// Note says what else changed.
	Note string `json:"note,omitempty"`
}

// TestOut is what one question found. Nothing is saved.
type TestOut struct {
	OK         bool   `json:"ok"`
	Reason     string `json:"reason,omitempty"`
	ReasonText string `json:"reason_text,omitempty"`
	MS         int    `json:"ms"`
	Status     int    `json:"status,omitempty"`
	CertDays   *int   `json:"certificate_days,omitempty"`
}

// Deps are what the actions need besides the checker.
type Deps struct {
	Checker *Checker
	// HostChanged is told that the host of a check's address changed (the status pages
	// stop showing its address). It returns a note for the answer.
	HostChanged func(ctx context.Context, checkID int64) (string, error)
}

const testsPerMinute = 10

// showFor is how much of an address this caller sees; ok false: none.
func showFor(a actions.Actor) (show Show, ok bool) {
	switch {
	case a.Kind() == actions.KindMCP:
		return ShowHost, false
	case a.Kind() == actions.KindUser && a.Admin():
		return ShowAll, true
	case a.Kind() == actions.KindUser:
		return ShowPath, true
	}
	return ShowHost, true
}

func stamp(t int64) string {
	if t == 0 {
		return ""
	}
	return time.Unix(t, 0).UTC().Format(time.RFC3339)
}

func (k *Checker) out(ctx context.Context, c check, a actions.Actor, days []Day) (CheckOut, error) {
	o := CheckOut{Name: c.Name, Kind: c.Kind, Project: c.project, Server: c.Server, IntervalS: c.IntervalS, Paused: c.Paused,
		State: c.State, Since: stamp(c.Since), Reason: c.Reason, ReasonText: ReasonText(c.Reason)}
	if show, ok := showFor(a); ok {
		o.Address = Display(c.Kind, c.Address, show)
		if show == ShowAll {
			o.Word, o.Private = c.Word, c.AllowPrivate
			if c.Kind == probe.KindHTTP {
				o.Expected = statusText(c.StatusMin, c.StatusMax)
			}
		}
	}
	if c.Address == "" {
		o.Reason, o.ReasonText = ReasonAddressLost, ReasonText(ReasonAddressLost)
	}
	if c.State != StateUnknown && !c.Paused && c.lastMS > 0 && c.State == StateUp {
		ms := c.lastMS
		o.MS = &ms
	}
	if c.certEnd > 0 {
		o.CertEnds = dayOf(c.certEnd)
		d := int(max(c.certEnd-k.cfg.Now().Unix(), 0) / daySecs)
		o.CertDays = &d
	}
	var linked sql.NullString
	var service sql.NullString
	err := k.cfg.DB.R.QueryRowContext(ctx, `SELECT c.linked_domain, (SELECT p.name || '/' || s.name FROM domains d JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id WHERE d.name = c.linked_domain AND d.kind = 'app') FROM uptime_checks c WHERE c.id = ?`, c.ID).Scan(&linked, &service)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return o, err
	}
	o.Service, o.DomainRemoved = service.String, linked.Valid && !service.Valid
	o.Bars, o.Share90 = bars(days)
	return o, nil
}

// visible: members see the checks that belong to a project.
func visible(c check, a actions.Actor) bool { return a.Role() == actions.RoleAdmin || c.projectID != 0 }

func userErr(err error) error {
	switch {
	case errors.Is(err, errNotFound):
		return actions.NotFound("%s", err.Error())
	case errors.Is(err, errNameTaken), errors.Is(err, errTooMany), errors.Is(err, errTooBusy):
		return actions.Conflict("%s", err.Error())
	}
	return err
}

// Register adds the uptime actions.
func Register(r *actions.Registry, d Deps) {
	k := d.Checker
	found := func(name string) (check, error) {
		c, ok := k.find(name)
		if !ok {
			return c, actions.NotFound("no check %s", name)
		}
		return c, nil
	}
	// hostOf is what the audit log says about an address: the check's name and the host.
	hostOf := func(name string) string {
		if c, ok := k.find(name); ok {
			return c.Name + " (" + c.host() + ")"
		}
		return name
	}
	serverOK := func(ctx context.Context, name string) error {
		if name == "" {
			return nil
		}
		var one int
		err := k.cfg.DB.R.QueryRowContext(ctx, `SELECT 1 FROM servers WHERE name = ? AND state = 'enrolled'`, name).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no connected server %s", name)
		}
		return err
	}

	actions.Register(r, actions.Def[ListIn, ListOut]{
		Name: "uptime.list", Summary: "Uptime checks with their state (up, down or unknown) and 90 days of history.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, call actions.Call, _ ListIn) (ListOut, error) {
			out := ListOut{Checks: []CheckOut{}, Failing: []string{}}
			h, err := k.history(ctx, 0)
			if err != nil {
				return out, err
			}
			for _, c := range k.all() {
				if !visible(c, call.Actor) {
					continue
				}
				o, err := k.out(ctx, c, call.Actor, h[c.ID])
				if err != nil {
					return out, err
				}
				out.Checks = append(out.Checks, o)
			}
			if call.Actor.Admin() {
				k.mu.Lock()
				for s := range k.down {
					out.Failing = append(out.Failing, s)
				}
				k.mu.Unlock()
				slices.Sort(out.Failing)
			}
			return out, nil
		},
	})

	actions.Register(r, actions.Def[NameIn, GetOut]{
		Name: "uptime.get", Summary: "One uptime check with a day of answer times, 90 days and its outages.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, call actions.Call, in NameIn) (GetOut, error) {
			var out GetOut
			c, err := found(in.Name)
			if err != nil || !visible(c, call.Actor) {
				return out, actions.NotFound("no check %s", in.Name)
			}
			h, err := k.history(ctx, c.ID)
			if err != nil {
				return out, err
			}
			out.Days = h[c.ID]
			if out.Check, err = k.out(ctx, c, call.Actor, out.Days); err != nil {
				return out, err
			}
			if out.Slots, err = k.slots(ctx, c.ID); err != nil {
				return out, err
			}
			out.Outages, err = k.outageList(ctx, c.ID)
			return out, err
		},
	})

	save := func(ctx context.Context, id int64, old check, in SaveIn) (SavedOut, error) {
		s, err := in.settings(old.Address)
		if err != nil {
			return SavedOut{}, actions.InvalidInput("%s", err.Error())
		}
		s.Paused = old.Paused
		if id != 0 {
			s.FailAfter = old.FailAfter
		}
		// A kept address must suit a changed kind.
		if _, err := probe.ParseAddress(s.Kind, s.Address); err != nil {
			return SavedOut{}, actions.InvalidInput("%s", err.Error())
		}
		if err := serverOK(ctx, s.Server); err != nil {
			return SavedOut{}, err
		}
		newID, err := k.save(ctx, id, s, in.Project)
		if err != nil {
			return SavedOut{}, userErr(err)
		}
		out := SavedOut{Name: s.Name}
		if id != 0 && d.HostChanged != nil && Display(old.Kind, old.Address, ShowHost) != Display(s.Kind, s.Address, ShowHost) {
			if out.Note, err = d.HostChanged(ctx, newID); err != nil {
				return out, err
			}
		}
		return out, nil
	}

	actions.Register(r, actions.Def[CreateIn, SavedOut]{
		Name: "uptime.create", Summary: "Add an uptime check.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in CreateIn) string { return in.Name },
		AuditTarget: func(in CreateIn) string {
			return in.Name + " (" + Display(in.Kind, in.Address, ShowHost) + ")"
		},
		Execute: func(ctx context.Context, _ actions.Call, in CreateIn) (SavedOut, error) {
			return save(ctx, 0, check{}, in.SaveIn)
		},
	})

	actions.Register(r, actions.Def[UpdateIn, SavedOut]{
		Name: "uptime.update", Summary: "Change an uptime check.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in UpdateIn) string { return in.Check },
		AuditTarget: func(in UpdateIn) string {
			if in.Address == "" {
				return hostOf(in.Check)
			}
			return in.Check + " (" + Display(in.Kind, in.Address, ShowHost) + ")"
		},
		Execute: func(ctx context.Context, _ actions.Call, in UpdateIn) (SavedOut, error) {
			old, err := found(in.Check)
			if err != nil {
				return SavedOut{}, err
			}
			return save(ctx, old.ID, old, in.SaveIn)
		},
	})

	pause := func(name, summary string, paused bool) {
		actions.Register(r, actions.Def[NameIn, SavedOut]{
			Name: name, Summary: summary, Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
			Target:      func(in NameIn) string { return in.Name },
			AuditTarget: func(in NameIn) string { return hostOf(in.Name) },
			Execute: func(ctx context.Context, _ actions.Call, in NameIn) (SavedOut, error) {
				c, err := found(in.Name)
				if err != nil {
					return SavedOut{}, err
				}
				if c.Address == "" {
					return SavedOut{}, actions.Conflict("%s", ReasonText(ReasonAddressLost))
				}
				s := c.Settings
				s.Paused = paused
				if _, err := k.save(ctx, c.ID, s, c.project); err != nil {
					return SavedOut{}, userErr(err)
				}
				return SavedOut{Name: c.Name}, nil
			},
		})
	}
	pause("uptime.pause", "Stop asking a check for a while. No alert is sent.", true)
	pause("uptime.resume", "Ask a paused check again.", false)

	actions.Register(r, actions.Def[NameIn, SavedOut]{
		Name: "uptime.remove", Summary: "Remove an uptime check and its history.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:      func(in NameIn) string { return in.Name },
		AuditTarget: func(in NameIn) string { return hostOf(in.Name) },
		Execute: func(ctx context.Context, _ actions.Call, in NameIn) (SavedOut, error) {
			c, err := found(in.Name)
			if err != nil {
				return SavedOut{}, err
			}
			return SavedOut{Name: c.Name}, k.remove(ctx, c.ID)
		},
	})

	var testMu sync.Mutex
	var tests []time.Time
	actions.Register(r, actions.Def[CreateIn, TestOut]{
		Name: "uptime.test", Summary: "Ask an address once, without saving anything. At most 10 a minute.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in CreateIn) string { return in.Name },
		AuditTarget: func(in CreateIn) string {
			return in.Name + " (" + Display(in.Kind, in.Address, ShowHost) + ")"
		},
		Execute: func(ctx context.Context, _ actions.Call, in CreateIn) (TestOut, error) {
			s, err := in.settings("")
			if err != nil {
				return TestOut{}, actions.InvalidInput("%s", err.Error())
			}
			if err := serverOK(ctx, s.Server); err != nil {
				return TestOut{}, err
			}
			now := k.cfg.Now()
			testMu.Lock()
			tests = slices.DeleteFunc(tests, func(t time.Time) bool { return now.Sub(t) >= time.Minute })
			full := len(tests) >= testsPerMinute
			if !full {
				tests = append(tests, now)
			}
			testMu.Unlock()
			if full {
				return TestOut{}, actions.RateLimited("at most %d tests a minute: try again shortly", testsPerMinute)
			}
			c := check{Settings: s, ID: 1}
			res, why := k.cfg.Probe(ctx, s.Server, []probe.Request{c.request()})
			if why != "" || len(res) != 1 {
				if why == "" {
					why = ReasonNoAnswer
				}
				return TestOut{Reason: why, ReasonText: ReasonText(why)}, nil
			}
			x := res[0]
			return TestOut{OK: x.OK, Reason: x.Reason, ReasonText: ReasonText(x.Reason), MS: x.MS, Status: x.Status, CertDays: x.CertDays}, nil
		},
	})
}

func (k *Checker) slots(ctx context.Context, id int64) ([]SlotOut, error) {
	now := k.cfg.Now().Unix()
	first := now - now%slotSecs - 47*slotSecs
	sums := make([]sum, 48)
	k.flushMu.Lock()
	defer k.flushMu.Unlock()
	rows, err := k.cfg.DB.R.QueryContext(ctx, `SELECT slot, good, failed, ms_sum, ms_max FROM uptime_slots WHERE check_id = ? AND slot >= ?`, id, first)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		var s sum
		if err := rows.Scan(&at, &s.Good, &s.Failed, &s.MSSum, &s.MSMax); err != nil {
			return nil, err
		}
		if i := (at - first) / slotSecs; i >= 0 && i < 48 {
			sums[i].add(s)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	k.mu.Lock()
	if c := k.checks[id]; c != nil {
		for at, s := range c.slots {
			if i := (at - first) / slotSecs; i >= 0 && i < 48 {
				sums[i].add(*s)
			}
		}
	}
	k.mu.Unlock()
	out := make([]SlotOut, 48)
	for i, s := range sums {
		out[i] = SlotOut{At: stamp(first + int64(i)*slotSecs), Good: s.Good, Failed: s.Failed}
		if s.Good > 0 {
			avg, top := s.MSSum/s.Good, s.MSMax
			out[i].MSAvg, out[i].MSMax = &avg, &top
		}
	}
	return out, nil
}

// outageList is the outages, newest first, at most 50.
func (k *Checker) outageList(ctx context.Context, id int64) ([]OutageOut, error) {
	rows, err := k.cfg.DB.R.QueryContext(ctx, `SELECT started, ended, reason FROM uptime_outages WHERE check_id = ? ORDER BY started DESC, id DESC LIMIT 50`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OutageOut{}
	now := k.cfg.Now().Unix()
	for rows.Next() {
		var start int64
		var end sql.NullInt64
		var reason string
		if err := rows.Scan(&start, &end, &reason); err != nil {
			return nil, err
		}
		o := OutageOut{Started: stamp(start), Seconds: max(now-start, 0), ReasonText: ReasonText(reason)}
		if end.Valid {
			o.Ended, o.Seconds = stamp(end.Int64), max(end.Int64-start, 0)
		}
		out = append(out, o)
	}
	return out, rows.Err()
}
