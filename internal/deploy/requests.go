package deploy

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// The request log on the hub (plan 0040, track 40-B). The lines stay on the server that
// serves the app; every read asks it. The app's secret values are removed before anything
// is matched against what the caller typed, and visitor addresses before that for those who
// may not see them. None of it goes to AI clients.

// RequestPruneReason is the written reason the daily run may delete request logs.
const RequestPruneReason = "daily housekeeping: delete request log lines older than each app keeps them, and the logs of apps that no longer keep one or no longer exist"

const (
	requestsDefaultLimit = 100
	traceMatches         = 200
	forwardNote          = "Calls between containers show up only if the app forwards the request ID header."
)

// RequestLine is one request as shown.
type RequestLine struct {
	Time      string `json:"time" doc:"when the request ended (RFC 3339, UTC)"`
	ID        string `json:"id"`
	Method    string `json:"method"`
	Domain    string `json:"domain,omitempty" doc:"the domain as configured; empty for a public port"`
	Port      int    `json:"port,omitempty"`
	Path      string `json:"path" doc:"without the query; parts that look like secrets read [hidden]"`
	Status    int    `json:"status" doc:"0 when a response was cut before it started"`
	Aborted   bool   `json:"aborted,omitempty"`
	Millis    int64  `json:"duration_ms"`
	Bytes     int64  `json:"bytes"`
	Address   string `json:"address,omitempty"`
	Via       string `json:"via" doc:"direct, cloudflare, tunnel, undeclared, proxy or unknown"`
	Country   string `json:"country,omitempty"`
	CFCountry string `json:"country_from_cloudflare,omitempty"`
	Ray       string `json:"ray,omitempty"`
	Decision  string `json:"decision,omitempty"`
	Rule      int64  `json:"rule,omitempty"`
	UserAgent string `json:"user_agent,omitempty"`
}

// text is the line as logs.search and a pattern see it.
func (l RequestLine) text() string {
	var b strings.Builder
	at := l.Domain
	if l.Port != 0 {
		at = ":" + strconv.Itoa(l.Port)
	}
	status := strconv.Itoa(l.Status)
	if l.Aborted {
		status += " aborted"
	}
	fmt.Fprintf(&b, "%s %s %s%s %s %dms %dB", l.Time, field(l.Method), field(at), field(l.Path), status, l.Millis, l.Bytes)
	for _, f := range []struct{ name, v string }{
		{"ip", l.Address}, {"via", l.Via}, {"country", l.Country}, {"cf_country", l.CFCountry}, {"ray", l.Ray}, {"guard", l.Decision}, {"id", l.ID},
	} {
		if f.v != "" {
			b.WriteString(" " + f.name + "=" + field(f.v))
		}
	}
	if l.UserAgent != "" {
		b.WriteString(" ua=" + strconv.Quote(l.UserAgent))
	}
	return b.String()
}

// field is a value in the text of a line: quoted when it could pass for more than one
// field.
func field(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return r == '"' || unicode.IsSpace(r) || !unicode.IsPrint(r) }) < 0 {
		return s
	}
	return strconv.Quote(s)
}

// requestLine makes what an agent sent fit to show: its server wrote every field, so each is
// cleaned, bounded and freed of the app's secret values.
func requestLine(e reqlog.Entry, rd *redact.Redactor, addresses bool) RequestLine {
	s := func(v string, max int) string { return cleanRedactCut(rd, v, max) }
	l := RequestLine{
		Time: time.UnixMilli(e.Time).UTC().Format("2006-01-02T15:04:05.000Z"), ID: s(e.ID, 32), Method: s(e.Method, 16),
		Domain: s(e.Domain, 255), Port: e.Port, Path: s(e.Path, 768), Status: e.Status, Aborted: e.Aborted, Millis: e.Millis,
		Bytes: e.Bytes, Via: s(e.Via, 16), Country: s(e.Country, 2), CFCountry: s(e.CFCountry, 2), Ray: s(e.Ray, 40),
		Decision: s(e.Decision, 48), Rule: e.Rule, UserAgent: s(e.Agent, 300),
	}
	if addresses {
		l.Address = s(e.Address, 48)
	}
	return l
}

// requestApp is one service whose log is read.
type requestApp struct {
	ref    string
	id     int64
	server string // "" this server
	mode   string // off, errors or all
	days   int    // how long it keeps its log
	// rd replaces the app's own redactor: a log read for an AI client removes the secrets of
	// the whole project from the start (plan 0047).
	rd *redact.Redactor
}

