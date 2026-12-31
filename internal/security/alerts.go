package security

import (
	"cmp"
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

// staleAlert keeps one quiet episode while the check is on and has not known anything for
// more than three days: nothing else would tell an administrator who waits for alerts.
func (d *Deps) staleAlert(ctx context.Context) {
	if d.Episodes == nil || !d.On(ctx) {
		return // closeGone closes it
	}
	v, err := d.view(ctx)
	if err != nil {
		return
	}
	since := d.meta(ctx, metaOKAt)
	switch {
	case v.State == StateOK || v.State == StateUnknown && since == "":
		err = d.setMeta(ctx, metaOKAt, stamp(d.now()))
		d.Episodes.Observe(ctx, SourceVuln, "stale", "", false)
	case v.State == StateUnknown && older(since, d.now(), maxFetchAge):
		d.Episodes.ObserveQuiet(ctx, SourceVuln, "stale", "The daily check for known problems has had no current answer since "+day(since), true)
	}
	if err != nil {
		d.log().Warn("security: the alert state was not stored", "err", err.Error())
	}
}

// closeGone says "good" for open episodes that nothing looks at any more: the check of
// vulnerabilities is off, or the last database of a line of releases is gone. While the
// version of one of that product is unknown, nothing of the product is called gone. Two
// daily runs close one.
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
			e.Source == SourceEOL && !slices.ContainsFunc(things, func(t Thing) bool {
				return t.key == e.Key || t.Kind == "database" && t.State == eol.Unknown && strings.HasPrefix(e.Key, t.key[:strings.LastIndexByte(t.key, ':')+1])
			})
		if gone {
			d.Episodes.Observe(ctx, e.Source, e.Key, "", false)
		}
	}
}

// eolAlerts: one episode for the system, one for Docker and one for each product and line
// of releases among the databases; quiet for "ends soon", loud for "ended". Unknown neither
// opens nor closes.
func (d *Deps) eolAlerts(ctx context.Context) {
	if d.Episodes == nil {
		return
	}
	things, err := d.hostThings(ctx, d.dates())
	if err != nil {
		d.log().Warn("security: the end of support could not be read", "err", err.Error())
		return
	}
	count := map[string]int{}
	for _, t := range things {
		count[t.key]++
	}
	said := map[string]bool{}
	for _, t := range things {
		if said[t.key] {
			continue
		}
		said[t.key] = true
		name, many := t.Name, ""
		if t.Kind == "database" {
			name = t.Product + " " + cmp.Or(t.cycle, t.Version)
			if n := count[t.key]; n == 1 {
				many = " (1 database)"
			} else {
				many = " (" + strconv.Itoa(n) + " databases)"
			}
		}
		switch t.State {
		case eol.Ended:
			d.Episodes.Observe(ctx, SourceEOL, t.key, name+": support has ended"+many, true)
		case eol.Ending:
			d.Episodes.ObserveQuiet(ctx, SourceEOL, t.key, name+": support ends on "+t.Date+many, true)
		case eol.Supported:
			d.Episodes.Observe(ctx, SourceEOL, t.key, "", false)
		}
	}
}
