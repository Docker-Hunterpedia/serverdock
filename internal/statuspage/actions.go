package statuspage

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/domaincheck"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/uptime"
)

// The limits of what a person writes.
const (
	maxPages, maxItems        = 10, 100
	maxTitle, maxIntro        = 100, 500
	maxGroup, maxName         = 60, 60
	maxIncidentTitle, maxBody = 120, 2000
	maxIncidents, maxMessages = 200, 50
	maxWork                   = 50
)

// PageRef names a page.
type PageRef struct {
	ID int64 `json:"id"`
}

// ItemIn is one check of a page in a save.
type ItemIn struct {
	Check       string `json:"check" doc:"the check's name"`
	Group       string `json:"group,omitempty" doc:"at most 60 characters"`
	Name        string `json:"name" doc:"the name visitors read, 1 to 60 characters"`
	ShowAddress bool   `json:"show_address,omitempty" doc:"visitors see the scheme, host and port of the address"`
}

// SaveIn is the whole of a page.
type SaveIn struct {
	ID        int64    `json:"id,omitempty" doc:"0: a new page"`
	Title     string   `json:"title"`
	Intro     string   `json:"intro,omitempty"`
	Zone      string   `json:"zone,omitempty" doc:"the time zone of the page's times, such as Europe/Berlin; empty: UTC"`
	Indexable bool     `json:"indexable,omitempty" doc:"may be found by search engines"`
	Domain    string   `json:"domain,omitempty" doc:"the page's own domain; empty: none. It cannot change while the page is published"`
	Checks    []ItemIn `json:"checks"`
	Public    []string `json:"public,omitempty" doc:"a published page: exactly what this save makes public for the first time"`
}

// PublishIn publishes or unpublishes a page.
type PublishIn struct {
	ID        int64    `json:"id"`
	Published bool     `json:"published"`
	Public    []string `json:"public,omitempty" doc:"to publish: everything a visitor will see, as the page's public list gives it"`
}

// RemoveIn removes a page.
type RemoveIn struct {
	ID    int64  `json:"id"`
	Title string `json:"title" doc:"the page's title, as confirmation"`
}

// IncidentAddIn starts an incident.
type IncidentAddIn struct {
	Page   int64    `json:"page"`
	Title  string   `json:"title"`
	Checks []string `json:"checks,omitempty"`
	Stage  string   `json:"stage" doc:"investigating, identified, monitoring or resolved"`
	Body   string   `json:"body" doc:"plain text, at most 2000 characters"`
}

// IncidentUpdateIn adds a message to an incident.
type IncidentUpdateIn struct {
	ID    int64  `json:"id"`
	Stage string `json:"stage"`
	Body  string `json:"body"`
}

// WorkAddIn plans work.
type WorkAddIn struct {
	Page   int64    `json:"page"`
	Title  string   `json:"title"`
	Start  string   `json:"start" doc:"RFC 3339"`
	End    string   `json:"end" doc:"RFC 3339, after start, at most 7 days later"`
	Checks []string `json:"checks"`
}

// ID names an incident or planned work.
type ID struct {
	ID int64 `json:"id"`
}

// ItemOut is one check of a page.
type ItemOut struct {
	ItemIn
	Address string `json:"address,omitempty" doc:"scheme, host and port only"`
	State   string `json:"state" doc:"up, down or unknown"`
}

// UpdateOut is one message of an incident.
type UpdateOut struct {
	Stage string `json:"stage"`
	Body  string `json:"body"`
	At    string `json:"at"`
}

// IncidentOut is one incident.
type IncidentOut struct {
	ID      int64       `json:"id"`
	Title   string      `json:"title"`
	Checks  []string    `json:"checks"`
	Updates []UpdateOut `json:"updates" doc:"oldest first"`
}

// WorkOut is planned work.
type WorkOut struct {
	ID     int64    `json:"id"`
	Title  string   `json:"title"`
	Start  string   `json:"start"`
	End    string   `json:"end"`
	Checks []string `json:"checks"`
}

