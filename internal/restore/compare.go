package restore

// What a restore would change, from the live database and the prepared copy of the backup
// (plan 0054 D4). Rows are matched by id and creation time. Names only, no values.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/shield"
)

// Count is one line of "what would change".
type Count struct {
	What   string `json:"what"`
	Now    int    `json:"now"`
	Backup int    `json:"backup"`
}

// Named is something with a sentence about it.
type Named struct {
	Name string `json:"name"`
	Why  string `json:"why,omitempty"`
}

// Comparison is the result shown before a restore.
type Comparison struct {
	OtherInstall  bool     `json:"other_install,omitempty"`
	Counts        []Count  `json:"counts"`
	AddedApps     []string `json:"added_apps" doc:"apps the backup does not know: they keep running outside ServerDock"`
	AddedProjects []string `json:"added_projects"`
	AddedServers  []string `json:"added_servers"`
	DeployedSince []string `json:"deployed_since" doc:"not reachable until deployed again"`
	DeletedSince  []string `json:"deleted_since" doc:"come back, stopped"`
	SignIn        []Named  `json:"sign_in" doc:"who can sign in afterwards, with the role"`
	ComeBack      []string `json:"come_back" doc:"people removed since who can sign in again"`
	Lost          []string `json:"lost_sign_in" doc:"people who can sign in now and cannot afterwards"`
	RoleChanges   []Named  `json:"role_changes"`
	Credentials   []string `json:"credentials" doc:"people whose password, authenticator, passkeys or recovery codes differ"`
	Revoked       []string `json:"revoked_servers"`
	Unchecked     []string `json:"unchecked_servers"`
	Opens         []Named  `json:"opens" doc:"apps that would be open to more people; restoring needs its own tick"`
	Panel         []string `json:"panel" doc:"how you reach the dashboard afterwards, when it differs"`
}

const appName = `p.name || '/' || s.name`
const appKey = `s.id || ' ' || s.created_at`

// pairs reads a two-column query into a map; a key that comes more than once collects the
// values, sorted. A table the schema does not have is an error: both databases are current.
func pairs(ctx context.Context, db *sql.DB, query string) (map[string]string, error) {
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	all := map[string][]string{}
	read := 0
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		// A prepared file must not be able to fill the server's memory with names.
		if read += len(k) + len(v); read > maxCompared {
			return nil, errTooMuch
		}
		all[k] = append(all[k], v)
	}
	out := map[string]string{}
	for k, v := range all {
		slices.Sort(v)
		out[k] = strings.Join(v, "\x00")
	}
	return out, rows.Err()
}

// maxCompared is how much one query of the comparison reads: far more than any install has.
const maxCompared = 16 << 20

var errTooMuch = errors.New("restore: the backup holds more names than a server can have")

var errTooLong = errors.New("restore: the backup holds a name longer than any server has")

// longNames asks, without reading them, whether the file holds a name or a rule that no
// server has: one value of a prepared file must not be able to end the server.
const longNames = `SELECT EXISTS (SELECT 1 FROM projects WHERE octet_length(name) > 1024)
	OR EXISTS (SELECT 1 FROM services WHERE octet_length(name) > 1024)
	OR EXISTS (SELECT 1 FROM servers WHERE octet_length(name) > 1024)
	OR EXISTS (SELECT 1 FROM users WHERE octet_length(username) > 1024)
	OR EXISTS (SELECT 1 FROM domains WHERE octet_length(name) > 1024)
	OR EXISTS (SELECT 1 FROM site_logins WHERE octet_length(username) > 1024 OR octet_length(password_hash) > 4096)
	OR EXISTS (SELECT 1 FROM guard_rules WHERE octet_length(match_json) > 1048576)
	OR EXISTS (SELECT 1 FROM meta WHERE octet_length(key) > 1024 OR octet_length(value) > 1048576)`

type both struct {
	ctx        context.Context
	live, back *sql.DB
	err        error
}

func (b *both) pairs(query string) (live, back map[string]string) {
	if b.err != nil {
		return nil, nil
	}
	live, err1 := pairs(b.ctx, b.live, query)
	back, err2 := pairs(b.ctx, b.back, query)
	b.err = errors.Join(err1, err2)
	return live, back
}