func (g *GuardDeps) requestApp(ctx context.Context, ref string) (requestApp, error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return requestApp{}, actions.InvalidInput("%v", err)
	}
	a := requestApp{ref: ref}
	err = g.DB.R.QueryRowContext(ctx, `SELECT s.id, ifnull(p.server_name, ''), ifnull(x.log_mode, 'off'), ifnull(x.log_days, 0) FROM services s
		JOIN projects p ON p.id = s.project_id LEFT JOIN app_guard x ON x.service_id = s.id WHERE p.name = ? AND s.name = ?`, project, name).
		Scan(&a.id, &a.server, &a.mode, &a.days)
	if errors.Is(err, sql.ErrNoRows) {
		return requestApp{}, actions.NotFound("no service %s", agent.CleanText(ref, 130))
	}
	return a, err
}

// guardOn is the agent of a server, "" for this one, for one guard op. release ends the
// lease.
func (g *GuardDeps) guardOn(ctx context.Context, server string) (guardCaller, func(), error) {
	if g.stub != nil {
		return g.stub(server), func() {}, nil
	}
	if server == "" {
		if g.Ops == nil {
			return nil, nil, actions.Unavailable("request logs are not available on this server")
		}
		return g.Ops, func() {}, nil
	}
	if g.Servers == nil {
		return nil, nil, actions.Unavailable("request logs of other servers are not available here")
	}
	lease, err := g.Servers.cfg.Resolver.ForRead(ctx, RemoteServer(server), agent.CapGuard)
	if err != nil {
		return nil, nil, gateConflict(err)
	}
	return lease.Ops, lease.Release, nil
}

// readPage asks for one page and words a refusal for the caller.
func readPage(ctx context.Context, c guardCaller, a reqlog.ReadArgs) (reqlog.Page, error) {
	var page reqlog.Page
	err := c.GuardCall(ctx, agent.OpRequestsRead, a, &page)
	if err == nil {
		if len(page.Lines) > reqlog.MaxPage {
			page.Lines = page.Lines[:reqlog.MaxPage]
		}
		page.Next = agent.CleanText(page.Next, 64)
		return page, nil
	}
	var oe *agent.OpError
	switch {
	case errors.Is(err, errNoGuard), errors.As(err, &oe) && strings.HasPrefix(oe.Msg, "unknown op"):
		return page, actions.ConflictCode("server_agent_old", "this server keeps no request log: its proxy is off, or its agent needs an update")
	case oe != nil:
		return page, actions.Conflict("%s", agent.CleanText(oe.Msg, 200))
	}
	return page, actions.Unavailable("the request log could not be read: the server did not answer")
}

// logScan is where a scan of one app's log stopped.
type logScan struct {
	lines                   []RequestLine
	cursor                  string
	done, gone              bool
	examined                int
	reached, oldest         int64
	limited, disk           uint64
	stoppedEarly, addresses bool
	full                    bool
}

// scanLog reads pages, newest first, until want lines matched, the log ends, budget lines
// were read (0: no budget) or ctx ends. The cursor counts lines read, never lines found.
func (g *GuardDeps) scanLog(ctx context.Context, a requestApp, args reqlog.ReadArgs, addresses bool, want, budget int, keep func(*RequestLine) bool) (logScan, error) {
	out := logScan{lines: []RequestLine{}, cursor: args.Cursor, addresses: addresses}
	rd, err := a.rd, error(nil)
	if rd == nil {
		rd, err = g.Live.redactor(ctx, a.id)
	}
	if err != nil {
		return out, err
	}
	c, release, err := g.guardOn(ctx, a.server)
	if err != nil {
		return out, err
	}
	defer release()
	args.Service, args.Limit, args.Days = a.id, reqlog.MaxPage, a.days
	if want > 0 && want < args.Limit {
		args.Limit = want
	}
	for {
		args.Cursor = out.cursor
		page, err := readPage(ctx, c, args)
		if err != nil {
			if ctx.Err() != nil && out.examined > 0 {
				out.stoppedEarly = true
				return out, nil
			}
			return out, err
		}
		if page.Gone {
			out.gone, out.cursor = true, ""
			return out, nil
		}
		out.examined += page.Examined
		out.reached, out.oldest, out.limited, out.disk = max(page.Reached, 0), page.Oldest, page.Limited, page.Disk
		out.full = page.Full
		matched := len(out.lines)
		for _, e := range page.Lines {
			// A slow expression stops here. The page then does not count as read, so the
			// cursor skips nothing.
			if ctx.Err() != nil {
				out.lines, out.stoppedEarly = out.lines[:matched], true
				out.examined -= page.Examined
				return out, nil
			}
			if l := requestLine(e, rd, addresses); keep == nil || keep(&l) {
				out.lines = append(out.lines, l)
			}
		}
		out.cursor, out.done = page.Next, page.Done
		switch {
		case page.Done || page.Next == "" || page.Next == args.Cursor:
			out.done, out.cursor = true, ""
			return out, nil
		case len(out.lines) >= want:
			return out, nil
		case budget > 0 && out.examined >= budget || ctx.Err() != nil:
			out.stoppedEarly = true
			return out, nil
		}
	}
}

