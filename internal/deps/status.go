package deps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The states of an app. Only StateOK may ever say "no known problems".
const (
	StateUnavailable = "unavailable" // it cannot be checked
	StateOff         = "off"
	StateWaiting     = "waiting"
	StateChecking    = "checking"
	StateUnchecked   = "unchecked"
	StateOutdated    = "outdated" // results of an older deploy
	StateUnknown     = "unknown"  // the answer is old
	StateIncomplete  = "incomplete"
	StateOK          = "ok"
)

// Counts are the problems found. Used is absent when it is not known.
type Counts struct {
	Total        int  `json:"total"`
	Harmful      int  `json:"harmful"`
	Used         *int `json:"used,omitempty"`
	CriticalHigh int  `json:"critical_high"`
}

// AppStatus is one app.
type AppStatus struct {
	Service      string `json:"service"`
	On           bool   `json:"on"`
	State        string `json:"state" enum:"unavailable,off,waiting,checking,unchecked,outdated,unknown,incomplete,ok"`
	Reason       string `json:"reason,omitempty"`
	Deploy       int    `json:"deploy,omitempty" doc:"the deploy that runs"`
	ResultDeploy int    `json:"result_deploy,omitempty" doc:"the deploy the findings are for"`
	File         string `json:"file,omitempty"`
	WholeRepo    bool   `json:"whole_repo,omitempty" doc:"the file is at the root and covers the whole repository"`
	Packages     int    `json:"packages,omitempty"`
	LeftOut      int    `json:"left_out" doc:"packages that were not checked"`
	AskedAt      string `json:"asked_at,omitempty"`
	// NeverSend are the beginnings of names that are never sent. They name private
	// packages, so only a signed-in administrator is told them.
	NeverSend []string `json:"never_send,omitempty"`
	never     []string
	Counts    *Counts `json:"counts,omitempty" doc:"only when there are results"`
}

// Finding is one known problem of one package.
type Finding struct {
	ID        string   `json:"id"`
	CVE       string   `json:"cve,omitempty"`
	Ecosystem string   `json:"ecosystem"`
	Package   string   `json:"package"`
	Version   string   `json:"version"`
	Dev       bool     `json:"dev,omitempty" doc:"used only for development"`
	Summary   string   `json:"summary,omitempty" doc:"OSV's text: untrusted"`
	Severity  string   `json:"severity,omitempty" doc:"critical, high, medium or low; absent: not rated"`
	Fixed     []string `json:"fixed,omitempty"`
	Harmful   bool     `json:"harmful,omitempty" doc:"the package is known to be harmful"`
	Used      *bool    `json:"used,omitempty" doc:"on CISA's list of problems used in attacks; absent: not known"`
	Link      string   `json:"link"`
}

var severityOrder = map[string]int{"critical": 0, "high": 1, "medium": 2, "": 3, "low": 4}

