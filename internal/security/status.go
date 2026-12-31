package security

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/debver"
	"github.com/Docker-Hunterpedia/serverdock/internal/eol"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// The ages after which nothing is "known good" any more (plan 0059 D6).
const (
	maxFetchAge   = 3 * 24 * time.Hour
	maxContentAge = 7 * 24 * time.Hour
	maxCISAAge    = 30 * 24 * time.Hour
	maxUpdatesAge = 24 * time.Hour
)

// The states of the vulnerability check.
const (
	StateOff         = "off"
	StateUnsupported = "unsupported"
	StateUnknown     = "unknown"
	StateOK          = "ok"
)

// What can be done about a finding.
const (
	ActUpdate  = "update_waiting"
	ActRestart = "restart"
	ActPro     = "pro"
	ActNotYet  = "not_waiting"
	ActNoFix   = "no_fix"
	ActUnknown = "unknown"
)

// Source is one downloaded list.
type Source struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Licence  string `json:"licence"`
	LastGood string `json:"last_good,omitempty"`
	Date     string `json:"content_date,omitempty"`
	Error    string `json:"error,omitempty"`
}

// Counts are the findings by kind; a finding is one problem in one source package.
type Counts struct {
	Total    int  `json:"total"`
	Critical int  `json:"critical"`
	High     int  `json:"high"`
	Medium   int  `json:"medium"`
	Low      int  `json:"low"`
	Unrated  int  `json:"unrated"`
	Used     *int `json:"used,omitempty"` // absent: not known
	Fixable  *int `json:"fixable,omitempty"`
}

// Vuln is the state of the vulnerability check.
type Vuln struct {
	State  string `json:"state" enum:"off,unsupported,unknown,ok"`
	Reason string `json:"reason,omitempty"`
	// SourceErrors are the lists that could not be renewed, one sentence each, when the
	// reason does not say it already.
	SourceErrors []string `json:"source_errors,omitempty"`
	System       string   `json:"system"`
	// ReadAt and ListDate belong to the findings shown, also old ones.
	ReadAt   string `json:"read_at,omitempty"`
	ListDate string `json:"list_date,omitempty"`
	Old      bool   `json:"old,omitempty"` // findings are shown, and are not current
	Repair   bool   `json:"repair,omitempty"`
	Checking bool   `json:"checking,omitempty"`
	Packages int    `json:"packages,omitempty"`
	// Counts is absent when there is nothing to count from. With State "unknown" it
	// counts old findings.
	Counts          *Counts  `json:"counts,omitempty"`
	UsedKnown       bool     `json:"used_known"`
	UpdatesKnown    bool     `json:"updates_known"`
	Pending         int      `json:"pending,omitempty"` // waiting updates
	NotChecked      []string `json:"not_checked,omitempty"`
	NotCheckedCount int      `json:"not_checked_count,omitempty"`
	OtherUnknown    bool     `json:"other_unknown,omitempty"`
}

// Status is security.status.
type Status struct {
	On         bool     `json:"on"`
	Vulns      Vuln     `json:"vulnerabilities"`
	Sources    []Source `json:"sources"`
	Support    []Thing  `json:"end_of_support"`
	DatesFrom  string   `json:"dates_from"`
	DatesOld   bool     `json:"dates_old,omitempty"`
	DatesError string   `json:"dates_error,omitempty"`
}

// Item is one finding with what can be done.
type Item struct {
	vuln.Finding
	Action string `json:"action"`
}

// List is security.vulnerabilities.
type List struct {
	Vulns Vuln   `json:"vulnerabilities"`
	Items []Item `json:"items"`
	// More counts the findings that are not in items.
	More int `json:"more,omitempty"`
}

const defaultList = 500

// view is the state together with the findings behind it.
type view struct {
	Vuln
	items []Item
	more  int
}

// pending are the waiting updates, known only from a check of the last day that was not
// cut short.
func (d *Deps) pending() (map[string]string, bool) {
	if d.Updates == nil {
		return nil, false
	}
	u, err := d.Updates()
	if err != nil || u == nil || u.LastCheck == nil || u.LastCheck.More > 0 || d.now().Sub(u.LastCheck.At) > maxUpdatesAge {
		return nil, false
	}
	m := make(map[string]string, len(u.LastCheck.Packages))
	for _, p := range u.LastCheck.Packages {
		m[p.Name] = p.To
	}
	return m, true
}