// PageOut is a page. Incidents and Maintenance are filled by status_pages.get.
type PageOut struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Intro     string    `json:"intro,omitempty"`
	Zone      string    `json:"zone"`
	Published bool      `json:"published"`
	Indexable bool      `json:"indexable"`
	Domain    string    `json:"domain,omitempty"`
	Checks    []ItemOut `json:"checks"`
	// Public is what every visitor sees: the list to confirm before publishing.
	Public      []string      `json:"public"`
	Incidents   []IncidentOut `json:"incidents,omitempty"`
	Maintenance []WorkOut     `json:"maintenance,omitempty"`
}

// Choice is a check that can be put on a page.
type Choice struct {
	Name    string `json:"name"`
	Address string `json:"address,omitempty" doc:"scheme, host and port only: what a page would show"`
}

// ListOut is status_pages.list.
type ListOut struct {
	Pages  []PageOut `json:"pages"`
	Checks []Choice  `json:"checks"`
}

// PreviewOut is the page as HTML, for a sandboxed frame.
type PreviewOut struct {
	HTML string `json:"html"`
}

// SavedOut answers a change.
type SavedOut struct {
	ID int64 `json:"id"`
	// Note says what did not happen at once.
	Note string `json:"note,omitempty"`
}

// The values are checked where they are used, against what is stored.

// Validate implements actions.Validator.
func (PageRef) Validate() error { return nil }

// Validate implements actions.Validator.
func (SaveIn) Validate() error { return nil }

// Validate implements actions.Validator.
func (PublishIn) Validate() error { return nil }

// Validate implements actions.Validator.
func (RemoveIn) Validate() error { return nil }

// Validate implements actions.Validator.
func (IncidentAddIn) Validate() error { return nil }

// Validate implements actions.Validator.
func (IncidentUpdateIn) Validate() error { return nil }

// Validate implements actions.Validator.
func (WorkAddIn) Validate() error { return nil }

// Validate implements actions.Validator.
func (ID) Validate() error { return nil }

// text checks what a person wrote; newlines only where lines is true.
func text(what, v string, least, most int, lines bool) (string, error) {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
	bad := !utf8.ValidString(v) || strings.ContainsFunc(v, func(r rune) bool {
		return unicode.IsControl(r) && !(lines && r == '\n') || unicode.Is(unicode.Bidi_Control, r)
	})
	if n := utf8.RuneCountInString(v); bad || n < least || n > most {
		return "", actions.InvalidInput("%s must be %d to %d characters of plain text", what, least, most)
	}
	return v, nil
}

// publicLines says what a visitor sees of the items: each name, and each shown address.
func publicLines(items []Item, checks map[int64]uptime.Public) []string {
	out := []string{}
	for _, it := range items {
		out = append(out, it.Name)
		if a := checks[it.CheckID].Address; it.ShowAddress && a != "" {
			out = append(out, it.Name+": "+a)
		}
	}
	return out
}

// newlyPublic is the lines of after for a check or a name that before did not show, and for an
// address it did not show.
func newlyPublic(before, after []Item, checks map[int64]uptime.Public) []string {
	out := []string{}
	for _, it := range after {
		i := slices.IndexFunc(before, func(o Item) bool { return o.CheckID == it.CheckID })
		if i < 0 || before[i].Name != it.Name {
			out = append(out, it.Name)
		}
		if a := checks[it.CheckID].Address; it.ShowAddress && a != "" && (i < 0 || !before[i].ShowAddress || before[i].Name != it.Name) {
			out = append(out, it.Name+": "+a)
		}
	}
	return out
}

// confirmed refuses unless the caller listed exactly what becomes public.
func confirmed(sent, want []string) error {
	a, b := slices.Sorted(slices.Values(sent)), slices.Sorted(slices.Values(want))
	if !slices.Equal(a, b) {
		list, _ := json.Marshal(want)
		return actions.ConflictCode("confirm_public", "this makes new things public: send them in public to say you have seen them: %s", list)
	}
	return nil
}