// seesAddresses: a signed-in administrator, and everybody else once an administrator has
// switched it on for the installation. AI clients never.
func (g *GuardDeps) seesAddresses(ctx context.Context, a actions.Actor) (bool, error) {
	if a.Kind() == actions.KindMCP {
		return false, nil
	}
	if a.Kind() == actions.KindUser && a.Role() == actions.RoleAdmin {
		return true, nil
	}
	var on bool
	err := g.DB.R.QueryRowContext(ctx, `SELECT member_addresses FROM guard_settings WHERE id = 1`).Scan(&on)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return on, err
}

// RequestSearchIn is the input of requests.search.
type RequestSearchIn struct {
	Service   string `json:"service" doc:"<project>/<service>"`
	From      string `json:"from,omitempty" doc:"only requests that ended at or after this time (RFC 3339)"`
	To        string `json:"to,omitempty" doc:"only requests that ended at or before this time (RFC 3339)"`
	Status    string `json:"status,omitempty" doc:"a status such as 404, a class such as 5xx, or errors (400 and up)"`
	Method    string `json:"method,omitempty"`
	Address   string `json:"address,omitempty" doc:"a visitor address or range; only for those who see addresses"`
	ID        string `json:"id,omitempty" doc:"a request ID"`
	Query     string `json:"query,omitempty" doc:"an RE2 regular expression (or plain text) matched against the whole line, at most 200 characters"`
	Literal   bool   `json:"literal,omitempty" doc:"match the query as plain text"`
	Matchcase bool   `json:"match_case,omitempty"`
	Path      string `json:"path,omitempty" doc:"text in the path"`
	Decision  string `json:"decision,omitempty" doc:"what the guard did, for example blocked"`
	Ray       string `json:"ray,omitempty" doc:"a Cloudflare Ray ID; only the part before the dash is compared"`
	Cursor    string `json:"cursor,omitempty" doc:"continue below the last answer"`
	Limit     int    `json:"limit,omitempty" doc:"stop once this many lines matched, 1 to 200 (default 100); the last page read is returned whole"`
}

// Validate implements actions.Validator.
func (in RequestSearchIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Limit < 0 || in.Limit > reqlog.MaxPage {
		return fmt.Errorf("limit must be 1 to %d", reqlog.MaxPage)
	}
	if len(in.Query) > SearchMaxQuery || len(in.Path) > SearchMaxQuery || len(in.Decision) > 48 || len(in.Ray) > 40 ||
		len(in.Cursor) > 64 || strings.Trim(in.Cursor, "0123456789.") != "" || len(in.Method) > 16 || len(in.Address) > 64 {
		return errors.New("a filter is too long or not valid")
	}
	if in.ID != "" && !reqlog.IsID(in.ID) {
		return errors.New("a request ID is 32 hex characters")
	}
	if _, _, err := statusRange(in.Status); err != nil {
		return err
	}
	for _, t := range []string{in.From, in.To} {
		if _, err := millis(t); err != nil {
			return err
		}
	}
	_, err := in.pattern()
	return err
}

func (in RequestSearchIn) pattern() (*regexp.Regexp, error) {
	if in.Query == "" {
		return nil, nil
	}
	return SearchIn{Query: in.Query, Literal: in.Literal, Matchcase: in.Matchcase}.pattern()
}

