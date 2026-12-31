package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// projects.links: which services of a project use which others, read from the
// variables of each service's current env version. The values are decrypted in
// memory and dropped here: only variable names and service names leave, and
// nothing about a value (a parse error included) is logged or returned.

// ProjectLinksIn is the input of projects.links.
type ProjectLinksIn struct {
	Project string `json:"project" doc:"the project's name"`
}

// Validate implements actions.Validator.
func (in ProjectLinksIn) Validate() error { return policy.ValidateName(in.Project) }

// ServiceLink says that From's variables Names have To as a host.
type ServiceLink struct {
	From  string   `json:"from"`
	To    string   `json:"to"`
	Names []string `json:"names" doc:"the variables of from that point at to"`
}

// ProjectLinksOut is the output of projects.links.
type ProjectLinksOut struct {
	Project string        `json:"project"`
	Links   []ServiceLink `json:"links"`
	Unread  []string      `json:"unread" doc:"the services whose saved variables cannot be read (lost with the master key, or damaged): their links are unknown"`
	// Positions are the saved places of the cards on the project's canvas (plan 0051 D1).
	Positions []CardPosition `json:"positions"`
	// Title and Description are those of the production row (plan 0051 D13).
	Title       string `json:"title"`
	Description string `json:"description"`
}

func (e *envActions) links(ctx context.Context, in ProjectLinksIn) (ProjectLinksOut, error) {
	out := ProjectLinksOut{Project: in.Project, Links: []ServiceLink{}, Unread: []string{}}
	var project int64
	err := e.DB.R.QueryRowContext(ctx, `SELECT p.id, COALESCE(b.title, p.title), COALESCE(b.description, p.description) FROM projects p
		LEFT JOIN projects b ON b.name = p.environment_of WHERE p.name = ?`, in.Project).Scan(&project, &out.Title, &out.Description)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectLinksOut{}, actions.NotFound("no project %s", in.Project)
	}
	if err != nil {
		return ProjectLinksOut{}, e.fail(err, "links")
	}
	svcs, err := e.linkServices(ctx, project)
	if err != nil {
		return ProjectLinksOut{}, e.fail(err, "links")
	}
	if out.Positions, err = e.positions(ctx, project); err != nil {
		return ProjectLinksOut{}, e.fail(err, "links")
	}
	// The names on the project network: a service's own name (the alias of its
	// containers, and its dns_name). A static site has no container to answer.
	hosts := map[string]string{}
	for _, s := range svcs {
		if !s.static {
			hosts[strings.ToLower(s.name)] = s.name
		}
	}
	for _, s := range svcs {
		if s.lost {
			out.Unread = append(out.Unread, s.name)
			continue
		}
		if s.ciphertext == nil {
			continue
		}
		doc, err := decodeEnvVersion(e.Box, s.id, s.version, s.ciphertext)
		if err != nil {
			out.Unread = append(out.Unread, s.name)
			continue
		}
		to := map[string][]string{}
		for _, v := range resolvedNow(ctx, e.DB.R, e.Box, s.id, doc.Vars) {
			for _, h := range valueHosts(v.Name, v.Value) {
				target, ok := hosts[h]
				if ok && target != s.name && !slices.Contains(to[target], v.Name) {
					to[target] = append(to[target], v.Name)
				}
			}
		}
		for _, target := range slices.Sorted(maps.Keys(to)) {
			slices.Sort(to[target])
			out.Links = append(out.Links, ServiceLink{From: s.name, To: target, Names: to[target]})
		}
	}
	return out, nil // svcs are ordered by name, so Links and Unread are sorted
}

type linkService struct {
	id           int64
	name         string
	static, lost bool
	version      int
	ciphertext   []byte // nil: no current version
}

