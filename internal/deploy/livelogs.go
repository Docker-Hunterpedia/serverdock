package deploy

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Live logs and log search (plan 0011 step 4, M8). Nothing is collected in the
// background: a live stream exists only while a browser holds it open (the WebSocket
// route in internal/api), and a search reads a bounded tail of each container's
// output when it is asked. Every line is cleaned (agent.CleanLogText) and the
// service's secret values are removed (fail closed: no secrets, no logs).

// Limits.
const (
	// LiveTailDefault and LiveTailMax bound the lines a live stream starts with.
	LiveTailDefault = 200
	LiveTailMax     = 1000
	// SearchTailDefault and SearchTailMax bound the lines read per container.
	SearchTailDefault = 1000
	SearchTailMax     = agent.MaxTail
	// SearchMaxServices bounds the services one search reads.
	SearchMaxServices = 20
	// SearchMaxMatches bounds the lines a search returns.
	SearchMaxMatches = 500
	// SearchMaxQuery bounds the pattern (RE2: linear time, no backtracking).
	SearchMaxQuery = 200
	// MaxLogLine bounds one line (longer lines are cut).
	MaxLogLine = 4 << 10
	// searchReadCap bounds the bytes read from one container.
	searchReadCap = 8 << 20
	searchTimeout = 20 * time.Second
)

// LiveLogSource is the local agent's log stream: follow (Logs) or the tail only.
type LiveLogSource interface {
	Logs(ctx context.Context, container string, tail int) (io.ReadCloser, error)
	LogsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error)
}

// LiveLogs finds a service's container and its secrets.
type LiveLogs struct {
	DB      *store.Store
	Routes  *Routes
	Src     LiveLogSource
	Secrets ServiceSecretsFunc
	// Servers reads a service on an enrolled server: that server's own state map, and its logs
	// op over a lease bound to its session (*ServerSync). Nil: a remote service has no logs here.
	Servers LogServers
	// ProjectSecrets hides the secret values of all apps of a project and Deploys reads
	// the kept deploy logs: what the log tools of AI clients need besides (plan 0047,
	// ailogs.go). Nil: they give no lines.
	ProjectSecrets func(ctx context.Context, project string) (*redact.Redactor, error)
	Deploys        *DeployLogs
	// aiBusy is taken by the one log read for an AI client that runs.
	aiBusy     atomic.Bool
	aiCleanFor time.Duration // for tests; aiCleanTime when zero
	aiReadFor  time.Duration // for tests of trace_request; aiReadTime when zero
	// requests reads the request logs for logs.search (plan 0040); RegisterRequestActions
	// sets it.
	requests *GuardDeps
	// searching holds who has a search running: one at a time each.
	searching sync.Map
}

// oneSearch lets an actor run one search at a time, so that a slow expression holds at most
// one core a person. release ends it.
func (l *LiveLogs) oneSearch(a actions.Actor) (release func(), err error) {
	key := fmt.Sprint(a.Kind(), " ", a.ID())
	if _, busy := l.searching.LoadOrStore(key, true); busy {
		return nil, actions.RateLimited("you have a search running: wait for it to end")
	}
	return func() { l.searching.Delete(key) }, nil
}

// The sources of logs.search.
const (
	sourceOutput   = "output"
	sourceRequests = "requests"
)

// LogServers is *ServerSync's view of an enrolled server for reads.
type LogServers interface {
	// LogView returns the server's route state (what is known, also while it is offline) and,
	// when it is connected, a log source and its release. A server that cannot be read now
	// returns src nil and the reason as err.
	LogView(ctx context.Context, server string) (routes *Routes, src LiveLogSource, release func(), err error)
}

// logTarget is where a service's output is read from.
type logTarget struct {
	service   int64
	container string
	// containers is how many the live version has.
	containers int
	src        LiveLogSource
	release    func()
}

func (t logTarget) done() {
	if t.release != nil {
		t.release()
	}
}

// missingInstance: the container that was asked for is gone. It is an ErrNoContainer.
type missingInstance string

func (m missingInstance) Error() string {
	return string(m) + " is gone: use Redeploy to create it again"
}