// findings are the stored problems of a service, worst first, each once.
func (d *Deps) findings(ctx context.Context, service int64) ([]Finding, error) {
	var used map[string]string
	known := false
	if d.Used != nil {
		used, known = d.Used(ctx)
	}
	rows, err := d.DB.R.QueryContext(ctx, `SELECT f.osv_id, f.ecosystem, f.package, f.version, f.dev, COALESCE(r.cve, ''), COALESCE(r.summary, ''), COALESCE(r.severity, ''), COALESCE(r.fixed, '{}')
		FROM dependency_findings f LEFT JOIN osv_records r ON r.osv_id = f.osv_id
		WHERE f.service_id = ? AND COALESCE(r.withdrawn, 0) = 0 ORDER BY f.osv_id`, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Finding
	at := map[string]int{}
	for rows.Next() {
		var f Finding
		var fixed string
		if err := rows.Scan(&f.ID, &f.Ecosystem, &f.Package, &f.Version, &f.Dev, &f.CVE, &f.Summary, &f.Severity, &fixed); err != nil {
			return nil, err
		}
		var by map[string][]string
		if err := json.Unmarshal([]byte(fixed), &by); err != nil {
			return nil, err
		}
		f.Fixed = by[f.Ecosystem+" "+f.Package]
		f.Harmful = strings.HasPrefix(f.ID, "MAL-")
		f.Link = "https://osv.dev/vulnerability/" + f.ID
		if known {
			_, u := used[f.CVE]
			f.Used = &u
		}
		// The same problem under two ids is shown once.
		if f.CVE != "" {
			k := f.CVE + " " + f.Ecosystem + " " + f.Package + " " + f.Version
			if i, ok := at[k]; ok {
				if out[i].Severity == "" {
					out[i].Severity = f.Severity
				}
				if len(out[i].Fixed) == 0 {
					out[i].Fixed = f.Fixed
				}
				continue
			}
			at[k] = len(out)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	yes := func(b bool) int {
		if b {
			return 0
		}
		return 1
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return cmp.Or(yes(a.Harmful)-yes(b.Harmful), yes(a.Used != nil && *a.Used)-yes(b.Used != nil && *b.Used),
			severityOrder[a.Severity]-severityOrder[b.Severity], strings.Compare(a.Package, b.Package), strings.Compare(a.ID, b.ID)) < 0
	})
	return out, nil
}

func (d *Deps) count(ctx context.Context, l []Finding) *Counts {
	c := &Counts{Total: len(l)}
	if d.Used != nil {
		if _, known := d.Used(ctx); known {
			c.Used = new(int)
		}
	}
	for _, f := range l {
		if f.Harmful {
			c.Harmful++
		}
		if c.Used != nil && f.Used != nil && *f.Used {
			*c.Used++
		}
		if f.Severity == "critical" || f.Severity == "high" {
			c.CriticalHigh++
		}
	}
	return c
}

func problemWords(problem, dir string) string {
	switch problem {
	case "nocommit":
		return "ServerDock does not know which commit runs. Build from a branch."
	case "elsewhere":
		return "This app is built on another server, which is not checked yet."
	case "git":
		return "The repository could not be read, or its server did not answer."
	case "disk":
		return "The working files could not be written. Is the disk full?"
	case "osv":
		return "OSV.dev could not be reached."
	case "nofile":
		where := "the root of the repository"
		if dir != "" && dir != "." {
			where = dir + " or at the root"
		}
		return "No lock file in " + where + ". Commit one to use this."
	}
	return problem
}

// status says what is known of one app, and never more.
func (d *Deps) status(ctx context.Context, a app) (AppStatus, []Finding, error) {
	s := AppStatus{Service: a.ref(), Deploy: a.deploy, State: StateOff}
	r, on, err := d.load(ctx, a.id)
	if err != nil {
		return s, nil, err
	}
	s.On = on
	s.never = strings.Fields(r.never)
	switch {
	case a.repo == "" && on && a.commit != "":
		s.State, s.Reason = StateUnavailable, "The Git source of this app was removed, but the version built from it still runs. It is not checked any more; its alert stays until you deploy."
		return s, nil, nil
	case a.repo == "":
		s.State, s.Reason = StateUnavailable, "This app is not built from a Git repository, so its lock file cannot be read."
		return s, nil, nil
	case !on:
		return s, nil, nil
	case r.waiting != "":
		s.State, s.Reason = StateWaiting, "ServerDock was restored from a backup. An administrator has to switch the check on again."
		return s, nil, nil
	case r.repo != a.repo:
		s.State, s.Reason = StateWaiting, "The app's repository changed. An administrator has to switch the check on again."
		return s, nil, nil
	}
	running, err := jobs.NewStore(d.DB, d.now).Active(ctx, jobs.DepsLockKey(a.id))
	if err != nil {
		return s, nil, err
	}
	words := problemWords(r.problem, a.dir)
	if r.resultDeploy == 0 {
		switch {
		case running:
			s.State = StateChecking
		default:
			s.State, s.Reason = StateUnchecked, cmp.Or(words, "Not checked yet.")
		}
		return s, nil, nil
	}
	list, err := d.findings(ctx, a.id)
	if err != nil {
		return s, nil, err
	}
	s.ResultDeploy, s.File, s.WholeRepo, s.Packages, s.LeftOut, s.AskedAt = r.resultDeploy, r.resultFile, r.resultWhole, r.resultCount, r.resultLeftOut, r.askedAt
	s.Counts = d.count(ctx, list)
	current := a.commit != "" && a.commit == r.resultCommit && a.dir == r.resultFolder
	asked, _ := time.Parse(time.RFC3339Nano, r.askedAt)
	// A time well ahead was stamped by a clock that was wrong.
	old := r.askedAt != "" && (d.now().Sub(asked) > stale || asked.Sub(d.now()) > 24*time.Hour)
	switch {
	case !current && running:
		s.State = StateOutdated
		s.Reason = "These results are for deploy " + strconv.Itoa(r.resultDeploy) + ". Deploy " + strconv.Itoa(a.deploy) + " is being checked."
	case !current && a.commit == "":
		s.State, s.Reason = StateOutdated, problemWords("nocommit", "")
	case !current:
		s.State = StateOutdated
		s.Reason = strings.TrimSpace("Deploy " + strconv.Itoa(a.deploy) + " is not checked yet. " + words)
	case old:
		s.State = StateUnknown
		s.Reason = strings.TrimSpace("Last asked " + strconv.Itoa(int(d.now().Sub(asked)/(24*time.Hour))) + " days ago. " + words)
	case r.resultCount == 0 && r.resultLeftOut > 0:
		s.State, s.Reason = StateIncomplete, "None of the "+strconv.Itoa(r.resultLeftOut)+" packages could be checked."
	case r.resultCount == 0:
		s.State, s.Reason = StateIncomplete, "The lock file names no packages, so nothing was checked."
	case r.resultIncomplete != "":
		s.State, s.Reason = StateIncomplete, "Incomplete: "+r.resultIncomplete+"."
	case r.partial || r.askedAt == "":
		s.State, s.Reason = StateIncomplete, strings.TrimSpace("Incomplete: not every package was answered. "+words)
	default:
		s.State, s.Reason = StateOK, words
	}
	return s, list, nil
}

// Status is every app, or one.
func (d *Deps) Status(ctx context.Context, project, name string) ([]AppStatus, error) {
	var l []app
	var err error
	if name != "" {
		l, err = d.apps(ctx, ` AND p.name = ? AND s.name = ?`, project, name)
	} else {
		l, err = d.apps(ctx, ``)
	}
	if err != nil {
		return nil, err
	}
	if name != "" && len(l) == 0 {
		return nil, errNoApp
	}
	// The list of problems used in attacks is read once for all apps.
	once := *d
	if d.Used != nil {
		var used map[string]string
		var known, got bool
		once.Used = func(ctx context.Context) (map[string]string, bool) {
			if !got {
				used, known = d.Used(ctx)
				got = true
			}
			return used, known
		}
	}
	out := make([]AppStatus, 0, len(l))
	for _, a := range l {
		s, _, err := once.status(ctx, a)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

// alert keeps one episode for the app: loud for harmful packages, for problems used in
// attacks, and for critical or high ones with a fix. Development-only packages count only
// when harmful. Without a current answer the episode stays as it is.
func (d *Deps) alert(ctx context.Context, a app) {
	if d.Episodes == nil {
		return
	}
	s, list, err := d.status(ctx, a)
	if err != nil {
		d.log().Warn("dependencies: the alert could not be computed", "service", a.ref(), "err", err.Error())
		return
	}
	var n int
	var names []string
	for _, f := range list {
		urgent := (f.Severity == "critical" || f.Severity == "high") && len(f.Fixed) > 0
		if !f.Harmful && (f.Dev || !urgent && (f.Used == nil || !*f.Used)) {
			continue
		}
		n++
		if len(names) < 3 && !slices.Contains(names, f.Package) {
			names = append(names, f.Package)
		}
	}
	// "No problem" closes only on a complete, current answer.
	if n == 0 && s.State != StateOK && s.State != StateOff {
		return
	}
	if n > 0 && s.State != StateOK && s.State != StateIncomplete {
		return
	}
	d.Episodes.Observe(ctx, SourceAlert, strconv.FormatInt(a.id, 10),
		"Dependencies of "+a.ref()+": "+strconv.Itoa(n)+" serious known problems ("+strings.Join(names, ", ")+")", n > 0)
}

func (d *Deps) closeAlert(ctx context.Context, key string) {
	if d.Episodes != nil {
		d.Episodes.Observe(ctx, SourceAlert, key, "Dependencies: checked no more", false)
	}
}

// closeGone closes the episodes of apps that are not checked any more: switched off, gone,
// or running something that was not built from Git. Removing the Git source changes nothing
// by itself: what was built from it runs until the next deploy.
func (d *Deps) closeGone(ctx context.Context) {
	if d.Episodes == nil {
		return
	}
	for _, e := range d.Episodes.Open() {
		if e.Source != SourceAlert {
			continue
		}
		id, err := strconv.ParseInt(e.Key, 10, 64)
		if err != nil {
			continue
		}
		_, on, err := d.load(ctx, id)
		if err == nil && on {
			var a app
			if a, err = d.app(ctx, ` AND s.id = ?`, id); err == nil {
				on = a.repo != "" || a.commit != ""
			} else if errors.Is(err, errNoApp) {
				on, err = false, nil
			}
		}
		if err == nil && !on {
			d.closeAlert(ctx, e.Key)
		} else if err != nil && !errors.Is(err, context.Canceled) {
			d.log().Warn("dependencies: an alert could not be looked at", "err", err.Error())
		}
	}
}