func statusRange(s string) (lo, hi int, err error) {
	switch {
	case s == "":
		return 0, 0, nil
	case s == "errors":
		return 400, 999, nil
	case len(s) == 3 && s[1:] == "xx" && s[0] >= '1' && s[0] <= '5':
		n := int(s[0]-'0') * 100
		return n, n + 99, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 100 || n > 599 {
		return 0, 0, errors.New("status is a number such as 404, a class such as 5xx, or errors")
	}
	return n, n, nil
}

func millis(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.UnixMilli() <= 0 {
		return 0, errors.New("a time is written like 2026-12-23T14:02:00Z")
	}
	return t.UnixMilli(), nil
}

// RequestSearchOut is the output of requests.search.
type RequestSearchOut struct {
	Service      string        `json:"service"`
	Lines        []RequestLine `json:"lines" doc:"newest first"`
	Cursor       string        `json:"cursor,omitempty" doc:"pass it to read older lines"`
	Done         bool          `json:"done" doc:"the end of the log was reached"`
	Gone         bool          `json:"gone,omitempty" doc:"the part of the log the cursor pointed at is gone: search again"`
	Examined     int           `json:"examined" doc:"lines read"`
	Reached      string        `json:"reached,omitempty" doc:"the time of the oldest line read"`
	Oldest       string        `json:"oldest,omitempty" doc:"the log goes back to"`
	LimitedLines uint64        `json:"limited_lines" doc:"lines not written because of the limit a second, since the agent started"`
	DiskLines    uint64        `json:"disk_lines" doc:"lines not written because the disk was slow or full, since the agent started"`
	Logging      string        `json:"logging" doc:"off, errors or all"`
	Addresses    bool          `json:"addresses" doc:"visitor addresses are shown to you"`
	Note         string        `json:"note,omitempty"`
}

func stamp(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func (g *GuardDeps) searchRequests(ctx context.Context, actor actions.Actor, in RequestSearchIn) (RequestSearchOut, error) {
	out := RequestSearchOut{Service: in.Service, Lines: []RequestLine{}}
	a, err := g.requestApp(ctx, in.Service)
	if err != nil {
		return out, err
	}
	addresses, err := g.seesAddresses(ctx, actor)
	if err != nil {
		return out, err
	}
	if in.Address != "" && !addresses {
		return out, actions.InvalidInput("visitor addresses are not shown to you, so you cannot filter by one")
	}
	args := reqlog.ReadArgs{Service: a.id, Cursor: in.Cursor, Method: strings.ToUpper(in.Method), Address: in.Address, ID: in.ID}
	args.StatusMin, args.StatusMax, _ = statusRange(in.Status)
	args.From, _ = millis(in.From)
	args.To, _ = millis(in.To)
	if err := args.Validate(); err != nil {
		return out, actions.InvalidInput("%v", err)
	}
	re, err := in.pattern()
	if err != nil {
		return out, actions.InvalidInput("%v", err)
	}
	ray, _, _ := strings.Cut(strings.ToLower(in.Ray), "-")
	limit := in.Limit
	if limit == 0 {
		limit = requestsDefaultLimit
	}
	release, err := g.Live.oneSearch(actor)
	if err != nil {
		return out, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	sc, err := g.scanLog(ctx, a, args, addresses, limit, reqlog.MaxExamine, func(l *RequestLine) bool {
		lineRay, _, _ := strings.Cut(l.Ray, "-")
		return (in.Path == "" || strings.Contains(strings.ToLower(l.Path), strings.ToLower(in.Path))) &&
			(in.Decision == "" || strings.EqualFold(in.Decision, l.Decision)) &&
			(ray == "" || ray == lineRay) && (re == nil || re.MatchString(l.text()))
	})
	if err != nil {
		return out, err
	}
	out.Lines, out.Cursor, out.Done, out.Gone, out.Examined = sc.lines, sc.cursor, sc.done, sc.gone, sc.examined
	out.Reached, out.Oldest, out.LimitedLines, out.DiskLines = stamp(sc.reached), stamp(sc.oldest), sc.limited, sc.disk
	out.Logging, out.Addresses = a.mode, addresses
	switch {
	case sc.full:
		out.Note = fmt.Sprintf("Nothing is written for this app: %d other apps on its server keep a log already.", reqlog.MaxApps)
	case sc.gone:
		out.Note = "That part of the log is gone: search again."
	case sc.stoppedEarly:
		out.Note = fmt.Sprintf("Searched %d lines, back to %s. Continue to search further.", sc.examined, stamp(sc.reached))
	case a.mode == "off":
		out.Note = "This app keeps no request log."
	}
	return out, nil
}

// searchLog is one app's request log for logs.search: at most tail lines are read.
func (g *GuardDeps) searchLog(ctx context.Context, actor actions.Actor, ref string, tail int, re *regexp.Regexp) (matches []string, read int, note string, err error) {
	a, err := g.requestApp(ctx, ref)
	if err != nil {
		return nil, 0, "", err
	}
	addresses, err := g.seesAddresses(ctx, actor)
	if err != nil {
		return nil, 0, "", err
	}
	cursor := ""
	for read < tail && ctx.Err() == nil {
		sc, err := g.scanLog(ctx, a, reqlog.ReadArgs{Cursor: cursor}, addresses, reqlog.MaxPage, 1, nil) // one page
		if err != nil {
			return matches, read, "", err
		}
		for _, l := range sc.lines {
			if read >= tail {
				break
			}
			read++
			if ctx.Err() != nil {
				break
			}
			if line := l.text(); re.MatchString(line) && len(matches) <= SearchMaxMatches {
				matches = append(matches, line)
			}
		}
		if cursor = sc.cursor; cursor == "" {
			break
		}
	}
	if a.mode == "off" && read == 0 {
		note = "this app keeps no request log"
	}
	return matches, read, note, nil
}

// TraceIn is the input of requests.trace.
type TraceIn struct {
	ID      string `json:"id" doc:"a request ID, 32 hex characters"`
	Service string `json:"service,omitempty" doc:"<project>/<service>; empty looks in every app that keeps a log"`
}

// Validate implements actions.Validator.
func (in TraceIn) Validate() error {
	if !reqlog.IsID(in.ID) {
		return errors.New("a request ID is 32 hex characters")
	}
	if in.Service == "" {
		return nil
	}
	_, _, err := splitRef(in.Service)
	return err
}

// TraceOut is the output of requests.trace.
type TraceOut struct {
	ID      string        `json:"id"`
	At      string        `json:"at" doc:"when the request came in, as the ID says"`
	Service string        `json:"service,omitempty"`
	Line    *RequestLine  `json:"line,omitempty" doc:"the line of the request log"`
	Output  []SearchMatch `json:"output" doc:"lines of the project's containers that hold the ID"`
	Notes   []string      `json:"notes"`
}

// idTime is when an ID was made.
func idTime(id string) time.Time {
	b, _ := hex.DecodeString(id[:8])
	return time.Unix(int64(binary.BigEndian.Uint32(b)), 0).UTC()
}

func (g *GuardDeps) trace(ctx context.Context, actor actions.Actor, in TraceIn) (TraceOut, error) {
	at := idTime(in.ID)
	out := TraceOut{ID: in.ID, At: at.Format(time.RFC3339), Service: in.Service, Output: []SearchMatch{}, Notes: []string{}}
	addresses, err := g.seesAddresses(ctx, actor)
	if err != nil {
		return out, err
	}
	refs := []string{in.Service}
	if in.Service == "" {
		if refs, err = stringsOf(ctx, g.DB.R, `SELECT p.name || '/' || s.name FROM app_guard x JOIN services s ON s.id = x.service_id
			JOIN projects p ON p.id = s.project_id WHERE x.log_mode <> 'off' ORDER BY p.name, s.name LIMIT ?`, reqlog.MaxApps*4); err != nil {
			return out, err
		}
	}
	release, err := g.Live.oneSearch(actor)
	if err != nil {
		return out, err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	for _, ref := range refs {
		a, err := g.requestApp(ctx, ref)
		if err != nil {
			return out, err
		}
		sc, err := g.scanLog(ctx, a, reqlog.ReadArgs{ID: in.ID, From: at.Add(-2 * time.Second).UnixMilli()}, addresses, 1, 0, nil)
		if err != nil {
			var ue *actions.UserError
			if !errors.As(err, &ue) {
				return out, err
			}
			out.Notes = append(out.Notes, "The request log of "+ref+" was not read: "+ue.Msg)
			continue
		}
		if len(sc.lines) > 0 {
			out.Line, out.Service = &sc.lines[0], ref
			break
		}
		if sc.stoppedEarly {
			out.Notes = append(out.Notes, "The request log of "+ref+" was searched only in part.")
		}
	}
	if out.Line == nil {
		out.Notes = append(out.Notes, "No request log has a line with this ID.")
	}
	if out.Service == "" {
		return out, nil // no app to look at: the output of other projects says nothing
	}
	project, _, _ := strings.Cut(out.Service, "/")
	if err := g.traceOutput(ctx, project, at, &out); err != nil {
		return out, err
	}
	out.Notes = append(out.Notes, forwardNote)
	return out, nil
}

// traceOutput looks for the ID in the bounded tail of each of the project's containers.
func (g *GuardDeps) traceOutput(ctx context.Context, project string, at time.Time, out *TraceOut) error {
	if g.Live == nil || g.Live.Src == nil {
		out.Notes = append(out.Notes, "The containers' output is not available here.")
		return nil
	}
	refs, err := stringsOf(ctx, g.DB.R, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE p.name = ? AND s.active_deploy_id IS NOT NULL ORDER BY s.name LIMIT ?`, project, SearchMaxServices)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		var since sql.NullString
		if err := g.DB.R.QueryRowContext(ctx, `SELECT COALESCE(d.started_at, d.created_at) FROM services s JOIN projects p ON p.id = s.project_id
			JOIN deploys d ON d.id = s.active_deploy_id WHERE p.name || '/' || s.name = ?`, ref).Scan(&since); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if t, err := time.Parse(time.RFC3339, since.String); err == nil && t.After(at) {
			out.Notes = append(out.Notes, fmt.Sprintf("The output of %s is kept only since %s: it was deployed again after this request.", ref, t.UTC().Format(time.RFC3339)))
		}
		if err := g.traceService(ctx, ref, out); err != nil {
			var ue *actions.UserError
			if !errors.Is(err, ErrNoContainer) && !errors.As(err, &ue) {
				return err
			}
			out.Notes = append(out.Notes, ref+": "+err.Error())
		}
		if ctx.Err() != nil {
			out.Notes = append(out.Notes, "The search took longer than 20 seconds and stopped.")
			break
		}
	}
	return nil
}

func (g *GuardDeps) traceService(ctx context.Context, ref string, out *TraceOut) error {
	tg, err := g.Live.target(ctx, ref, "")
	if err != nil {
		return err
	}
	defer tg.done()
	rd, err := g.Live.redactor(ctx, tg.service)
	if err != nil {
		return err
	}
	rc, err := tg.src.LogsOnce(ctx, tg.container, SearchTailMax)
	if err != nil {
		return actions.Unavailable("its output was not searched: the agent did not answer")
	}
	defer rc.Close()
	// As in logs.search: a last line without its end is not shown when the read broke there.
	read := &cutReader{r: agent.WithoutHalfLine(rc), left: searchReadCap}
	sc := bufio.NewScanner(read)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	sc.Split(read.lines)
	for sc.Scan() {
		if line := cleanLogLine(rd, sc.Text()); strings.Contains(line, out.ID) && len(out.Output) < traceMatches {
			out.Output = append(out.Output, SearchMatch{Service: ref, Line: line})
		}
	}
	switch err := sc.Err(); {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return actions.Unavailable("its output was read only in part: the connection to this server ended")
	case err != nil:
		return actions.Unavailable("its output was read only in part")
	}
	return nil
}

func stringsOf(ctx context.Context, q queryer, query string, args ...any) (out []string, err error) {
	err = queryEach(ctx, q, query, args, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		out = append(out, s)
		return nil
	})
	return out, err
}

// RequestPruneIn is the input of requests.prune.
type RequestPruneIn struct{}

// Validate implements actions.Validator.
func (RequestPruneIn) Validate() error { return nil }

// RequestPruneOut is the output of requests.prune.
type RequestPruneOut struct {
	Servers    int      `json:"servers" doc:"servers that were told what to keep"`
	Removed    int      `json:"removed" doc:"apps whose logs were deleted whole"`
	NotReached []string `json:"not_reached,omitempty"`
}

// prune sends every server the full list of the logs it keeps.
func (g *GuardDeps) prune(ctx context.Context) (RequestPruneOut, error) {
	var out RequestPruneOut
	servers, err := stringsOf(ctx, g.DB.R, `SELECT name FROM servers WHERE state = 'enrolled' ORDER BY name`)
	if err != nil {
		return out, err
	}
	for _, server := range append([]string{""}, servers...) {
		args := reqlog.PruneArgs{Keep: []reqlog.Keep{}}
		// A failed read sends nothing: a partial list would delete logs that are kept.
		if err := queryEach(ctx, g.DB.R, `SELECT x.service_id, x.log_days FROM app_guard x JOIN services s ON s.id = x.service_id
			JOIN projects p ON p.id = s.project_id WHERE x.log_mode <> 'off' AND ifnull(p.server_name, '') = ? COLLATE NOCASE
			ORDER BY x.service_id LIMIT ?`, []any{server, reqlog.MaxKeep}, func(rows *sql.Rows) error {
			var k reqlog.Keep
			if err := rows.Scan(&k.Service, &k.Days); err != nil {
				return err
			}
			args.Keep = append(args.Keep, k)
			return nil
		}); err != nil {
			return out, err
		}
		var res reqlog.PruneResult
		c, release, err := g.guardOn(ctx, server)
		if err == nil {
			err = c.GuardCall(ctx, agent.OpRequestsPrune, args, &res)
			release()
		}
		if err != nil {
			var oe *agent.OpError
			// An agent without the guard has no request logs.
			if errors.Is(err, errNoGuard) || errors.As(err, &oe) && strings.HasPrefix(oe.Msg, "unknown op") {
				continue
			}
			name := server
			if name == "" {
				name = "this server"
			}
			out.NotReached = append(out.NotReached, name)
			continue
		}
		out.Servers++
		out.Removed += max(res.Removed, 0)
	}
	return out, nil
}

// RegisterRequestActions registers the requests.* actions, and gives logs.search the request
// logs.
func RegisterRequestActions(r *actions.Registry, g *GuardDeps) {
	if g.Live != nil {
		g.Live.requests = g
	}
	actions.Register(r, actions.Def[RequestSearchIn, RequestSearchOut]{
		Name: "requests.search", Summary: "Search the request log of an app on the server that serves it, newest first: by time, status, method, address, request ID, path, the guard's decision, Ray ID or a pattern. The app's secret values are removed before anything is matched; visitor addresses are shown to a signed-in administrator only, unless switched on for everybody. The read is audited. Not for AI clients.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in RequestSearchIn) string { return in.Service },
		Execute: func(ctx context.Context, c actions.Call, in RequestSearchIn) (RequestSearchOut, error) {
			return g.searchRequests(ctx, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[TraceIn, TraceOut]{
		Name: "requests.trace", Summary: "Follow one request ID: its line in the request log, then the lines of the project's containers that hold the ID (the last 5000 of each, at most 20 services). The read is audited. Not for AI clients.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in TraceIn) string {
			if in.Service == "" {
				return "all services"
			}
			return in.Service
		},
		Execute: func(ctx context.Context, c actions.Call, in TraceIn) (TraceOut, error) {
			return g.trace(ctx, c.Actor, in)
		},
	})
	actions.Register(r, actions.Def[RequestPruneIn, RequestPruneOut]{
		Name: "requests.prune", Summary: "Tell every server which request logs to keep and for how long; it deletes the rest.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, System: RequestPruneReason, ConsoleOnly: true,
		Target: func(RequestPruneIn) string { return "request logs" },
		Execute: func(ctx context.Context, _ actions.Call, _ RequestPruneIn) (RequestPruneOut, error) {
			return g.prune(ctx)
		},
	})
}

// RequestLogsTask is the daily requests_prune of every server.
func (h *Housekeeping) RequestLogsTask(ctx context.Context) (string, error) {
	if h.Guard == nil || h.Run == nil {
		return "", housekeeping.ErrSkipped
	}
	res, err := h.Run.Invoke(ctx, "requests.prune", json.RawMessage(`{}`), actions.Options{})
	if err != nil {
		return "The request logs could not be pruned.", err
	}
	out, ok := res.Out.(RequestPruneOut)
	switch {
	case !ok || out.Servers == 0 && len(out.NotReached) == 0:
		return "", housekeeping.ErrSkipped
	case len(out.NotReached) > 0:
		return fmt.Sprintf("Request logs pruned on %d server(s); %d could not be asked and are pruned at the next run.", out.Servers, len(out.NotReached)), nil
	}
	return fmt.Sprintf("Request logs pruned on %d server(s).", out.Servers), nil
}