// action says what can be done about a finding.
func action(f vuln.Finding, pending map[string]string, known bool) string {
	switch {
	case f.Fixed == "":
		return ActNoFix
	case f.Restart:
		return ActRestart
	case known && waiting(f, pending):
		return ActUpdate
	case f.Pro:
		return ActPro
	case !known:
		return ActUnknown
	}
	return ActNotYet
}

// waiting: a waiting update is at or above the fixed version. A new kernel is a package of
// a new name, so for the kernel any waiting image of the running flavour counts.
func waiting(f vuln.Finding, pending map[string]string) bool {
	if f.Kernel {
		image := regexp.MustCompile(`^linux-image-([0-9.]+-[0-9]+-)?` + regexp.QuoteMeta(f.Flavour) + `$`)
		for name, to := range pending {
			if image.MatchString(name) && !debver.Less(to, f.Fixed) {
				return true
			}
		}
	}
	for _, b := range f.Binaries {
		if to, ok := pending[b]; ok && !debver.Less(to, f.Fixed) {
			return true
		}
	}
	return false
}

func older(at string, now time.Time, max time.Duration) bool {
	t := unstamp(at)
	// A time well ahead was stamped by a clock that was wrong: it says nothing.
	return t.IsZero() || now.Sub(t) > max || t.Sub(now) > 24*time.Hour
}

func day(at string) string {
	if t := unstamp(at); !t.IsZero() {
		return t.Format("2 January 2006")
	}
	return "an unknown date"
}

func (d *Deps) view(ctx context.Context) (view, error) {
	sys := d.system()
	v := view{Vuln: Vuln{State: StateOff, System: sys.name}}
	if !d.On(ctx) {
		return v, nil
	}
	v.State = StateUnknown
	if !sys.supported {
		v.State, v.Reason = StateUnsupported, "There is no list for "+sys.name+"."
		return v, nil
	}
	if d.Jobs != nil {
		var err error
		if v.Checking, err = d.Jobs.Active(ctx, jobs.SecurityLockKey); err != nil {
			return v, err
		}
	}
	list, err := d.source(ctx, sourceList)
	if err != nil {
		return v, err
	}
	cisa, err := d.source(ctx, sourceCISA)
	if err != nil {
		return v, err
	}
	now := d.now()
	protected := d.unitProtects()
	v.Repair = !protected
	r, have := d.result()
	if have && r.Release != sys.release {
		have = false
	}
	readError := d.meta(ctx, metaReadError)
	switch {
	case !protected:
		v.Reason = "Not checked: " + ErrOldUnit.Error() + "."
	case readError == errMemory.Error() || readError == ErrLowMemory.Error():
		v.Reason = "Not checked: too little free memory."
	case readError != "":
		v.Reason = "The list could not be read: " + readError + "."
	case list.lastGood.IsZero() && list.err != "":
		v.Reason = "The list was not downloaded: " + list.err + "."
	case !have:
		v.Reason = "Not checked yet."
	case older(stamp(list.lastGood), now, maxFetchAge):
		v.Reason = "The last list was read on " + day(stamp(list.lastGood)) + "."
		if list.err != "" {
			v.Reason += " Since then: " + list.err + "."
		}
	case older(list.contentDate, now, maxContentAge):
		v.Reason = "The publisher's list is from " + day(list.contentDate) + "."
	case r.ListDate != list.contentDate:
		v.Reason = "The newest list has not been read yet."
	case r.Packages != d.packagesHash():
		v.Reason = "The installed packages changed since the last check."
	default:
		v.State = StateOK
		if list.err != "" {
			v.Reason = "The last download failed: " + list.err + "."
		}
	}
	eolRow, err := d.source(ctx, sourceEOL)
	if err != nil {
		return v, err
	}
	for _, s := range []struct {
		what string
		row  source
	}{{"The distribution's security list", list}, {"CISA's list of problems used in attacks", cisa}, {"The end of support dates", eolRow}} {
		if s.row.err == "" || strings.Contains(v.Reason, s.row.err) && s.row.name == sourceList {
			continue
		}
		line := s.what + " could not be renewed: " + s.row.err + "."
		if s.row.contentDate != "" {
			line += " The one in use is from " + day(s.row.contentDate) + "."
		}
		v.SourceErrors = append(v.SourceErrors, line)
	}
	if !have {
		return v, nil
	}
	a := r.Answer
	v.Old = v.State != StateOK
	v.ReadAt, v.ListDate, v.Packages = stamp(r.ReadAt), r.ListDate, a.Packages
	v.NotChecked, v.NotCheckedCount, v.OtherUnknown = a.NotChecked, a.NotCheckedCount, a.OtherUnknown
	v.UsedKnown = a.CISARead && r.CISADate != "" && !older(cisa.contentDate, now, maxCISAAge)
	pending, known := d.pending()
	v.UpdatesKnown, v.Pending = known, len(pending)
	c := &Counts{Total: len(a.Findings) + a.More}
	used, fixable := 0, 0
	v.more = a.More
	v.items = make([]Item, 0, len(a.Findings))
	for _, f := range a.Findings {
		it := Item{Finding: f, Action: action(f, pending, known)}
		switch f.Priority {
		case "critical":
			c.Critical++
		case "high":
			c.High++
		case "medium":
			c.Medium++
		case "low", "negligible":
			c.Low++
		default:
			c.Unrated++
		}
		if f.Used {
			used++
		}
		if it.Action == ActUpdate {
			fixable++
		}
		v.items = append(v.items, it)
	}
	if v.UsedKnown {
		c.Used = &used
	}
	if known {
		c.Fixable = &fixable
	}
	v.Counts = c
	return v, nil
}

