// Package statuspage is the status pages of plan 0063: what a person set up, the one HTML file
// ServerDock writes for each published page, and the actions on them. The proxy serves the file
// (proxyspec.SiteRef with a Page); no visitor reaches the API or the database.
package statuspage

import (
	"bytes"
	"cmp"
	"fmt"
	"html/template"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
	"github.com/Docker-Hunterpedia/serverdock/internal/uptime"
)

// Page is one status page as a person set it up.
type Page struct {
	ID        int64
	Title     string
	Intro     string
	Zone      string
	Published bool
	Indexable bool
	Items     []Item
}

// Item is one check on a page, under the name visitors read.
type Item struct {
	CheckID     int64
	Group       string
	Name        string
	ShowAddress bool
}

// The stages of an incident, in their order.
var Stages = []string{"investigating", "identified", "monitoring", "resolved"}

var stageText = map[string]string{"investigating": "Investigating", "identified": "Found the cause", "monitoring": "Watching the fix", "resolved": "Resolved"}

// Incident is what a person wrote about an outage. Updates are oldest first.
type Incident struct {
	ID      int64
	Title   string
	Checks  []int64
	Updates []Update
}

// Update is one message of an incident.
type Update struct {
	Stage string
	Body  string
	At    time.Time
}

// Maintenance is planned work.
type Maintenance struct {
	ID         int64
	Title      string
	Start, End time.Time
	Checks     []int64
}

// data is all a page is made of.
type data struct {
	page        Page
	checks      map[int64]uptime.Public
	incidents   []Incident
	maintenance []Maintenance
	now         time.Time
}

const (
	announce    = 7 * 24 * time.Hour  // planned work is shown this long before
	resolvedFor = 14 * 24 * time.Hour // a resolved incident stays this long
	maxOutages  = 30
)

type view struct {
	Title, Intro, Summary, SummaryClass string
	Style                               template.CSS
	NoIndex                             bool
	Updated, Zone                       string
	Maintenance                         []viewWork
	Incidents                           []viewIncident
	Groups                              []viewGroup
	Outages                             []string
}

type viewWork struct{ Title, When, Names string }

type viewIncident struct {
	Title, Names string
	Updates      []viewUpdate
}

type viewUpdate struct{ Stage, When, Body string }

type viewGroup struct {
	Name  string
	Items []viewItem
}

type viewItem struct {
	Name, Address, State, Class, Share, BarsText string
	Bars                                         []viewBar
}

type viewBar struct {
	X     int
	Class string
}

var barClass = map[byte]string{uptime.BarUp: "up", uptime.BarDown: "down", uptime.BarPlanned: "odd", uptime.BarNone: "none", uptime.BarUnknown: "none"}