func (missingInstance) Is(target error) bool { return target == ErrNoContainer }

// ErrNoContainer: the service has no container to read logs from.
var ErrNoContainer = errors.New("the service has no live container: deploy it first")

// instanceName is how a container of an app with several is asked for: web.2, worker.1.
var instanceName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}\.[1-9][0-9]?$`) })

func checkInstance(instance string) error {
	if instance != "" && !instanceName().MatchString(instance) {
		return errors.New("instance is a process and a number, like web.2 or worker.1")
	}
	return nil
}

// pickInstance is the address of the container of the version that is asked for, container 1
// when none is named; "" when the version has one container, which is then the one.
func pickInstance(wanted []wantedInstance, instance string) (string, error) {
	switch {
	case len(wanted) < 2 && (instance == "" || instance == "web.1"):
		return "", nil
	case instance == "":
		return wanted[0].ip, nil
	}
	names := make([]string, 0, max(len(wanted), 1))
	for _, w := range wanted {
		if w.label() == instance {
			return w.ip, nil
		}
		names = append(names, w.label())
	}
	if len(names) == 0 {
		names = []string{"web.1"}
	}
	return "", actions.InvalidInput("the app has no container %s: it has %s", instance, strings.Join(names, ", "))
}

// target finds the service and the container of its live version (running, or
// stopped but not removed) that instance names.
func (l *LiveLogs) target(ctx context.Context, ref, instance string) (t logTarget, err error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return t, actions.InvalidInput("%v", err)
	}
	service := int64(0)
	var active sql.NullInt64
	var server sql.NullString
	err = l.DB.R.QueryRowContext(ctx, `SELECT s.id, s.active_deploy_id, p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&service, &active, &server)
	if errors.Is(err, sql.ErrNoRows) {
		return t, actions.NotFound("no service %s/%s", project, name)
	}
	if err != nil {
		return t, err
	}
	if err := refuseStatic(ctx, l.DB.R, service); err != nil {
		return t, err
	}
	t.service, t.src = service, l.Src
	routes := l.Routes
	if server.Valid {
		if l.Servers == nil {
			return t, actions.Unavailable("the logs of a service on %s are not available here", agent.CleanText(server.String, 64))
		}
		var verr error
		routes, t.src, t.release, verr = l.Servers.LogView(ctx, server.String)
		if verr != nil {
			return t, actions.Unavailable("%s: its live output cannot be read now", agent.CleanText(verr.Error(), 200))
		}
	}
	if !active.Valid || routes == nil {
		t.done()
		return t, ErrNoContainer
	}
	wanted, err := versionInstances(ctx, l.DB.R, active.Int64)
	if err != nil {
		t.done()
		return t, err
	}
	ip, err := pickInstance(wanted, instance)
	if err != nil {
		t.done()
		return t, err
	}
	// Container 1 when none is named, else one that runs.
	best, bestRank := "", 4
	for _, c := range routes.State().snapshot() {
		if c.Service != service || c.Deploy != active.Int64 || instance != "" && ip != "" && c.IP != ip {
			continue
		}
		rank := 0
		if c.State != StateRunning && c.State != StateRestarting {
			rank = 1
		}
		if ip != "" && c.IP != ip {
			rank += 2
		}
		if rank < bestRank {
			best, bestRank = c.ID, rank
		}
	}
	if best == "" {
		t.done()
		if instance != "" && ip != "" {
			return t, missingInstance(instance)
		}
		return t, ErrNoContainer
	}
	t.container, t.containers = best, max(len(wanted), 1)
	return t, nil
}

func (l *LiveLogs) redactor(ctx context.Context, service int64) (*redact.Redactor, error) {
	var rd *redact.Redactor
	err := ErrSecretsUnavailable // no source of secrets: no lines (plan 0047)
	if l.Secrets != nil {
		rd, err = l.Secrets(ctx, service)
	}
	if err != nil {
		return nil, actions.Unavailable("the app's secret values could not be read, so its logs are not shown (they could hold them)")
	}
	return rd, nil
}