// Status is security.status.
func (d *Deps) Status(ctx context.Context) (Status, error) {
	out := Status{On: d.On(ctx), Sources: []Source{}}
	v, err := d.view(ctx)
	if err != nil {
		return out, err
	}
	out.Vulns = v.Vuln
	sys := d.system()
	if out.On && sys.supported {
		list := Source{Name: "Ubuntu security (CVE file)", URL: "https://ubuntu.com/security/cves", Licence: "CC BY-SA 4.0"}
		if sys.distro == "debian" {
			list = Source{Name: "Debian security tracker", URL: "https://security-tracker.debian.org", Licence: "See the tracker"}
		}
		for _, s := range []struct {
			name string
			src  Source
		}{{sourceList, list},
			{sourceCISA, Source{Name: "CISA known exploited vulnerabilities", URL: "https://www.cisa.gov/known-exploited-vulnerabilities-catalog", Licence: "CC0"}},
			{sourceEOL, Source{Name: "endoflife.date", URL: "https://endoflife.date", Licence: "MIT"}}} {
			row, err := d.source(ctx, s.name)
			if err != nil {
				return out, err
			}
			s.src.LastGood, s.src.Date, s.src.Error = stamp(row.lastGood), row.contentDate, row.err
			out.Sources = append(out.Sources, s.src)
			if s.name == sourceEOL {
				out.DatesError = row.err
			}
		}
	}
	dates := d.dates()
	out.DatesFrom, out.DatesOld = dates.Date, dates.Old(d.now())
	out.Support, err = d.things(ctx, dates)
	return out, err
}

// List is security.vulnerabilities.
func (d *Deps) List(ctx context.Context, limit int) (List, error) {
	if limit == 0 {
		limit = defaultList
	}
	v, err := d.view(ctx)
	if err != nil {
		return List{}, err
	}
	out := List{Vulns: v.Vuln, Items: v.items, More: v.more}
	if len(out.Items) > limit {
		out.More += len(out.Items) - limit
		out.Items = out.Items[:limit]
	}
	if out.Items == nil {
		out.Items = []Item{}
	}
	return out, nil
}

// dates is the downloaded copy when it is newer than the one in the program.
func (d *Deps) dates() eol.Dates {
	built := eol.BuiltIn()
	b, err := os.ReadFile(d.path(fileDates))
	if err != nil || len(b) > 1<<20 {
		return built
	}
	var got eol.Dates
	if json.Unmarshal(b, &got) != nil || got.Date < built.Date {
		return built
	}
	return got
}

// UsedInAttacks is CISA's list as the daily check last read it, by CVE id. known false: the
// check is off or has no list, so nothing may be said about it.
func (d *Deps) UsedInAttacks(ctx context.Context) (list map[string]string, known bool) {
	if d == nil || !d.On(ctx) {
		return nil, false
	}
	row, err := d.source(ctx, sourceCISA)
	if err != nil || older(row.contentDate, d.now(), maxCISAAge) {
		return nil, false
	}
	b, err := os.ReadFile(d.path(fileCISA))
	if err != nil {
		return nil, false
	}
	var k vuln.Known
	if json.Unmarshal(b, &k) != nil || len(k.Known) == 0 {
		return nil, false
	}
	return k.Known, true
}
