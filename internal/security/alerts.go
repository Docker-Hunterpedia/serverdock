package security

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/eol"
)

// vulnAlerts keeps one episode for the server: loud when a problem is used in attacks, or
// is high or critical and a fix is published (without Ubuntu Pro). It does not look at the
// waiting updates: those are only known after somebody asked for them, and the alert would
// close by itself a day later. "Unknown" neither opens nor closes it.
func (d *Deps) vulnAlerts(ctx context.Context) {
	if d.Episodes == nil {
		return
	}
	v, err := d.view(ctx)
	if err != nil || v.State != StateOK {
		return
	}
	var used, urgent int
	var names []string
	for _, it := range v.items {
		hit := false
		if it.Used {
			used++
			hit = true
		}
		if (it.Priority == "critical" || it.Priority == "high") && it.Fixed != "" && !it.Pro {
			urgent++
			hit = true
		}
		if hit && len(names) < 3 && !slices.Contains(names, it.Source) {
			names = append(names, it.Source)
		}
	}
	var parts []string
	if used > 0 {
		parts = append(parts, strconv.Itoa(used)+" used in attacks")
	}
	if urgent > 0 {
		parts = append(parts, strconv.Itoa(urgent)+" high or critical with a fix")
	}
	bad := used+urgent > 0
	title := "Known problems: " + strings.Join(parts, ", ") + " (" + strings.Join(names, ", ") + ")"
	open := false
	for _, e := range d.Episodes.Open() {
		open = open || e.Source == SourceVuln && e.Key == "server"
	}
	d.Episodes.Observe(ctx, SourceVuln, "server", title, bad)
	// The first problem used in attacks while the episode is already open says so once,
	// under its own key.
	told := d.meta(ctx, metaUsedAlert) != ""
	switch {
	case used > 0 && !told:
		if open {
			d.Episodes.Observe(ctx, SourceVuln, "used", "A problem in this server's packages is used in attacks", true)
		}
		err = d.setMeta(ctx, metaUsedAlert, "1")
	case used == 0:
		d.Episodes.Observe(ctx, SourceVuln, "used", "", false)
		if !bad && told {
			err = d.setMeta(ctx, metaUsedAlert, "")
		}
	}
	if err != nil {
		d.log().Warn("security: the alert state was not stored", "err", err.Error())
	}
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