// Open starts a live stream of a service's output: the last tail lines, then new ones.
// The caller must close the stream. clean turns one raw line into what may be shown.
func (l *LiveLogs) Open(ctx context.Context, ref, instance string, tail int) (rc io.ReadCloser, clean func(string) string, err error) {
	if l == nil || l.Src == nil {
		return nil, nil, actions.Unavailable("live logs are not available on this server")
	}
	if tail < 1 || tail > LiveTailMax {
		tail = LiveTailDefault
	}
	tg, err := l.target(ctx, ref, instance)
	if err != nil {
		return nil, nil, err
	}
	rd, err := l.redactor(ctx, tg.service)
	if err != nil {
		tg.done()
		return nil, nil, err
	}
	rc, err = tg.src.Logs(ctx, tg.container, tail)
	if err != nil {
		tg.done()
		return nil, nil, actions.Unavailable("the log stream could not be opened: the agent did not answer")
	}
	rc = &releasingCloser{ReadCloser: rc, release: tg.release}
	return rc, func(line string) string { return cleanLogLine(rd, line) }, nil
}

// cleanLogLine makes one line of output fit to show: colour codes removed, cleaned, the
// secrets removed, and only then cut, so that a cut never leaves the start of a secret.
func cleanLogLine(rd *redact.Redactor, line string) string {
	return agent.CleanLogText(rd.String(cleanRaw(line)), MaxLogLine)
}

// releasingCloser ends a lease with the stream that used it.
type releasingCloser struct {
	io.ReadCloser
	release func()
}

func (r *releasingCloser) Close() error {
	err := r.ReadCloser.Close()
	if r.release != nil {
		r.release()
		r.release = nil
	}
	return err
}

// LiveIn is the input of logs.live: the gate (policy and audit) a live stream passes
// before the WebSocket opens.
type LiveIn struct {
	Service  string `json:"service" doc:"<project>/<service>"`
	Instance string `json:"instance,omitempty" doc:"the container of an app that has several, like web.2 or worker.1; default: web.1"`
}

// Validate implements actions.Validator.
func (in LiveIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	return checkInstance(in.Instance)
}

// LiveOut is the output of logs.live.
type LiveOut struct {
	Service string `json:"service"`
	Ready   bool   `json:"ready" doc:"the service has a container whose output can be streamed"`
	Note    string `json:"note,omitempty"`
}

// SearchIn is the input of logs.search.
type SearchIn struct {
	Services  []string `json:"services,omitempty" doc:"<project>/<service> names; empty means every service (at most 20)"`
	Instance  string   `json:"instance,omitempty" doc:"the container to search, like web.2 or worker.1, of exactly one service; default: web.1"`
	Query     string   `json:"query" doc:"an RE2 regular expression (or plain text), at most 200 characters; may be empty with since or until, to read"`
	Since     string   `json:"since,omitempty" doc:"only output from this time on (RFC 3339)"`
	Until     string   `json:"until,omitempty" doc:"the last lines before this time (RFC 3339), from 15 minutes before it unless since is given"`
	Literal   bool     `json:"literal,omitempty" doc:"match the query as plain text, not a regular expression"`
	Matchcase bool     `json:"match_case,omitempty" doc:"case-sensitive; the default ignores case"`
	Tail      int      `json:"tail,omitempty" doc:"how many of each container's most recent lines to search, 1 to 5000 (default 1000); with until the last 1,000 before it are read"`
	Sources   []string `json:"sources,omitempty" doc:"output (the containers' output, the default) and/or requests (the request log; not for AI clients)"`
}