func userErr(err error) error {
	var ne *domains.NameError
	switch {
	case errors.Is(err, errNotFound):
		return actions.NotFound("no such status page")
	case errors.As(err, &ne):
		return actions.InvalidInput("%s", ne.Msg)
	case errors.Is(err, domainstore.ErrExists):
		return actions.Conflict("that domain is already in use")
	case errors.Is(err, domainstore.ErrStatusName):
		return actions.InvalidInput("%s", err.Error())
	case errors.Is(err, domainstore.ErrNameNeedsGate):
		return actions.Conflict("a wildcard of another server covers this name, so that server could get a certificate for it: choose another name")
	case errors.Is(err, domainstore.ErrTooMany):
		return actions.Conflict("%s", strings.TrimPrefix(err.Error(), "domainstore: "))
	}
	return err
}

// checkIDs finds checks by name.
func checkIDs(names []string, checks map[int64]uptime.Public) ([]int64, error) {
	var out []int64
	for _, n := range names {
		id := int64(0)
		for k, c := range checks {
			if strings.EqualFold(c.Name, n) {
				id = k
			}
		}
		if id == 0 {
			return nil, actions.NotFound("no such check: %s", n)
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func checkNames(ids []int64, checks map[int64]uptime.Public) []string {
	out := []string{}
	for _, id := range ids {
		if c, ok := checks[id]; ok {
			out = append(out, c.Name)
		}
	}
	return out
}

func (s *Service) domain(ctx context.Context, page int64) (string, error) {
	if s.cfg.Domains == nil {
		return "", nil
	}
	return s.cfg.Domains.StatusName(ctx, page)
}

func (s *Service) out(ctx context.Context, a actions.Actor, p Page, checks map[int64]uptime.Public) (PageOut, error) {
	// An AI client gets no address at all, as for the checks themselves (plan 0063, D6).
	if a.Kind() == actions.KindMCP {
		checks = maps.Clone(checks)
		for id, c := range checks {
			c.Address = ""
			checks[id] = c
		}
	}
	o := PageOut{ID: p.ID, Title: p.Title, Intro: p.Intro, Zone: p.Zone, Published: p.Published, Indexable: p.Indexable,
		Checks: []ItemOut{}, Public: publicLines(p.Items, checks)}
	for _, it := range p.Items {
		c := checks[it.CheckID]
		o.Checks = append(o.Checks, ItemOut{ItemIn: ItemIn{Check: c.Name, Group: it.Group, Name: it.Name, ShowAddress: it.ShowAddress}, Address: c.Address, State: c.State})
	}
	var err error
	o.Domain, err = s.domain(ctx, p.ID)
	return o, err
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// write writes the files now, so that an answer is only given once visitors see the change. A
// page that could not be written is said so.
func (s *Service) write(ctx context.Context, page int64) string {
	s.writeAll(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed[page] {
		return "Saved, but the page's file could not be written: visitors still see the older one."
	}
	return ""
}

const notSent = "Saved, but the proxy has not taken the change yet. It gets it with its next update."

// change runs f in one write; a change of the page's name goes through the route lock and to
// the proxy. It reports a note when the proxy did not take it.
func (s *Service) change(ctx context.Context, route bool, f func(*sql.Tx) error) (string, error) {
	if !route || s.cfg.Apply == nil {
		return "", s.tx(ctx, f)
	}
	done := false
	err := s.cfg.Apply(ctx, func() error {
		err := s.tx(ctx, f)
		done = err == nil
		return err
	})
	if err != nil && done {
		s.cfg.Log.Warn("status pages: the proxy did not take the change", "err", err.Error())
		return notSent, nil
	}
	return "", err
}

func (s *Service) save(ctx context.Context, in SaveIn) (SavedOut, error) {
	var none SavedOut
	p := Page{ID: in.ID, Zone: cmp.Or(in.Zone, "UTC"), Indexable: in.Indexable}
	var err error
	if p.Title, err = text("the title", in.Title, 1, maxTitle, false); err != nil {
		return none, err
	}
	if p.Intro, err = text("the introduction", in.Intro, 0, maxIntro, true); err != nil {
		return none, err
	}
	if len(p.Zone) > 64 || p.Zone == "Local" {
		return none, actions.InvalidInput("unknown time zone")
	}
	if _, err := time.LoadLocation(p.Zone); err != nil {
		return none, actions.InvalidInput("unknown time zone")
	}
	if len(in.Checks) > maxItems {
		return none, actions.InvalidInput("at most %d checks on a page", maxItems)
	}
	checks, err := s.cfg.Checks(ctx)
	if err != nil {
		return none, err
	}
	seen := map[string]bool{}
	for _, x := range in.Checks {
		ids, err := checkIDs([]string{x.Check}, checks)
		if err != nil {
			return none, err
		}
		it := Item{CheckID: ids[0], ShowAddress: x.ShowAddress}
		if it.Name, err = text("the name visitors read", x.Name, 1, maxName, false); err != nil {
			return none, err
		}
		if it.Group, err = text("the group", x.Group, 0, maxGroup, false); err != nil {
			return none, err
		}
		if seen[x.Check] || slices.ContainsFunc(p.Items, func(o Item) bool { return o.CheckID == it.CheckID || strings.EqualFold(o.Name, it.Name) }) {
			return none, actions.InvalidInput("each check and each name is on a page once")
		}
		p.Items = append(p.Items, it)
	}

	old := Page{}
	if in.ID != 0 {
		if old, err = s.page(ctx, in.ID); err != nil {
			return none, userErr(err)
		}
	}
	name := ""
	if in.Domain != "" {
		n, err := domains.ParseDomainName(in.Domain)
		if err != nil {
			return none, actions.InvalidInput("the domain isn't valid")
		}
		name = n.ASCII
	}
	before, err := s.domain(ctx, in.ID)
	if err != nil {
		return none, err
	}
	route := name != before
	if route && s.cfg.Domains == nil {
		return none, actions.Conflict("domains are not available on this server (the embedded proxy is off)")
	}
	if old.Published {
		if route {
			return none, actions.Conflict("unpublish the page before its domain changes")
		}
		if added := newlyPublic(old.Items, p.Items, checks); len(added) > 0 {
			if err := confirmed(in.Public, added); err != nil {
				return none, err
			}
		}
		if len(p.Items) == 0 {
			return none, actions.Conflict("a published page needs a check: unpublish it first")
		}
	}

	note, err := s.change(ctx, route, func(tx *sql.Tx) error {
		if in.ID == 0 {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM status_pages`).Scan(&n); err != nil {
				return err
			}
			if n >= maxPages {
				return actions.Conflict("at most %d status pages", maxPages)
			}
			if err := tx.QueryRowContext(ctx, `INSERT INTO status_pages(title, intro, zone, indexable, created_at) VALUES (?, ?, ?, ?, ?) RETURNING id`,
				p.Title, p.Intro, p.Zone, p.Indexable, s.cfg.Now().Unix()).Scan(&p.ID); err != nil {
				return err
			}
		} else {
			// What the confirmation was compared with must still stand.
			res, err := tx.ExecContext(ctx, `UPDATE status_pages SET title = ?, intro = ?, zone = ?, indexable = ? WHERE id = ? AND published = ?`,
				p.Title, p.Intro, p.Zone, p.Indexable, p.ID, old.Published)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return actions.Conflict("the page changed meanwhile: look at it again")
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM status_page_checks WHERE page_id = ?`, p.ID); err != nil {
				return err
			}
		}
		for i, it := range p.Items {
			if _, err := tx.ExecContext(ctx, `INSERT INTO status_page_checks(page_id, check_id, position, group_name, visitor_name, show_address) VALUES (?, ?, ?, ?, ?, ?)`,
				p.ID, it.CheckID, i, it.Group, it.Name, it.ShowAddress); err != nil {
				return err
			}
		}
		if !route {
			return nil
		}
		return s.cfg.Domains.SetStatusTx(ctx, tx, p.ID, name, s.cfg.PanelHosts())
	})
	if err != nil {
		return none, userErr(err)
	}
	return SavedOut{ID: p.ID, Note: cmp.Or(s.write(ctx, p.ID), note)}, nil
}

// ready says why the page's domain cannot serve it yet: publishing needs a good DNS check.
func (s *Service) ready(ctx context.Context, page int64) error {
	name, err := s.domain(ctx, page)
	if err != nil {
		return err
	}
	if name == "" {
		return actions.Conflict("give the page a domain of its own first")
	}
	d, err := s.cfg.Domains.Get(ctx, name)
	if err != nil {
		return err
	}
	var r domaincheck.Result
	if json.Unmarshal([]byte(d.DNSCheckJSON), &r) != nil || r.Code != "dns_ok" && r.Code != "dns_reaches" {
		return actions.Conflict("check the DNS of %s first: the last check did not find that it leads here", name)
	}
	if d.RouteError != "" {
		return actions.Conflict("the proxy leaves %s out: %s", name, d.RouteError)
	}
	return nil
}

func (s *Service) publish(ctx context.Context, in PublishIn) (SavedOut, error) {
	var none SavedOut
	p, err := s.page(ctx, in.ID)
	if err != nil {
		return none, userErr(err)
	}
	if !in.Published {
		if err := s.tx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE status_pages SET published = 0 WHERE id = ?`, p.ID)
			return err
		}); err != nil {
			return none, err
		}
		if err := s.remove(p.ID); err != nil {
			s.cfg.Log.Warn("status pages: a file was not removed", "page", p.ID, "err", err.Error())
			return none, actions.Unavailable("the page is unpublished, but its file could not be removed: visitors may still get it")
		}
		return SavedOut{ID: p.ID}, nil
	}
	if len(p.Items) == 0 {
		return none, actions.Conflict("add at least one check before publishing")
	}
	if s.cfg.Domains == nil {
		return none, actions.Conflict("publishing needs the embedded proxy")
	}
	if err := s.ready(ctx, p.ID); err != nil {
		return none, err
	}
	checks, err := s.cfg.Checks(ctx)
	if err != nil {
		return none, err
	}
	if err := confirmed(in.Public, publicLines(p.Items, checks)); err != nil {
		return none, err
	}
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE status_pages SET published = 1 WHERE id = ?`, p.ID)
		return err
	}); err != nil {
		return none, err
	}
	return SavedOut{ID: p.ID, Note: s.write(ctx, p.ID)}, nil
}

func (s *Service) delete(ctx context.Context, in RemoveIn) (SavedOut, error) {
	var none SavedOut
	p, err := s.page(ctx, in.ID)
	if err != nil {
		return none, userErr(err)
	}
	if p.Title != in.Title {
		return none, actions.InvalidInput("the title doesn't match the page")
	}
	note, err := s.change(ctx, true, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM status_pages WHERE id = ?`, p.ID)
		return err
	})
	if err != nil {
		return none, err
	}
	s.loadWindows(ctx)
	if err := s.remove(p.ID); err != nil {
		return none, actions.Unavailable("the page is removed, but its file could not be: visitors may still get it until ServerDock starts again")
	}
	s.report(p, nil) // ends an alert of a failed write
	return SavedOut{ID: p.ID, Note: note}, nil
}

// message checks a stage and a text.
func message(stage, body string) (string, error) {
	if !slices.Contains(Stages, stage) {
		return "", actions.InvalidInput("the stage is investigating, identified, monitoring or resolved")
	}
	return text("the message", body, 1, maxBody, true)
}

// onPage refuses checks that the page does not show: a page names no others.
func onPage(p Page, ids []int64) error {
	for _, id := range ids {
		if !slices.ContainsFunc(p.Items, func(it Item) bool { return it.CheckID == id }) {
			return actions.InvalidInput("only checks that are on the page")
		}
	}
	return nil
}

// about reads the page and the named checks of an incident or planned work.
func (s *Service) about(ctx context.Context, page int64, names []string) (Page, []int64, error) {
	p, err := s.page(ctx, page)
	if err != nil {
		return p, nil, userErr(err)
	}
	checks, err := s.cfg.Checks(ctx)
	if err != nil {
		return p, nil, err
	}
	ids, err := checkIDs(names, checks)
	if err != nil {
		return p, nil, err
	}
	return p, ids, onPage(p, ids)
}

func (s *Service) incidentAdd(ctx context.Context, in IncidentAddIn) (SavedOut, error) {
	var none SavedOut
	title, err := text("the title", in.Title, 1, maxIncidentTitle, false)
	if err != nil {
		return none, err
	}
	body, err := message(in.Stage, in.Body)
	if err != nil {
		return none, err
	}
	p, ids, err := s.about(ctx, in.Page, in.Checks)
	if err != nil {
		return none, err
	}
	var id int64
	now := s.cfg.Now().Unix()
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		// The oldest go when the page has its most.
		if _, err := tx.ExecContext(ctx, `DELETE FROM status_incidents WHERE page_id = ? AND id NOT IN (SELECT id FROM status_incidents WHERE page_id = ? ORDER BY id DESC LIMIT ?)`,
			p.ID, p.ID, maxIncidents-1); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO status_incidents(page_id, title, created_at) VALUES (?, ?, ?) RETURNING id`, p.ID, title, now).Scan(&id); err != nil {
			return err
		}
		for _, c := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO status_incident_checks(incident_id, check_id) VALUES (?, ?)`, id, c); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO status_incident_updates(incident_id, stage, body, at) VALUES (?, ?, ?, ?)`, id, in.Stage, body, now)
		return err
	}); err != nil {
		return none, err
	}
	return SavedOut{ID: id, Note: s.write(ctx, p.ID)}, nil
}