var pageHTML = template.Must(template.New("status").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta http-equiv="refresh" content="60">
{{if .NoIndex}}<meta name="robots" content="noindex">
{{end}}<title>{{.Title}}</title>
<style>{{.Style}}</style>
</head>
<body>
<main>
<h1>{{.Title}}</h1>
{{if .Intro}}<p>{{.Intro}}</p>
{{end}}<p class="sum {{.SummaryClass}}">{{.Summary}}</p>
{{if .Maintenance}}<h2>Planned work</h2>
<ul>
{{range .Maintenance}}<li><h3>{{.Title}}</h3><p class="dim">{{.When}}</p>{{if .Names}}<p>Affects: {{.Names}}</p>{{end}}</li>
{{end}}</ul>
{{end}}{{if .Incidents}}<h2>Incidents</h2>
<ul>
{{range .Incidents}}<li><h3>{{.Title}}</h3>{{if .Names}}<p class="dim">Affects: {{.Names}}</p>{{end}}{{range .Updates}}<p><strong>{{.Stage}}</strong> <span class="dim">{{.When}}</span></p><p class="msg">{{.Body}}</p>{{end}}</li>
{{end}}</ul>
{{end}}{{range .Groups}}<h2>{{.Name}}</h2>
<ul>
{{range .Items}}<li><div class="row"><h3>{{.Name}}</h3><strong class="{{.Class}}">{{.State}}</strong></div>{{if .Address}}<p class="dim">{{.Address}}</p>{{end}}<svg viewBox="0 0 90 10" preserveAspectRatio="none" role="img" aria-label="{{.BarsText}}">{{range .Bars}}<rect class="{{.Class}}" x="{{.X}}" y="0" width="0.8" height="10"/>{{end}}</svg><p class="dim">{{.Share}}</p></li>
{{end}}</ul>
{{end}}{{if .Outages}}<h2>Past outages</h2>
<ul>
{{range .Outages}}<li>{{.}}</li>
{{end}}</ul>
{{end}}<p class="dim">Last updated {{.Updated}} ({{.Zone}}). This page is written every 10 minutes. If the time above is older, the state is not known.</p>
</main>
</body>
</html>
`))

// render makes the page. html/template escapes every text a person wrote.
func render(d data) ([]byte, error) {
	loc, err := time.LoadLocation(d.page.Zone)
	if err != nil {
		loc = time.UTC
	}
	when := func(t time.Time) string { return t.In(loc).Format("2 January, 15:04") }
	v := view{Title: d.page.Title, Intro: d.page.Intro, Style: template.CSS(proxyspec.StatusStyle), NoIndex: !d.page.Indexable,
		Updated: when(d.now), Zone: loc.String()}

	name := map[int64]string{} // only checks of this page have a name here
	for _, it := range d.page.Items {
		name[it.CheckID] = it.Name
	}
	names := func(ids []int64) string {
		var out []string
		for _, id := range ids {
			if n := name[id]; n != "" {
				out = append(out, n)
			}
		}
		return strings.Join(out, ", ")
	}

	planned := map[int64]bool{}
	for _, m := range d.maintenance {
		if d.now.Before(m.Start.Add(-announce)) || !d.now.Before(m.End) {
			continue
		}
		if !d.now.Before(m.Start) {
			for _, id := range m.Checks {
				planned[id] = true
			}
		}
		v.Maintenance = append(v.Maintenance, viewWork{m.Title, when(m.Start) + " to " + when(m.End), names(m.Checks)})
	}

	incidents := slices.Clone(d.incidents)
	slices.SortFunc(incidents, func(a, b Incident) int { return cmp.Compare(b.ID, a.ID) })
	for _, in := range incidents {
		if len(in.Updates) == 0 {
			continue
		}
		last := in.Updates[len(in.Updates)-1]
		if last.Stage == "resolved" && d.now.Sub(last.At) > resolvedFor {
			continue
		}
		vi := viewIncident{Title: in.Title, Names: names(in.Checks)}
		for i := len(in.Updates) - 1; i >= 0; i-- {
			u := in.Updates[i]
			vi.Updates = append(vi.Updates, viewUpdate{stageText[u.Stage], when(u.At), u.Body})
		}
		v.Incidents = append(v.Incidents, vi)
	}

	down, unknown, working := 0, 0, 0
	type outage struct {
		day, text string
	}
	var outages []outage
	at := map[string]int{}
	for _, it := range d.page.Items {
		c, ok := d.checks[it.CheckID]
		if !ok {
			continue
		}
		vi := viewItem{Name: it.Name}
		if it.ShowAddress {
			vi.Address = c.Address
		}
		switch {
		case planned[it.CheckID] && c.State != uptime.StateUp:
			vi.State, vi.Class = "Planned work", "odd"
			working++
		case c.State == uptime.StateUp:
			vi.State, vi.Class = "Works", "up"
		case c.State == uptime.StateDown:
			vi.State, vi.Class = "Does not work", "down"
			down++
		default:
			vi.State, vi.Class = "Not known", "odd"
			unknown++
		}
		days, withOutage := 0, 0
		for i, day := range c.Days {
			b := byte(uptime.BarNone)
			if i < len(c.Bars) {
				b = c.Bars[i]
			}
			vi.Bars = append(vi.Bars, viewBar{i, barClass[b]})
			if b != uptime.BarNone {
				days++
			}
			if day.DownS > 0 {
				withOutage++
				what := " did not work for "
				if day.Planned {
					what = " was down in planned work for "
				}
				outages = append(outages, outage{day.Day, day.Day + " (UTC): " + it.Name + what + length(day.DownS)})
			}
		}
		if c.Share != nil {
			vi.Share = strconv.FormatFloat(*c.Share, 'f', 2, 64) + " % of the answers were good in the last 90 days"
		} else {
			vi.Share = "No data yet"
		}
		vi.BarsText = fmt.Sprintf("%s, last 90 days: data for %d, outages on %d", it.Name, days, withOutage)
		group := cmp.Or(it.Group, "Services")
		i, ok := at[group]
		if !ok {
			i = len(v.Groups)
			at[group] = i
			v.Groups = append(v.Groups, viewGroup{Name: group})
		}
		v.Groups[i].Items = append(v.Groups[i].Items, vi)
	}
	slices.SortStableFunc(outages, func(a, b outage) int { return cmp.Compare(b.day, a.day) })
	for _, o := range outages[:min(len(outages), maxOutages)] {
		v.Outages = append(v.Outages, o.text)
	}
	switch {
	case down > 0:
		v.Summary, v.SummaryClass = "Some services do not work", "down"
	case working > 0:
		v.Summary, v.SummaryClass = "Planned work is going on", "odd"
	case unknown > 0:
		v.Summary, v.SummaryClass = "Some states are not known", "odd"
	case len(v.Groups) == 0:
		v.Summary, v.SummaryClass = "Nothing is shown here yet", "odd"
	default:
		v.Summary, v.SummaryClass = "All systems work", "up"
	}
	var out bytes.Buffer
	if err := pageHTML.Execute(&out, v); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

func length(secs int) string {
	switch {
	case secs < 90:
		return strconv.Itoa(secs) + " seconds"
	case secs < 5400:
		return strconv.Itoa((secs+30)/60) + " minutes"
	}
	return strconv.Itoa((secs+1800)/3600) + " hours"
}