// Validate implements actions.Validator.
func (in SearchIn) Validate() error {
	span, err := in.span()
	if err != nil {
		return err
	}
	switch {
	case len(in.Query) > SearchMaxQuery, strings.TrimSpace(in.Query) == "" && span == (aiSpan{}):
		return fmt.Errorf("query must be 1 to %d characters, or give since or until", SearchMaxQuery)
	case span != (aiSpan{}) && slices.Contains(in.Sources, sourceRequests):
		return errors.New("since and until are for the output: the request log has its own times")
	}
	if len(in.Services) > SearchMaxServices {
		return fmt.Errorf("at most %d services", SearchMaxServices)
	}
	for _, s := range in.Services {
		if _, _, err := splitRef(s); err != nil {
			return err
		}
	}
	if err := checkInstance(in.Instance); err != nil {
		return err
	}
	if in.Instance != "" && len(in.Services) != 1 {
		return errors.New("instance is for a search of one service: name it in services")
	}
	if in.Tail < 0 || in.Tail > SearchTailMax {
		return fmt.Errorf("tail must be 1 to %d", SearchTailMax)
	}
	if len(in.Sources) > 2 || slices.ContainsFunc(in.Sources, func(s string) bool { return s != sourceOutput && s != sourceRequests }) {
		return errors.New("sources are output and requests")
	}
	if _, err := in.pattern(); err != nil {
		return err
	}
	return nil
}

// span is the time asked for; zero when neither is given.
func (in SearchIn) span() (s aiSpan, err error) {
	for _, v := range []struct {
		name, text string
		to         *time.Time
	}{{"since", in.Since, &s.since}, {"until", in.Until, &s.until}} {
		if v.text == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, v.text)
		if err != nil || at.Unix() <= 0 {
			return aiSpan{}, fmt.Errorf("%s must be a time like 2026-12-23T14:02:00Z", v.name)
		}
		*v.to = at
	}
	if !s.since.IsZero() && !s.until.IsZero() && !s.until.After(s.since) {
		return aiSpan{}, errors.New("until must be after since")
	}
	s.from = s.since
	if s.from.IsZero() && !s.until.IsZero() {
		s.from = s.until.Add(-agent.LogWindowSpan)
	}
	return s, nil
}

func (in SearchIn) pattern() (*regexp.Regexp, error) {
	q := in.Query
	if strings.TrimSpace(q) == "" {
		q = "" // reading: every line
	}
	if in.Literal {
		q = regexp.QuoteMeta(q)
	}
	if !in.Matchcase {
		q = "(?i)" + q
	}
	re, err := regexp.Compile(q)
	if err != nil {
		return nil, errors.New("query is not a valid regular expression (tick plain text to search for it as written)")
	}
	return re, nil
}

// SearchMatch is one matching line.
type SearchMatch struct {
	Service string `json:"service"`
	Line    string `json:"line"`
	Source  string `json:"source,omitempty" doc:"requests for a line of the request log; empty for the container's output"`
	Time    string `json:"time,omitempty" doc:"when the line was written, by the clock of the app's server; only in a search with since or until"`
	at      time.Time
}

// SearchServiceOut says what was searched in one service.
type SearchServiceOut struct {
	Service  string `json:"service"`
	Searched int    `json:"searched" doc:"lines read"`
	Note     string `json:"note,omitempty" doc:"why it was not searched or was searched in part"`
	Source   string `json:"source,omitempty" doc:"requests for the request log"`
	Oldest   string `json:"oldest,omitempty" doc:"the time of the oldest line read; only in a search with since or until"`
}

// SearchOut is the output of logs.search.
type SearchOut struct {
	Matches   []SearchMatch      `json:"matches"`
	Services  []SearchServiceOut `json:"services"`
	Truncated bool               `json:"truncated" doc:"more lines matched than the 500 returned: with since or until the newest are given"`
	Note      string             `json:"note,omitempty" doc:"what holds for the whole search"`
}