func (s *Service) incidentUpdate(ctx context.Context, in IncidentUpdateIn) (SavedOut, error) {
	var none SavedOut
	body, err := message(in.Stage, in.Body)
	if err != nil {
		return none, err
	}
	var page int64
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT i.page_id, (SELECT count(*) FROM status_incident_updates WHERE incident_id = i.id) FROM status_incidents i WHERE i.id = ?`, in.ID).Scan(&page, &n); errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no such incident")
		} else if err != nil {
			return err
		}
		if n >= maxMessages {
			return actions.Conflict("an incident has at most %d messages", maxMessages)
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO status_incident_updates(incident_id, stage, body, at) VALUES (?, ?, ?, ?)`, in.ID, in.Stage, body, s.cfg.Now().Unix())
		return err
	}); err != nil {
		return none, err
	}
	return SavedOut{ID: in.ID, Note: s.write(ctx, page)}, nil
}

// drop removes an incident or planned work and writes its page again.
func (s *Service) drop(ctx context.Context, table, what string, id int64) (SavedOut, error) {
	var page int64
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `DELETE FROM `+table+` WHERE id = ? RETURNING page_id`, id).Scan(&page)
		if errors.Is(err, sql.ErrNoRows) {
			return actions.NotFound("no such %s", what)
		}
		return err
	}); err != nil {
		return SavedOut{}, err
	}
	s.loadWindows(ctx)
	return SavedOut{ID: id, Note: s.write(ctx, page)}, nil
}

