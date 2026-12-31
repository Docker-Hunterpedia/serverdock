package security

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/eol"
)

// vulnAlerts keeps two episodes for the server, both loud: "used" while a problem is used
// in attacks, and "server" while another one is high or critical and a fix is published
// (without Ubuntu Pro). It does not look at the waiting updates: those are only known after
// somebody asked for them, and the alert would close by itself a day later. "Unknown"
// neither opens nor closes: without CISA's list nothing is said about "used".
func (d *Deps) vulnAlerts(ctx context.Context) {
	if d.Episodes == nil {
		return
	}
	v, err := d.view(ctx)
	if err != nil || v.State != StateOK {
		return
	}
	var used, urgent int
	var attacked, names []string
	note := func(l []string, name string) []string {
		if len(l) < 3 && !slices.Contains(l, name) {
			l = append(l, name)
		}
		return l
	}
	for _, it := range v.items {
		switch {
		case it.Used:
			used++
			attacked = note(attacked, it.Source)
		case (it.Priority == "critical" || it.Priority == "high") && it.Fixed != "" && !it.Pro:
			urgent++
			names = note(names, it.Source)
		}
	}
	if v.UsedKnown {
		d.Episodes.Observe(ctx, SourceVuln, "used", "Known problems: "+strconv.Itoa(used)+" used in attacks ("+strings.Join(attacked, ", ")+")", used > 0)
	}
	d.Episodes.Observe(ctx, SourceVuln, "server", "Known problems: "+strconv.Itoa(urgent)+" high or critical with a fix ("+strings.Join(names, ", ")+")", urgent > 0)
}

// closeGone says "good" for open episodes that nothing looks at any more: the check of
// vulnerabilities is off, or a database is deleted. Two daily runs close one.
func (d *Deps) closeGone(ctx context.Context) {
	if d.Episodes == nil {
		return
	}
	things, err := d.hostThings(ctx, d.dates())
	if err != nil {
		d.log().Warn("security: the end of support could not be read", "err", err.Error())
		return
	}
	on := d.On(ctx)
	for _, e := range d.Episodes.Open() {
		gone := e.Source == SourceVuln && !on ||
			e.Source == SourceEOL && !slices.ContainsFunc(things, func(t Thing) bool { return t.key == e.Key })
		if gone {
			d.Episodes.Observe(ctx, e.Source, e.Key, "", false)
		}
	}
}

// eolAlerts: one episode for each of the system, Docker and the databases; quiet for
// "ends soon", loud for "ended". Unknown neither opens nor closes.
func (d *Deps) eolAlerts(ctx context.Context) {
	if d.Episodes == nil {
		return
	}
	things, err := d.hostThings(ctx, d.dates())
	if err != nil {
		d.log().Warn("security: the end of support could not be read", "err", err.Error())
		return
	}
	for _, t := range things {
		name := t.Name
		if t.Kind == "database" {
			name = t.Project + "/" + t.Name + " (" + t.Product + " " + t.Version + ")"
		}
		switch t.State {
		case eol.Ended:
			d.Episodes.Observe(ctx, SourceEOL, t.key, name+": support has ended", true)
		case eol.Ending:
			d.Episodes.ObserveQuiet(ctx, SourceEOL, t.key, name+": support ends on "+t.Date, true)
		case eol.Supported:
			d.Episodes.Observe(ctx, SourceEOL, t.key, "", false)
		}
	}
}