// linkServices reads the project's services with their current env versions in
// one query, ordered by name, and closes the cursor before anything is opened.
func (e *envActions) linkServices(ctx context.Context, project int64) ([]linkService, error) {
	rs, err := e.DB.R.QueryContext(ctx, `SELECT s.id, s.name, s.static_json IS NOT NULL, s.env_lost, v.version, v.ciphertext
		FROM services s LEFT JOIN service_env_versions v ON v.id = s.env_version_id AND v.service_id = s.id
		WHERE s.project_id = ?`, project)
	if err != nil {
		return nil, fmt.Errorf("deploy: read the project's services: %w", err)
	}
	defer rs.Close()
	var out []linkService
	for rs.Next() {
		var s linkService
		var version sql.NullInt64
		if err := rs.Scan(&s.id, &s.name, &s.static, &s.lost, &version, &s.ciphertext); err != nil {
			return nil, err
		}
		s.version = int(version.Int64)
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b linkService) int { return strings.Compare(a.name, b.name) })
	return out, rs.Err()
}

// hostSuffixes end the name of a variable whose whole value is a host.
var hostSuffixes = []string{"HOST", "HOSTNAME", "ADDR", "ADDRESS", "SERVER", "SERVERS"}

// valueHosts returns, in lower case, what one variable names as a host:
//   - the hosts of a URL, scheme://[user[:password]@]host[:port][,host[:port]][/...]
//     (also several URLs separated by commas);
//   - else each host:port of a comma separated list;
//   - else the whole value, when the variable's name ends in HOST and the like.
//
// A bare word elsewhere (MODE=web) names no host. The result is part of a value:
// it is only compared with service names, never returned or logged. url.Parse is
// not used: its errors quote the value, and it refuses many real passwords.
func valueHosts(name, value string) []string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return nil
	}
	items := strings.Split(value, ",")
	if _, ok := afterScheme(items[0]); ok {
		var out []string
		rest := ""
		for _, item := range items {
			if r, ok := afterScheme(item); ok {
				out = append(out, urlHosts(rest)...)
				rest = r
			} else {
				rest += "," + item // a host list, or a comma in the password or the path
			}
		}
		return append(out, urlHosts(rest)...)
	}
	var out []string
	for _, item := range items {
		if h, port, ok := hostPort(strings.TrimSpace(item)); ok && port {
			out = append(out, h)
		}
	}
	if len(out) == 0 && len(items) == 1 {
		upper := strings.ToUpper(name)
		if h, port, ok := hostPort(value); ok && !port && slices.ContainsFunc(hostSuffixes, func(s string) bool { return strings.HasSuffix(upper, s) }) {
			return []string{h}
		}
	}
	return out
}

// afterScheme returns what follows "scheme://" when s starts with one. A colon
// is part of the scheme ("jdbc:postgresql://").
func afterScheme(s string) (string, bool) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(s), "://")
	if !ok || scheme == "" || scheme[0] < 'a' || scheme[0] > 'z' || strings.Trim(scheme, "abcdefghijklmnopqrstuvwxyz0123456789+.-:") != "" {
		return "", false
	}
	return rest, true
}

// urlHosts returns the hosts of what follows "scheme://".
func urlHosts(rest string) []string {
	authority := func(s string) string {
		if i := strings.IndexAny(s, "/?#"); i >= 0 {
			return s[:i]
		}
		return s
	}
	a := authority(rest)
	if hosts, ok := hostList(a[strings.LastIndexByte(a, '@')+1:]); ok {
		return hosts
	}
	// A password with an unescaped / ? or # ends the authority too early: the
	// host then follows the last @.
	if i := strings.LastIndexByte(rest, '@'); i >= 0 {
		if hosts, ok := hostList(authority(rest[i+1:])); ok {
			return hosts
		}
	}
	return nil
}

// hostList reads host[:port][,host[:port]]; ok only when every item is one.
func hostList(s string) ([]string, bool) {
	var out []string
	for _, item := range strings.Split(s, ",") {
		h, _, ok := hostPort(strings.TrimSpace(item))
		if !ok {
			return nil, false
		}
		out = append(out, h)
	}
	return out, true
}

// hostPort reads a lower-case host with an optional port of digits.
func hostPort(s string) (host string, port, ok bool) {
	host, p, port := strings.Cut(s, ":")
	if host == "" || strings.Trim(host, "abcdefghijklmnopqrstuvwxyz0123456789._-") != "" {
		return "", false, false
	}
	if port && (p == "" || strings.Trim(p, "0123456789") != "") {
		return "", false, false
	}
	return host, port, true
}