func (s *Service) workAdd(ctx context.Context, in WorkAddIn) (SavedOut, error) {
	var none SavedOut
	title, err := text("the title", in.Title, 1, maxIncidentTitle, false)
	if err != nil {
		return none, err
	}
	start, err1 := time.Parse(time.RFC3339, in.Start)
	end, err2 := time.Parse(time.RFC3339, in.End)
	// Alerts are held while it runs, so it has an end that is near.
	if err1 != nil || err2 != nil || !end.After(start) || end.Sub(start) > announce || !end.After(s.cfg.Now()) || start.Sub(s.cfg.Now()) > 366*24*time.Hour {
		return none, actions.InvalidInput("planned work needs a start and a later end in the future, at most 7 days apart")
	}
	if len(in.Checks) == 0 {
		return none, actions.InvalidInput("name the checks the work touches")
	}
	p, ids, err := s.about(ctx, in.Page, in.Checks)
	if err != nil {
		return none, err
	}
	var id int64
	if err := s.tx(ctx, func(tx *sql.Tx) error {
		now := s.cfg.Now()
		if _, err := tx.ExecContext(ctx, `DELETE FROM status_maintenance WHERE page_id = ? AND end_at < ?`, p.ID, now.Add(-30*24*time.Hour).Unix()); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM status_maintenance WHERE page_id = ?`, p.ID).Scan(&n); err != nil {
			return err
		}
		if n >= maxWork {
			return actions.Conflict("at most %d planned works on a page", maxWork)
		}
		if err := tx.QueryRowContext(ctx, `INSERT INTO status_maintenance(page_id, title, start_at, end_at, created_at) VALUES (?, ?, ?, ?, ?) RETURNING id`,
			p.ID, title, start.Unix(), end.Unix(), now.Unix()).Scan(&id); err != nil {
			return err
		}
		for _, c := range ids {
			if _, err := tx.ExecContext(ctx, `INSERT INTO status_maintenance_checks(maintenance_id, check_id) VALUES (?, ?)`, id, c); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return none, err
	}
	s.loadWindows(ctx)
	return SavedOut{ID: id, Note: s.write(ctx, p.ID)}, nil
}

// Register adds the status_pages actions. They are an administrator's: none is on a member's
// list. A read token may read them; everything else needs a signed-in session.
func Register(r *actions.Registry, s *Service) {
	read := func(name, summary string) actions.Def[PageRef, PageOut] {
		return actions.Def[PageRef, PageOut]{Name: name, Summary: summary, Risk: actions.RiskRead, Scope: actions.ScopeRead}
	}
	get := read("status_pages.get", "One status page with its checks, incidents and planned work.")
	get.Execute = func(ctx context.Context, call actions.Call, in PageRef) (PageOut, error) {
		p, err := s.page(ctx, in.ID)
		if err != nil {
			return PageOut{}, userErr(err)
		}
		checks, err := s.cfg.Checks(ctx)
		if err != nil {
			return PageOut{}, err
		}
		o, err := s.out(ctx, call.Actor, p, checks)
		if err != nil {
			return o, err
		}
		incidents, err := s.incidents(ctx, p.ID)
		if err != nil {
			return o, err
		}
		for _, i := range incidents {
			x := IncidentOut{ID: i.ID, Title: i.Title, Checks: checkNames(i.Checks, checks)}
			for _, u := range i.Updates {
				x.Updates = append(x.Updates, UpdateOut{u.Stage, u.Body, stamp(u.At)})
			}
			o.Incidents = append(o.Incidents, x)
		}
		work, err := s.maintenance(ctx, p.ID)
		if err != nil {
			return o, err
		}
		for _, m := range work {
			o.Maintenance = append(o.Maintenance, WorkOut{m.ID, m.Title, stamp(m.Start), stamp(m.End), checkNames(m.Checks, checks)})
		}
		return o, nil
	}
	actions.Register(r, get)
	actions.Register(r, actions.Def[actions.None, ListOut]{
		Name: "status_pages.list", Summary: "The status pages.", Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, call actions.Call, _ actions.None) (ListOut, error) {
			out := ListOut{Pages: []PageOut{}, Checks: []Choice{}}
			pages, err := s.pages(ctx)
			if err != nil {
				return out, err
			}
			checks, err := s.cfg.Checks(ctx)
			if err != nil {
				return out, err
			}
			for _, p := range pages {
				o, err := s.out(ctx, call.Actor, p, checks)
				if err != nil {
					return out, err
				}
				out.Pages = append(out.Pages, o)
			}
			for _, c := range checks {
				if call.Actor.Kind() == actions.KindMCP {
					c.Address = ""
				}
				out.Checks = append(out.Checks, Choice{c.Name, c.Address})
			}
			slices.SortFunc(out.Checks, func(a, b Choice) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
			return out, nil
		},
	})
	actions.Register(r, actions.Def[PageRef, PreviewOut]{
		Name: "status_pages.preview", Summary: "A status page as visitors would see it, as HTML for a sandboxed frame.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, in PageRef) (PreviewOut, error) {
			p, err := s.page(ctx, in.ID)
			if err != nil {
				return PreviewOut{}, userErr(err)
			}
			checks, err := s.cfg.Checks(ctx)
			if err != nil {
				return PreviewOut{}, err
			}
			html, err := s.html(ctx, p, checks)
			return PreviewOut{HTML: string(html)}, err
		},
	})

	actions.Register(r, actions.Def[SaveIn, SavedOut]{
		Name: "status_pages.save", Summary: "Make or change a status page. On a published page, what becomes public for the first time must be listed in public.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in SaveIn) string { return in.Title },
		Execute: func(ctx context.Context, _ actions.Call, in SaveIn) (SavedOut, error) { return s.save(ctx, in) },
	})
	actions.Register(r, actions.Def[PublishIn, SavedOut]{
		Name: "status_pages.publish", Summary: "Publish a status page at its domain, with everything it shows listed; or unpublish it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in PublishIn) string { return s.title(in.ID) },
		Execute: func(ctx context.Context, _ actions.Call, in PublishIn) (SavedOut, error) { return s.publish(ctx, in) },
	})
	actions.Register(r, actions.Def[RemoveIn, SavedOut]{
		Name: "status_pages.remove", Summary: "Remove a status page, its domain, incidents and planned work.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in RemoveIn) string { return in.Title },
		Execute: func(ctx context.Context, _ actions.Call, in RemoveIn) (SavedOut, error) { return s.delete(ctx, in) },
	})
	actions.Register(r, actions.Def[IncidentAddIn, SavedOut]{
		Name: "status_pages.incident_add", Summary: "Write an incident on a status page.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in IncidentAddIn) string { return s.title(in.Page) },
		Execute: func(ctx context.Context, _ actions.Call, in IncidentAddIn) (SavedOut, error) {
			return s.incidentAdd(ctx, in)
		},
	})
	actions.Register(r, actions.Def[IncidentUpdateIn, SavedOut]{
		Name: "status_pages.incident_update", Summary: "Add a message to an incident.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in IncidentUpdateIn) string { return strconv.FormatInt(in.ID, 10) },
		Execute: func(ctx context.Context, _ actions.Call, in IncidentUpdateIn) (SavedOut, error) {
			return s.incidentUpdate(ctx, in)
		},
	})
	actions.Register(r, actions.Def[ID, SavedOut]{
		Name: "status_pages.incident_remove", Summary: "Remove an incident and its messages.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in ID) string { return strconv.FormatInt(in.ID, 10) },
		Execute: func(ctx context.Context, _ actions.Call, in ID) (SavedOut, error) {
			return s.drop(ctx, "status_incidents", "incident", in.ID)
		},
	})
	actions.Register(r, actions.Def[WorkAddIn, SavedOut]{
		Name: "status_pages.maintenance_add", Summary: "Plan work: it is shown 7 days before, and the alerts of its checks wait while it runs.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target:  func(in WorkAddIn) string { return s.title(in.Page) },
		Execute: func(ctx context.Context, _ actions.Call, in WorkAddIn) (SavedOut, error) { return s.workAdd(ctx, in) },
	})
	actions.Register(r, actions.Def[ID, SavedOut]{
		Name: "status_pages.maintenance_remove", Summary: "Remove planned work.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in ID) string { return strconv.FormatInt(in.ID, 10) },
		Execute: func(ctx context.Context, _ actions.Call, in ID) (SavedOut, error) {
			return s.drop(ctx, "status_maintenance", "planned work", in.ID)
		},
	})
}

// title is the page's title for the audit log.
func (s *Service) title(id int64) string {
	var t string
	_ = s.cfg.DB.R.QueryRow(`SELECT title FROM status_pages WHERE id = ?`, id).Scan(&t)
	return t
}
