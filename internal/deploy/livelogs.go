package deploy

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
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
}

// ErrNoContainer: the service has no container to read logs from.
var ErrNoContainer = errors.New("the service has no live container: deploy it first")

// target finds the service and the container of its live version (running, or
// stopped but not removed).
func (l *LiveLogs) target(ctx context.Context, ref string) (service int64, container string, err error) {
	project, name, err := splitRef(ref)
	if err != nil {
		return 0, "", actions.InvalidInput("%v", err)
	}
	var active sql.NullInt64
	err = l.DB.R.QueryRowContext(ctx, `SELECT s.id, s.active_deploy_id FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&service, &active)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", actions.NotFound("no service %s/%s", project, name)
	}
	if err != nil {
		return 0, "", err
	}
	if !active.Valid || l.Routes == nil {
		return service, "", ErrNoContainer
	}
	best := ""
	for _, c := range l.Routes.State().snapshot() {
		if c.Service != service || c.Deploy != active.Int64 {
			continue
		}
		if c.State == StateRunning || c.State == StateRestarting {
			return service, c.ID, nil
		}
		best = c.ID
	}
	if best == "" {
		return service, "", ErrNoContainer
	}
	return service, best, nil
}

func (l *LiveLogs) redactor(ctx context.Context, service int64) (*redact.Redactor, error) {
	if l.Secrets == nil {
		return redact.New(), nil
	}
	rd, err := l.Secrets(ctx, service)
	if err != nil {
		return nil, actions.Unavailable("the app's secret values could not be read, so its logs are not shown (they could hold them)")
	}
	return rd, nil
}

// Open starts a live stream of a service's output: the last tail lines, then new ones.
// The caller must close the stream. clean turns one raw line into what may be shown.
func (l *LiveLogs) Open(ctx context.Context, ref string, tail int) (rc io.ReadCloser, clean func(string) string, err error) {
	if l == nil || l.Src == nil {
		return nil, nil, actions.Unavailable("live logs are not available on this server")
	}
	if tail < 1 || tail > LiveTailMax {
		tail = LiveTailDefault
	}
	svc, container, err := l.target(ctx, ref)
	if err != nil {
		return nil, nil, err
	}
	rd, err := l.redactor(ctx, svc)
	if err != nil {
		return nil, nil, err
	}
	rc, err = l.Src.Logs(ctx, container, tail)
	if err != nil {
		return nil, nil, actions.Unavailable("the log stream could not be opened: the local agent did not answer")
	}
	return rc, func(line string) string { return rd.String(agent.CleanLogText(line, MaxLogLine)) }, nil
}

// LiveIn is the input of logs.live: the gate (policy and audit) a live stream passes
// before the WebSocket opens.
type LiveIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in LiveIn) Validate() error {
	_, _, err := splitRef(in.Service)
	return err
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
	Query     string   `json:"query" doc:"an RE2 regular expression (or plain text), at most 200 characters"`
	Literal   bool     `json:"literal,omitempty" doc:"match the query as plain text, not a regular expression"`
	Matchcase bool     `json:"match_case,omitempty" doc:"case-sensitive; the default ignores case"`
	Tail      int      `json:"tail,omitempty" doc:"how many of each container's most recent lines to search, 1 to 5000 (default 1000)"`
}

// Validate implements actions.Validator.
func (in SearchIn) Validate() error {
	if strings.TrimSpace(in.Query) == "" || len(in.Query) > SearchMaxQuery {
		return fmt.Errorf("query must be 1 to %d characters", SearchMaxQuery)
	}
	if len(in.Services) > SearchMaxServices {
		return fmt.Errorf("at most %d services", SearchMaxServices)
	}
	for _, s := range in.Services {
		if _, _, err := splitRef(s); err != nil {
			return err
		}
	}
	if in.Tail < 0 || in.Tail > SearchTailMax {
		return fmt.Errorf("tail must be 1 to %d", SearchTailMax)
	}
	if _, err := in.pattern(); err != nil {
		return err
	}
	return nil
}

func (in SearchIn) pattern() (*regexp.Regexp, error) {
	q := in.Query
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
}

// SearchServiceOut says what was searched in one service.
type SearchServiceOut struct {
	Service  string `json:"service"`
	Searched int    `json:"searched" doc:"lines read"`
	Note     string `json:"note,omitempty" doc:"why it was not searched or was searched in part"`
}

// SearchOut is the output of logs.search.
type SearchOut struct {
	Matches   []SearchMatch      `json:"matches"`
	Services  []SearchServiceOut `json:"services"`
	Truncated bool               `json:"truncated" doc:"more lines matched than the 500 returned"`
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
			if _, _, err := l.target(ctx, in.Service); err != nil {
				if errors.Is(err, ErrNoContainer) {
					out.Note = err.Error()
					return out, nil
				}
				return out, err
			}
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
		Execute: func(ctx context.Context, _ actions.Call, in SearchIn) (SearchOut, error) { return l.search(ctx, in) },
	})
}

func (l *LiveLogs) search(ctx context.Context, in SearchIn) (SearchOut, error) {
	if l == nil || l.Src == nil {
		return SearchOut{}, actions.Unavailable("log search is not available on this server")
	}
	re, err := in.pattern()
	if err != nil {
		return SearchOut{}, actions.InvalidInput("%v", err)
	}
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
		out.Truncated = true
	}
	ctx, cancel := context.WithTimeout(ctx, searchTimeout)
	defer cancel()
	for _, ref := range refs {
		so := SearchServiceOut{Service: ref}
		svc, container, err := l.target(ctx, ref)
		if err != nil {
			var ue *actions.UserError
			if errors.Is(err, ErrNoContainer) || errors.As(err, &ue) {
				so.Note = err.Error()
				out.Services = append(out.Services, so)
				continue
			}
			return SearchOut{}, err
		}
		rd, err := l.redactor(ctx, svc)
		if err != nil {
			so.Note = "not searched: its secret values could not be read"
			out.Services = append(out.Services, so)
			continue
		}
		rc, err := l.Src.LogsOnce(ctx, container, tail)
		if err != nil {
			so.Note = "not searched: the local agent did not answer"
			out.Services = append(out.Services, so)
			continue
		}
		sc := bufio.NewScanner(io.LimitReader(rc, searchReadCap))
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			so.Searched++
			// The line is cleaned and redacted BEFORE it is matched: a pattern can never
			// find (or confirm) a secret value.
			line := rd.String(agent.CleanLogText(sc.Text(), MaxLogLine))
			if !re.MatchString(line) {
				continue
			}
			if len(out.Matches) >= SearchMaxMatches {
				out.Truncated = true
				continue
			}
			out.Matches = append(out.Matches, SearchMatch{Service: ref, Line: line})
		}
		if err := sc.Err(); err != nil && ctx.Err() == nil {
			so.Note = "searched in part: a line was too long or the read failed"
		}
		if ctx.Err() != nil {
			so.Note = "searched in part: the search took longer than 20 seconds"
		}
		rc.Close()
		out.Services = append(out.Services, so)
		if ctx.Err() != nil {
			break
		}
	}
	return out, nil
}