// onlyIn lists the names of the rows of a that b does not have, sorted.
func onlyIn(a, b map[string]string) []string {
	out := []string{}
	for k, name := range a {
		if _, ok := b[k]; !ok {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Compare reads both databases; back is the backup as a restore would leave it.
func Compare(ctx context.Context, live, back *sql.DB) (Comparison, error) {
	var long bool
	if err := back.QueryRowContext(ctx, longNames).Scan(&long); err != nil {
		return Comparison{}, err
	}
	if long {
		return Comparison{}, errTooLong
	}
	b := &both{ctx: ctx, live: live, back: back}
	c := Comparison{SignIn: []Named{}, RoleChanges: []Named{}, Opens: []Named{}, Panel: []string{}, ComeBack: []string{}, Credentials: []string{}, Lost: []string{}}

	nowID, thenID := b.pairs(`SELECT key, value FROM meta WHERE key = 'install_id'`)
	c.OtherInstall = b.err == nil && nowID["install_id"] != thenID["install_id"]

	nowApps, thenApps := b.pairs(`SELECT ` + appKey + `, ` + appName + ` FROM services s JOIN projects p ON p.id = s.project_id`)
	c.AddedApps, c.DeletedSince = onlyIn(nowApps, thenApps), onlyIn(thenApps, nowApps)
	nowProjects, thenProjects := b.pairs(`SELECT id || ' ' || created_at, name FROM projects`)
	c.AddedProjects = onlyIn(nowProjects, thenProjects)
	nowServers, thenServers := b.pairs(`SELECT lower(name) || ' ' || created_at, name FROM servers WHERE state = 'enrolled'`)
	c.AddedServers = onlyIn(nowServers, thenServers)

	nowDeploys, thenDeploys := b.pairs(`SELECT ` + appKey + `, COALESCE(s.active_deploy_id, 0) || ' ' || COALESCE(d.created_at, '')
		FROM services s LEFT JOIN deploys d ON d.id = s.active_deploy_id`)
	c.DeployedSince = []string{}
	for k, v := range nowDeploys {
		if then, ok := thenDeploys[k]; ok && then != v {
			c.DeployedSince = append(c.DeployedSince, nowApps[k])
		}
	}
	slices.Sort(c.DeployedSince)

	nowDomains, thenDomains := b.pairs(`SELECT name, name FROM domains WHERE kind = 'app'`)
	nowPeople, thenPeople := b.pairs(`SELECT lower(username), username FROM users WHERE removed_at IS NULL`)
	c.Counts = []Count{
		{"Projects", len(nowProjects), len(thenProjects)},
		{"Apps", len(nowApps), len(thenApps)},
		{"Domains", len(nowDomains), len(thenDomains)},
		{"People", len(nowPeople), len(thenPeople)},
	}

	const canSignIn = ` FROM users WHERE password_hash IS NOT NULL AND totp_confirmed_at IS NOT NULL AND removed_at IS NULL`
	nowSign, thenSign := b.pairs(`SELECT username, scope` + canSignIn)
	for name, role := range thenSign {
		c.SignIn = append(c.SignIn, Named{name, role})
		before, ok := nowSign[name]
		switch {
		case !ok:
			c.ComeBack = append(c.ComeBack, name)
		case before != role:
			c.RoleChanges = append(c.RoleChanges, Named{name, before + " now, " + role + " after"})
		}
	}
	for name := range nowSign {
		if _, ok := thenSign[name]; !ok {
			c.Lost = append(c.Lost, name)
		}
	}
	slices.Sort(c.Lost)
	byName := func(x, y Named) int { return strings.Compare(x.Name, y.Name) }
	slices.SortFunc(c.SignIn, byName)
	slices.SortFunc(c.RoleChanges, byName)
	slices.Sort(c.ComeBack)
	differ := map[string]bool{}
	for _, q := range []string{
		`SELECT username, COALESCE(password_hash, '') || ' ' || COALESCE(hex(totp_seed), '')` + canSignIn,
		`SELECT u.username, hex(k.credential_id) FROM passkeys k JOIN users u ON u.id = k.user_id WHERE u.removed_at IS NULL`,
		`SELECT u.username, hex(r.hash) || ' ' || (r.used_at IS NOT NULL) FROM recovery_codes r JOIN users u ON u.id = r.user_id WHERE u.removed_at IS NULL`,
	} {
		now, then := b.pairs(q)
		for name := range thenSign {
			if _, ok := nowSign[name]; ok && now[name] != then[name] {
				differ[name] = true
			}
		}
	}
	for name := range differ {
		c.Credentials = append(c.Credentials, name)
	}
	slices.Sort(c.Credentials)

	c.opens(b, nowApps, thenApps)

	nowPanel, thenPanel := b.pairs(`SELECT 'domain', name FROM domains WHERE kind = 'panel'`)
	if nowPanel["domain"] != thenPanel["domain"] {
		if thenPanel["domain"] == "" {
			c.Panel = append(c.Panel, "The dashboard has no domain afterwards: sign in at the server's address.")
		} else {
			c.Panel = append(c.Panel, "You sign in at "+strings.ReplaceAll(thenPanel["domain"], "\x00", ", ")+".")
		}
	}
	nowList, thenList := b.pairs(`SELECT key, value FROM meta WHERE key = '` + shield.MetaPanelAccess + `'`)
	if ranges(nowList[shield.MetaPanelAccess]) != ranges(thenList[shield.MetaPanelAccess]) {
		if r := ranges(thenList[shield.MetaPanelAccess]); r == "" {
			c.Panel = append(c.Panel, "The dashboard is open to every address afterwards.")
		} else {
			c.Panel = append(c.Panel, "Only these addresses reach the dashboard afterwards: "+r+".")
		}
	}
	return c, b.err
}

// ranges is the active allowlist as one line.
func ranges(raw string) string {
	var st shield.AccessState
	if raw == "" || json.Unmarshal([]byte(raw), &st) != nil {
		return ""
	}
	out := make([]string, 0, len(st.Active))
	for _, e := range st.Active {
		out = append(out, e.CIDR)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// opens names the apps that more people could reach afterwards. When in doubt it names one:
// any change of an "only these" rule counts.
func (c *Comparison) opens(b *both, nowApps, thenApps map[string]string) {
	why := map[string][]string{}
	add := func(app, reason string) {
		if !slices.Contains(why[app], reason) {
			why[app] = append(why[app], reason)
		}
	}
	shared := func(yield func(string, string)) {
		for k, name := range nowApps {
			if _, ok := thenApps[k]; ok {
				yield(k, name)
			}
		}
	}
	logins, oldLogins := b.pairs(`SELECT ` + appKey + `, lower(l.username) FROM site_logins l JOIN services s ON s.id = l.service_id`)
	cf, oldCF := b.pairs(`SELECT ` + appKey + `, 'on' FROM app_guard g JOIN services s ON s.id = g.service_id WHERE g.enabled = 1 AND g.cloudflare_only = 1`)
	// A rule counts where it is in force: the app's protection is on and it has not ended. The
	// rules for all apps have no app of their own.
	const inForce = ` FROM guard_rules r LEFT JOIN services s ON s.id = r.service_id LEFT JOIN app_guard x ON x.service_id = r.service_id
		WHERE r.state = 'on' AND (r.until IS NULL OR r.until > unixepoch()) AND (r.service_id IS NULL OR ifnull(x.enabled, 1) = 1) AND r.action = `
	const ruleKey = `SELECT CASE WHEN r.service_id IS NULL THEN '' ELSE ` + appKey + ` END, r.match_json`
	only, oldOnly := b.pairs(ruleKey + inForce + `'only'`)
	allow, oldAllow := b.pairs(ruleKey + inForce + `'allow'`)
	// A site login whose password was changed: the old one works again.
	passwords, oldPasswords := b.pairs(`SELECT ` + appKey + ` || ' ' || lower(l.username), l.password_hash FROM site_logins l JOIN services s ON s.id = l.service_id`)
	rules := func(k, name string) {
		if only[k] != "" && only[k] != oldOnly[k] {
			add(name, "who may reach it (\"only these\") changes")
		}
		for _, m := range strings.Split(oldAllow[k], "\x00") {
			if m != "" && !slices.Contains(strings.Split(allow[k], "\x00"), m) {
				add(name, "an allow rule that was removed applies again")
			}
		}
	}
	closed, oldClosed := b.pairs(`SELECT ` + appKey + `, 'on' FROM services s WHERE s.maintenance = 1`)
	rules("", "all apps")
	shared(func(k, name string) {
		if closed[k] != "" && oldClosed[k] == "" {
			add(name, "is no longer in maintenance")
		}
		if logins[k] != "" {
			if oldLogins[k] == "" {
				add(name, "has no site login afterwards")
			} else {
				for _, u := range strings.Split(oldLogins[k], "\x00") {
					if !slices.Contains(strings.Split(logins[k], "\x00"), u) {
						add(name, "a removed site login works again")
					}
				}
			}
		}
		if cf[k] != "" && oldCF[k] == "" {
			add(name, "is no longer only through Cloudflare")
		}
		for _, u := range strings.Split(logins[k], "\x00") {
			if key := k + " " + u; u != "" && oldPasswords[key] != "" && passwords[key] != oldPasswords[key] {
				add(name, "an earlier site login password works again")
			}
		}
		rules(k, name)
	})
	for app, reasons := range why {
		slices.Sort(reasons)
		c.Opens = append(c.Opens, Named{app, strings.Join(reasons, "; ")})
	}
	slices.SortFunc(c.Opens, func(x, y Named) int { return strings.Compare(x.Name, y.Name) })
}