// RegisterLogActions registers logs.live and logs.search.
func RegisterLogActions(r *actions.Registry, l *LiveLogs) {
	actions.Register(r, actions.Def[LiveIn, LiveOut]{
		Name: "logs.live", Summary: "Check that a service's output can be streamed live and record the read. The stream itself is the WebSocket GET /api/v1/services/{project}/{service}/logs/live (a signed-in session only). Container output can hold credentials, so a token needs write scope; MCP never gets it.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in LiveIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in LiveIn) (LiveOut, error) {
			out := LiveOut{Service: in.Service}
			if l == nil || l.Src == nil {
				return out, actions.Unavailable("live logs are not available on this server")
			}
			tg, err := l.target(ctx, in.Service, in.Instance)
			if err != nil {
				if errors.Is(err, ErrNoContainer) {
					out.Note = err.Error()
					return out, nil
				}
				return out, err
			}
			tg.done()
			out.Ready = true
			return out, nil
		},
	})
	actions.Register(r, actions.Def[SearchIn, SearchOut]{
		Name: "logs.search", Summary: "Search the most recent output of services (up to 5000 lines of each, at most 20 services) with an RE2 pattern; returns at most 500 lines. Nothing is collected in the background. Output can hold credentials, so a token needs write scope; the app's secret values are removed and the read is audited.",
		Risk: actions.RiskRead, Scope: actions.ScopeWrite, AuditRead: true,
		Target: func(in SearchIn) string {
			if len(in.Services) == 0 {
				return "all services"
			}
			return strings.Join(in.Services, ",")
		},
		Execute: func(ctx context.Context, c actions.Call, in SearchIn) (SearchOut, error) {
			return l.search(ctx, c.Actor, in)
		},
	})
}

func (l *LiveLogs) search(ctx context.Context, actor actions.Actor, in SearchIn) (SearchOut, error) {
	if l == nil || l.Src == nil {
		return SearchOut{}, actions.Unavailable("log search is not available on this server")
	}
	output := len(in.Sources) == 0 || slices.Contains(in.Sources, sourceOutput)
	requests := slices.Contains(in.Sources, sourceRequests)
	if requests && actor.Kind() == actions.KindMCP {
		return SearchOut{}, actions.InvalidInput("the request log is not given to AI clients")
	}
	if requests && l.requests == nil {
		return SearchOut{}, actions.Unavailable("request logs are not available on this server")
	}
	re, err := in.pattern()
	if err != nil {
		return SearchOut{}, actions.InvalidInput("%v", err)
	}
	span, err := in.span()
	if err != nil {
		return SearchOut{}, actions.InvalidInput("%v", err)
	}
	release, err := l.oneSearch(actor)
	if err != nil {
		return SearchOut{}, err
	}
	defer release()
	tail := in.Tail
	if tail == 0 {
		tail = SearchTailDefault
	}
	refs := in.Services
	if len(refs) == 0 {
		rows, err := l.DB.R.QueryContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
			WHERE s.active_deploy_id IS NOT NULL ORDER BY p.name, s.name LIMIT ?`, SearchMaxServices+1)
		if err != nil {
			return SearchOut{}, err
		}
		for rows.Next() {
			var r string
			if rows.Scan(&r) == nil {
				refs = append(refs, r)
			}
		}
		rows.Close()
	}
	out := SearchOut{Matches: []SearchMatch{}, Services: []SearchServiceOut{}}
	if len(refs) > SearchMaxServices {
		refs = refs[:SearchMaxServices]
		out.Note = searchFirstServices
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	if requests {
		if err := l.searchRequestLogs(ctx, actor, refs, tail, re, &out); err != nil {
			return SearchOut{}, err
		}
	}
	if !output {
		return out, nil
	}
	for _, ref := range refs {
		so := SearchServiceOut{Service: ref}
		if ctx.Err() != nil {
			so.Note = searchNoTime
			out.Services = append(out.Services, so)
			continue
		}
		tg, err := l.target(ctx, ref, in.Instance)
		if err != nil {
			var ue *actions.UserError
			if errors.Is(err, ErrNoContainer) || errors.As(err, &ue) {
				so.Note = err.Error()
				out.Services = append(out.Services, so)
				continue
			}
			return SearchOut{}, err
		}
		rd, err := l.redactor(ctx, tg.service)
		if err != nil {
			tg.done()
			so.Note = "not searched: its secret values could not be read"
			out.Services = append(out.Services, so)
			continue
		}
		var notes []string
		if in.Instance == "" && tg.containers > 1 {
			// With every service searched the page has no picker to point to.
			pick := "Choose another one above."
			if len(in.Services) != 1 {
				pick = "To choose another, search only that service."
			}
			notes = append(notes, fmt.Sprintf("Only one of %d containers was read. %s", tg.containers, pick))
		}
		if span != (aiSpan{}) {
			if live := l.wentLive(ctx, ref, span.from); live != "" {
				notes = append(notes, live)
			}
			so, matches, trimmed := searchTimed(ctx, tg, ref, span, tail, rd, re, in.Query)
			tg.done()
			var newest bool
			out.Matches, newest = newestMatches(append(out.Matches, matches...))
			out.Truncated = out.Truncated || trimmed || newest
			so.Note = strings.TrimSpace(strings.Join(append(notes, so.Note), " "))
			out.Services = append(out.Services, so)
			continue
		}
		rc, err := tg.src.LogsOnce(ctx, tg.container, tail)
		if err != nil {
			tg.done()
			so.Note = "not searched: the agent did not answer"
			out.Services = append(out.Services, so)
			continue
		}
		// A last line without its end is not searched when the read was cut there: it can
		// hold the start of a secret.
		read := &cutReader{r: agent.WithoutHalfLine(rc), left: searchReadCap}
		sc := bufio.NewScanner(read)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		sc.Split(read.lines)
		// The first line is not searched: Docker's tail counts pieces of 16 KiB, so it can be
		// the second half of a longer one, where half a secret is not recognised.
		skipped := sc.Scan()
		for ctx.Err() == nil && sc.Scan() {
			so.Searched++
			// The line is cleaned and redacted BEFORE it is matched: a pattern can never
			// find (or confirm) a secret value.
			line := cleanLogLine(rd, sc.Text())
			if !re.MatchString(line) {
				continue
			}
			if len(out.Matches) >= SearchMaxMatches {
				out.Truncated = true
				continue
			}
			out.Matches = append(out.Matches, SearchMatch{Service: ref, Line: line})
		}
		switch {
		case ctx.Err() != nil || read.left <= 0:
			notes = append(notes, searchReadInPart)
		case sc.Err() != nil:
			notes = append(notes, "searched in part: a line was too long or the read failed")
		}
		if skipped {
			notes = append(notes, "the first line read is not searched: it can be the second half of a longer one")
		}
		so.Note = strings.Join(notes, " ")
		rc.Close()
		tg.done()
		out.Services = append(out.Services, so)
	}
	return out, nil
}

// cutReader reads at most left bytes and remembers that the stream did not end by itself.
type cutReader struct {
	r      io.Reader
	left   int
	failed bool
}

func (c *cutReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.EOF
	}
	n, err := c.r.Read(p[:min(len(p), c.left)])
	c.left -= n
	if err != nil && !errors.Is(err, io.EOF) {
		c.failed = true
	}
	return n, err
}

// lines is bufio.ScanLines without the unfinished last line of a cut stream.
func (c *cutReader) lines(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) > 0 && (c.failed || c.left <= 0) && bytes.IndexByte(data, '\n') < 0 {
		return len(data), nil, nil
	}
	return bufio.ScanLines(data, atEOF)
}

// searchRequestLogs adds the matching lines of the apps' request logs, newest first.
func (l *LiveLogs) searchRequestLogs(ctx context.Context, actor actions.Actor, refs []string, tail int, re *regexp.Regexp, out *SearchOut) error {
	for _, ref := range refs {
		so := SearchServiceOut{Service: ref, Source: sourceRequests}
		matches, read, note, err := l.requests.searchLog(ctx, actor, ref, tail, re)
		if err != nil {
			var ue *actions.UserError
			if !errors.As(err, &ue) {
				return err
			}
			note = ue.Msg
		}
		so.Searched, so.Note = read, note
		if ctx.Err() != nil {
			so.Note = "searched in part: the search took longer than 20 seconds"
		}
		for _, line := range matches {
			if len(out.Matches) >= SearchMaxMatches {
				out.Truncated = true
				break
			}
			out.Matches = append(out.Matches, SearchMatch{Service: ref, Line: line, Source: sourceRequests})
		}
		out.Services = append(out.Services, so)
		if ctx.Err() != nil {
			break
		}
	}
	return nil
}
