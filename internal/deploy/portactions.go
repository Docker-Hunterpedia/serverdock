package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The actions of the public ports of apps (plan 0043, D). A managed database is opened by
// databases.open_access only (step D4), never here.

const (
	portApplyBound = 20 * time.Second
	portLockWait   = 2 * time.Second
)

// PortRefIn names one forwarded port of a service.
type PortRefIn struct {
	Service    string `json:"service" doc:"<project>/<service>"`
	Proto      string `json:"proto" doc:"tcp or udp"`
	PublicPort int    `json:"public_port" doc:"1024 to 65535"`
}

// Validate implements actions.Validator.
func (in PortRefIn) Validate() error {
	if _, _, err := splitRef(in.Service); err != nil {
		return err
	}
	if in.Proto != "tcp" && in.Proto != "udp" {
		return errors.New("proto is tcp or udp")
	}
	if in.PublicPort < 1024 || in.PublicPort > 65535 {
		return errors.New("public_port is 1024 to 65535")
	}
	return nil
}

func (in PortRefIn) target() string {
	return fmt.Sprintf("%s %s/%d", in.Service, in.Proto, in.PublicPort)
}

// PortSetIn is the input of ports.set.
type PortSetIn struct {
	Service       string   `json:"service" doc:"<project>/<service>"`
	Proto         string   `json:"proto" doc:"tcp or udp"`
	PublicPort    int      `json:"public_port" doc:"1024 to 65535, never a port ServerDock or SSH uses"`
	ContainerPort int      `json:"container_port" doc:"the port the app listens on; not its web port over TCP"`
	Allow         []string `json:"allow,omitempty" doc:"address ranges that may connect, at most 50"`
	Public        bool     `json:"public,omitempty" doc:"true opens the port to everyone on the internet; give this or allow"`
}

func (in PortSetIn) ref() PortRefIn {
	return PortRefIn{Service: in.Service, Proto: in.Proto, PublicPort: in.PublicPort}
}

// Validate implements actions.Validator.
func (in PortSetIn) Validate() error {
	if err := in.ref().Validate(); err != nil {
		return err
	}
	if in.ContainerPort < 1 || in.ContainerPort > 65535 {
		return errors.New("container_port is 1 to 65535")
	}
	if in.Public == (len(in.Allow) > 0) {
		return errors.New("give either a list of addresses in allow, or public:true to open the port to everyone")
	}
	_, err := portRanges(in.Allow)
	return err
}

// errEveryone refuses a list that is everyone in other words: "public" says that.
var errEveryone = errors.New("allow: these ranges are everyone; choose Everyone on the internet (public: true) instead of a list")

// portRanges reads an allowlist: ranges or single addresses, never everyone, not as one
// range and not as several that add up to it.
func portRanges(list []string) ([]string, error) {
	if len(list) > 50 {
		return nil, errors.New("at most 50 address ranges")
	}
	out := []string{}
	for _, s := range list {
		p, err := netip.ParsePrefix(s)
		if a, aerr := netip.ParseAddr(s); aerr == nil {
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		switch {
		case err != nil || p.Addr().Is4In6() || p.Addr().Zone() != "":
			return nil, fmt.Errorf("allow: %q is not an address or a range", truncate(s, 60))
		case p.Bits() == 0:
			return nil, errEveryone
		}
		out = append(out, p.Masked().String())
	}
	// What cannot send from the internet is not somebody left out.
	rest := append(slices.Clone(out), neverPublic...)
	if coversAll(rest, netip.IPv4Unspecified()) || coversAll(rest, netip.IPv6Unspecified()) {
		return nil, errEveryone
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// neverPublic are the ranges no sender on the internet has: the special-purpose ones of
// RFC 6890 and multicast and above for IPv4, and for IPv6 all outside global unicast,
// 2000::/3, and its unassigned half 3000::/4.
var neverPublic = []string{
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
	"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24",
	"203.0.113.0/24", "224.0.0.0/3",
	"::/3", "3000::/4", "4000::/2", "8000::/1",
}

// coversAll reports that the masked ranges of the family of zero leave no address out.
func coversAll(ranges []string, zero netip.Addr) bool {
	var of []netip.Prefix
	for _, s := range ranges {
		if p := netip.MustParsePrefix(s); p.Addr().Is4() == zero.Is4() {
			of = append(of, p)
		}
	}
	slices.SortFunc(of, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	next := zero // the lowest address not yet covered
	for _, p := range of {
		if next.Less(p.Addr()) {
			return false
		}
		last := p.Addr().AsSlice()
		for i := p.Bits(); i < len(last)*8; i++ {
			last[i/8] |= 0x80 >> (i % 8)
		}
		end, _ := netip.AddrFromSlice(last)
		if !end.Less(next) {
			if next = end.Next(); !next.IsValid() {
				return true
			}
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// PortOut is one public port as it is now.
type PortOut struct {
	Service       string   `json:"service"`
	Proto         string   `json:"proto"`
	PublicPort    int      `json:"public_port"`
	ContainerPort int      `json:"container_port"`
	Allow         []string `json:"allow"`
	Public        bool     `json:"public"`
	State         string   `json:"state" doc:"open (the listener accepts), closed, held (closed since a state restore), checking (a database, before it opens) or unknown (the server could not be asked)"`
	Reason        string   `json:"reason,omitempty" doc:"why it is not open"`
	// Removed is set for a port that is no longer saved and is not confirmed closed.
	Removed bool `json:"removed,omitempty" doc:"removed, and the server has not confirmed that it is closed: it can still be reachable"`
	// Database is set for access to a database from outside.
	Database *PortDatabaseOut `json:"database,omitempty"`
}

// PortDatabaseOut is how to connect to an opened database.
type PortDatabaseOut struct {
	Engine   string   `json:"engine"`
	Names    []string `json:"names" doc:"the names of its certificate; connect to one of them"`
	User     string   `json:"user,omitempty"`
	DBName   string   `json:"db_name,omitempty"`
	Password string   `json:"password_variable" doc:"the secret variable of the database service that holds the password"`
	URL      string   `json:"url" doc:"the connection string with the password left as <password>"`
	CAUsage  string   `json:"ca_usage" doc:"how this engine's client is given the CA file (databases.access_ca)"`
}

// PortsOut is the output of ports.list.
type PortsOut struct {
	Ports    []PortOut `json:"ports"`
	Answered bool      `json:"answered" doc:"the server said what its ports do now; false: a port removed lately may still be open and not be listed"`
}

// PortChangeOut answers ports.set, ports.close and ports.confirm.
type PortChangeOut struct {
	Port    PortOut `json:"port"`
	Applied bool    `json:"applied" doc:"the server confirmed the change"`
	Notice  string  `json:"notice,omitempty"`
}

// PortActivityOut is the output of ports.activity: kept in memory since the last start.
type PortActivityOut struct {
	Active  int                 `json:"active"`
	Counts  map[string]uint64   `json:"counts"`
	Dropped uint64              `json:"dropped" doc:"datagrams over 4 KiB or that could not be sent"`
	Last    []agentops.PortSeen `json:"last"`
}

// PortsListIn selects the ports of one service, or all.
type PortsListIn struct {
	Service string `json:"service,omitempty" doc:"<project>/<service>; empty: all"`
}

// Validate implements actions.Validator.
func (in PortsListIn) Validate() error {
	if in.Service == "" {
		return nil
	}
	_, _, err := splitRef(in.Service)
	return err
}

// registerPortActions registers ports.list, ports.set, ports.close, ports.confirm and
// ports.activity.
func registerPortActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[PortsListIn, PortsOut]{
		Name: "ports.list", Summary: "The public TCP and UDP ports of apps and whether each is open now.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in PortsListIn) (PortsOut, error) {
			out, answered, err := d.ports(ctx, in.Service)
			return PortsOut{Ports: out, Answered: answered}, err
		},
	})
	actions.Register(r, actions.Def[PortSetIn, PortChangeOut]{
		Name: "ports.set", Summary: "Open or change a public TCP or UDP port of an app: its traffic goes to the app without the proxy, its logins or protection. Give allow, or public:true for everyone. Every deploy of the app cuts the open connections of the port. Applies now; setting the same again tries a failed port again.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: func(in PortSetIn) string {
			return fmt.Sprintf("%s to=%d ranges=%d public=%t", in.ref().target(), in.ContainerPort, len(in.Allow), in.Public)
		},
		Execute: func(ctx context.Context, c actions.Call, in PortSetIn) (PortChangeOut, error) {
			return d.setPort(ctx, c, in)
		},
	})
	actions.Register(r, actions.Def[PortRefIn, PortChangeOut]{
		Name: "ports.close", Summary: "Close a public port and remove it. Its connections are cut.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Target: PortRefIn.target,
		Execute: func(ctx context.Context, _ actions.Call, in PortRefIn) (PortChangeOut, error) {
			return d.closePort(ctx, in)
		},
	})
	actions.Register(r, actions.Def[PortRefIn, PortChangeOut]{
		Name: "ports.confirm", Summary: "Open again a port that is held since a state restore. A signed-in admin only.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, Target: PortRefIn.target,
		Execute: func(ctx context.Context, _ actions.Call, in PortRefIn) (PortChangeOut, error) {
			return d.confirmPort(ctx, in)
		},
	})
	actions.Register(r, actions.Def[PortRefIn, PortActivityOut]{
		Name: "ports.activity", Summary: "Who tried a public port lately and what happened.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Execute: func(ctx context.Context, _ actions.Call, in PortRefIn) (PortActivityOut, error) {
			return d.portActivity(ctx, in)
		},
	})
}

// ports reads the saved forwards and asks the agent what each does now: a port is "open"
// only on the agent's word, to whom the agent says, and one the agent still holds after
// it was removed is listed until it is closed. A database's removed port is listed as long
// as its close is not confirmed, also when the server cannot be asked. answered is false
// when it could not.
func (d *svcDeps) ports(ctx context.Context, service string) (list []PortOut, answered bool, err error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT p.name || '/' || s.name, f.proto, f.public_port, f.container_port, f.allow_json, f.public, f.held, f.mode, f.names_json, s.id
		FROM port_forwards f JOIN services s ON s.id = f.service_id JOIN projects p ON p.id = s.project_id
		ORDER BY f.proto, f.public_port`)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	all := []PortOut{}
	var held, database []bool
	var names []string
	var ids []int64
	saved := map[portName]bool{}
	for rows.Next() {
		var x PortOut
		var allow, mode string
		var h bool
		var certNames string
		var id int64
		if err := rows.Scan(&x.Service, &x.Proto, &x.PublicPort, &x.ContainerPort, &allow, &x.Public, &h, &mode, &certNames, &id); err != nil {
			return nil, false, err
		}
		if err := json.Unmarshal([]byte(allow), &x.Allow); err != nil {
			return nil, false, err
		}
		saved[portName{x.Proto, x.PublicPort}] = true
		all, held, database = append(all, x), append(held, h), append(database, mode != "plain")
		names, ids = append(names, certNames), append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	rows.Close()
	for i := range all {
		if database[i] {
			if all[i].Database, err = d.portDatabase(ctx, ids[i], names[i], all[i].PublicPort); err != nil {
				return nil, false, err
			}
		}
	}
	now, serr := d.portStates(ctx)
	out := []PortOut{}
	for i := range all {
		x := all[i]
		if service != "" && x.Service != service {
			continue
		}
		name := portName{x.Proto, x.PublicPort}
		s, known := now.states[name]
		open := known && s.State == agentops.PortOpen
		switch {
		case open && (held[i] || database[i] && now.why[name] != ""):
			x.State, x.Reason = "open", "being closed: the server has not confirmed it yet"
		case held[i]:
			x.State, x.Reason = "held", "closed since the state was restored, until an admin confirms it"
		case errors.Is(serr, ErrRoutesNotReady):
			x.State, x.Reason = "closed", "the containers have not been listed yet since the start"
		case errors.Is(serr, errPortsBusy):
			x.State, x.Reason = "unknown", "being changed now; look again in a moment"
		case serr != nil:
			x.State, x.Reason = "unknown", "the server could not be asked"
		case open && (s.Public != x.Public || !slices.Equal(s.Allow, x.Allow)):
			x.State, x.Reason = "open", "not applied yet: still open to "+whoMay(s.Public, s.Allow)
		case open && now.unconfirmed:
			x.State, x.Reason = "open", "the last change is not confirmed"
		case open:
			x.State = "open"
		case known && s.State == agentops.PortFailed:
			x.State, x.Reason = "closed", "the port could not be opened ("+s.Error+"); another program may hold it"
		case database[i] && now.checking[name]:
			x.State, x.Reason = "checking", "the database is being checked before the port opens"
		case known && s.State == agentops.PortRefused:
			x.State, x.Reason = "closed", s.Error
		case now.why[name] != "":
			x.State, x.Reason = "closed", now.why[name]
		default:
			x.State, x.Reason = "closed", "the change has not been applied yet"
		}
		out = append(out, x)
	}
	for name, s := range now.states {
		if saved[name] || s.State != agentops.PortOpen {
			continue
		}
		x := PortOut{Proto: name.proto, PublicPort: name.port, Public: s.Public, Allow: append([]string{}, s.Allow...), State: "open", Removed: true,
			Reason: "being closed: removed, but the server has not confirmed it; open to " + whoMay(s.Public, s.Allow)}
		err := d.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, s.Service).Scan(&x.Service)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, false, err
		}
		if service == "" || x.Service == service {
			out = append(out, x)
		}
	}
	if out, err = d.closingDatabases(ctx, service, out); err != nil {
		return nil, false, err
	}
	slices.SortFunc(out, func(a, b PortOut) int {
		return cmp.Or(cmp.Compare(a.Proto, b.Proto), cmp.Compare(a.PublicPort, b.PublicPort))
	})
	return out, serr == nil, nil
}

// closingDatabases adds to list, or marks in it, each database whose removed port the
// server has not confirmed as closed.
func (d *svcDeps) closingDatabases(ctx context.Context, service string, list []PortOut) ([]PortOut, error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.id, p.name || '/' || s.name, CAST(m.value AS INTEGER) FROM meta m
		JOIN services s ON m.key = ? || s.id JOIN projects p ON p.id = s.project_id`, closingPrefix)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	var marks []PortOut
	for rows.Next() {
		x := PortOut{Proto: "tcp", Allow: []string{}, State: "unknown", Removed: true, Reason: "being closed: removed, but the server has not confirmed it"}
		var id int64
		if err := rows.Scan(&id, &x.Service, &x.PublicPort); err != nil {
			return nil, err
		}
		// Another app may have the number already: its entry says so, in every list.
		for i := range list {
			if p := &list[i]; p.Proto == x.Proto && p.PublicPort == x.PublicPort && p.Service != x.Service {
				p.Reason = strings.TrimPrefix(p.Reason+"; the last owner's close is not confirmed", "; ")
			}
		}
		if service == "" || x.Service == service {
			ids, marks = append(ids, id), append(marks, x)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i, x := range marks {
		database, err := d.portDatabase(ctx, ids[i], "[]", x.PublicPort)
		if err != nil {
			return nil, err
		}
		at := slices.IndexFunc(list, func(p PortOut) bool { return p.Proto == x.Proto && p.PublicPort == x.PublicPort })
		switch {
		case at < 0:
			x.Database = database
			list = append(list, x)
		case list[at].Service == x.Service && list[at].Database == nil:
			// The server still says that it holds it.
			list[at].Database = database
		}
	}
	return list, nil
}

func whoMay(public bool, allow []string) string {
	if public {
		return "everyone"
	}
	return strings.Join(allow, ", ")
}

// portNow is what the ports of this server do at this moment.
type portNow struct {
	states      map[portName]agentops.PortTrace
	why         map[portName]string // why a closed one has no target
	unconfirmed bool                // a change has no answer yet
	checking    map[portName]bool   // databases whose check is not finished
}

var errPortsBusy = errors.New("the public ports are being changed")

// portStates is what the agent says of each port, and why the closed ones have no target.
func (d *svcDeps) portStates(ctx context.Context) (portNow, error) {
	var now portNow
	r := d.Routes
	if r.ports.agent == nil || d.NoProxy {
		return now, errNoPorts
	}
	ctx, cancel := context.WithTimeout(ctx, portApplyBound)
	defer cancel()
	if !r.Ready() {
		return now, ErrRoutesNotReady
	}
	// A page does not hang for the length of a slow apply.
	lctx, lcancel := context.WithTimeout(ctx, portLockWait)
	defer lcancel()
	if err := r.acquire(lctx); err != nil {
		return now, errPortsBusy
	}
	replicas, err := replicaAddrs(ctx, r.db.R)
	if err == nil {
		r.replicas = replicas
		_, now.why, _, err = r.buildForwards(ctx)
		now.checking = map[portName]bool{}
		for _, st := range r.ports.db.state {
			if st.verdict == dbChecking {
				now.checking[portName{"tcp", st.port}] = true
			}
		}
	}
	now.unconfirmed = r.ports.unknown
	r.release()
	if err != nil {
		return now, err
	}
	list, err := r.ports.agent.PortsRead(ctx)
	if err != nil {
		return now, err
	}
	now.states = map[portName]agentops.PortTrace{}
	for _, t := range list {
		now.states[portName{t.Proto, t.Port}] = t
	}
	return now, nil
}

// portService is the service of a ports action, refused when it can have no public port.
func (d *svcDeps) portService(ctx context.Context, ref string) (svcRow, error) {
	if err := d.needProxy(); err != nil {
		return svcRow{}, err
	}
	cur, err := d.load(ctx, d.DB.R, ref)
	if err != nil {
		return svcRow{}, err
	}
	var remote, database bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT p.server_name IS NOT NULL,
		EXISTS (SELECT 1 FROM databases WHERE service_id = s.id) OR EXISTS (SELECT 1 FROM db_poolers WHERE service_id = s.id)
		FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, cur.id).Scan(&remote, &database); err != nil {
		return svcRow{}, err
	}
	switch {
	case remote:
		return svcRow{}, actions.Conflict("public ports are not available for apps on another server")
	case database:
		return svcRow{}, actions.Conflict("a managed database is opened with database access from outside, not as a port of an app")
	}
	// A site has no port; what cannot be read is not taken for an app.
	var static bool
	if err := d.DB.R.QueryRowContext(ctx, `SELECT static_json IS NOT NULL FROM services WHERE id = ?`, cur.id).Scan(&static); err != nil {
		return svcRow{}, err
	}
	if static {
		return svcRow{}, actions.Conflict("a static site has no port to open")
	}
	return cur, nil
}

func (d *svcDeps) setPort(ctx context.Context, c actions.Call, in PortSetIn) (PortChangeOut, error) {
	cur, err := d.portService(ctx, in.Service)
	if err != nil {
		return PortChangeOut{}, err
	}
	if err := policy.ValidatePublicPort(in.PublicPort, d.ReservedPorts...); err != nil {
		return PortChangeOut{}, actions.InvalidInput("%v", err)
	}
	if in.Proto == "tcp" && slices.Contains(sshPorts(os.DirFS("/")), in.PublicPort) {
		return PortChangeOut{}, actions.Conflict("port %d is the server's SSH port", in.PublicPort)
	}
	allow, err := portRanges(in.Allow)
	if err != nil {
		return PortChangeOut{}, actions.InvalidInput("%v", err)
	}
	list, err := json.Marshal(allow)
	if err != nil {
		return PortChangeOut{}, err
	}
	widened := false
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		var owner int64
		var id sql.NullInt64
		var held bool
		err := tx.QueryRowContext(ctx, `SELECT id, service_id, held FROM port_forwards WHERE proto = ? AND public_port = ?`, in.Proto, in.PublicPort).Scan(&id, &owner, &held)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return err
		case owner != cur.id:
			return actions.Conflict("%s port %d is already used by another app", in.Proto, in.PublicPort)
		case held:
			// For everybody: tokens come back with a restored state, and no automation
			// may open a port that a person has not confirmed.
			return actions.Conflict("%s port %d is held since the state was restored: confirm it first", in.Proto, in.PublicPort)
		}
		if in.Proto == "tcp" {
			var used bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE public_port = ?)`, in.PublicPort).Scan(&used); err != nil {
				return err
			}
			if used {
				return actions.Conflict("port %d is the public port of a service", in.PublicPort)
			}
			// The web port, saved or live, while the app has a web entry.
			var web bool
			if err := tx.QueryRowContext(ctx, `SELECT (s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains WHERE service_id = s.id))
				AND (s.container_port IS ?2 OR EXISTS (SELECT 1 FROM deploys d WHERE d.id = s.active_deploy_id AND json_valid(d.snapshot_json) AND json_extract(d.snapshot_json, '$.container_port') = ?2))
				FROM services s WHERE s.id = ?1`, cur.id, in.ContainerPort).Scan(&web); err != nil {
				return err
			}
			if web {
				return actions.Conflict("port %d is the app's web port: it is reached through its domain or public port, with its logins and protection", in.ContainerPort)
			}
		}
		var forwards, ranges int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(json_array_length(allow_json)), 0) FROM port_forwards WHERE id IS NOT ?`, id).Scan(&forwards, &ranges); err != nil {
			return err
		}
		if forwards+1 > agentops.MaxPortForwards || ranges+len(allow) > agentops.MaxPortRanges {
			return actions.Conflict("a server has at most %d public ports and %d address ranges in all", agentops.MaxPortForwards, agentops.MaxPortRanges)
		}
		if widened, err = widens(ctx, tx, id, in.ContainerPort, allow, in.Public); err != nil {
			return err
		}
		now := d.Now().Unix()
		if id.Valid {
			_, err = tx.ExecContext(ctx, `UPDATE port_forwards SET container_port = ?, allow_json = ?, public = ?, updated_at = ? WHERE id = ?`,
				in.ContainerPort, string(list), in.Public, now, id)
		} else {
			_, err = tx.ExecContext(ctx, `INSERT INTO port_forwards(service_id, proto, public_port, container_port, mode, allow_json, public, created_at, updated_at)
				VALUES (?, ?, ?, ?, 'plain', ?, ?, ?, ?)`, cur.id, in.Proto, in.PublicPort, in.ContainerPort, string(list), in.Public, now, now)
		}
		return portRefusal(err)
	})
	if err != nil {
		return PortChangeOut{}, err
	}
	// Told as soon as it is saved: from here on the port opens, whether or not the caller
	// waits for the answer. An opened port outlives the token that opened it.
	if widened && c.Actor.Kind() != actions.KindUser && d.Routes.PortAlerts != nil {
		d.Routes.PortAlerts.Raise(alerts.Alert{Key: openedByTokenKey(in.Proto, in.PublicPort), Kind: alerts.KindPortOpenedByToken,
			Event: true, Every: true, ServiceRef: in.Service,
			Title:  fmt.Sprintf("An API token opened %s port %d", in.Proto, in.PublicPort),
			Detail: fmt.Sprintf("Container port %d of %s is open to %s until the port is closed, also when the token is revoked.", in.ContainerPort, in.Service, whoMay(in.Public, allow))})
	}
	return d.applyPort(ctx, in.ref())
}

func openedByTokenKey(proto string, port int) string {
	return fmt.Sprintf("%s:%s:%d", alerts.KindPortOpenedByToken, proto, port)
}

// widens reports whether the saved forward id lets in more than it did: it is new, goes to
// another port of the app, or names addresses that no range it had holds.
func widens(ctx context.Context, q queryer, id sql.NullInt64, containerPort int, allow []string, public bool) (bool, error) {
	if !id.Valid {
		return true, nil
	}
	var port int
	var saved string
	var everyone bool
	if err := q.QueryRowContext(ctx, `SELECT container_port, allow_json, public FROM port_forwards WHERE id = ?`, id).Scan(&port, &saved, &everyone); err != nil {
		return false, err
	}
	var had []string
	if err := json.Unmarshal([]byte(saved), &had); err != nil {
		return false, err
	}
	if port != containerPort || public && !everyone {
		return true, nil
	}
	if everyone {
		return false, nil
	}
	return slices.ContainsFunc(allow, func(a string) bool {
		p := netip.MustParsePrefix(a) // portRanges made it
		return !slices.ContainsFunc(had, func(h string) bool {
			x, err := netip.ParsePrefix(h)
			return err == nil && x.Bits() <= p.Bits() && x.Contains(p.Addr())
		})
	}), nil
}

// applyPort sends the change and says what became of the port.
func (d *svcDeps) applyPort(ctx context.Context, ref PortRefIn) (PortChangeOut, error) {
	// The change is saved: a caller that hangs up neither stops it nor turns it into a
	// failure in the audit log.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*portApplyBound)
	defer cancel()
	d.ensureRoutes(ctx)
	actx, stop := context.WithTimeout(ctx, portApplyBound)
	defer stop()
	serr := d.Routes.SyncPorts(actx, true)
	out := PortChangeOut{Applied: serr == nil, Port: PortOut{Service: ref.Service, Proto: ref.Proto, PublicPort: ref.PublicPort, State: "closed", Allow: []string{}}}
	if serr != nil {
		out.Notice = "saved, but the server has not confirmed it; it is tried again by itself"
		d.Log.Warn("the public ports could not be applied", "err", serr.Error())
	}
	list, _, err := d.ports(ctx, ref.Service)
	if err != nil {
		return PortChangeOut{}, err
	}
	for _, p := range list {
		if p.Proto == ref.Proto && p.PublicPort == ref.PublicPort {
			out.Port = p
		}
	}
	return out, nil
}

func (d *svcDeps) closePort(ctx context.Context, in PortRefIn) (PortChangeOut, error) {
	cur, err := d.load(ctx, d.DB.R, in.Service)
	if err != nil {
		return PortChangeOut{}, err
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// Database access is closed by databases.close_access (and here too: closing is safe).
		var database bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ? AND proto = ? AND public_port = ? AND mode <> 'plain')`,
			cur.id, in.Proto, in.PublicPort).Scan(&database); err != nil {
			return err
		}
		if database {
			if err := markClosing(ctx, tx, cur.id, in.PublicPort); err != nil {
				return err
			}
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM port_forwards WHERE service_id = ? AND proto = ? AND public_port = ?`, cur.id, in.Proto, in.PublicPort)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return actions.NotFound("%s has no %s port %d", in.Service, in.Proto, in.PublicPort)
		}
		return nil
	})
	if err != nil {
		return PortChangeOut{}, err
	}
	if d.Routes.PortAlerts != nil {
		d.Routes.PortAlerts.Resolve(openedByTokenKey(in.Proto, in.PublicPort))
	}
	out, err := d.applyPort(ctx, in)
	if err == nil && !out.Applied && out.Port.State != "open" {
		out.Port.State, out.Notice = "unknown", "removed, but the server has not confirmed that the port is closed; it is tried again by itself, and a restart of ServerDock closes it"
	}
	return out, err
}

func (d *svcDeps) confirmPort(ctx context.Context, in PortRefIn) (PortChangeOut, error) {
	cur, err := d.portService(ctx, in.Service)
	if err != nil {
		return PortChangeOut{}, err
	}
	err = d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE port_forwards SET held = 0, updated_at = ? WHERE service_id = ? AND proto = ? AND public_port = ? AND mode = 'plain' AND held = 1`,
			d.Now().Unix(), cur.id, in.Proto, in.PublicPort)
		if err != nil {
			return portRefusal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return actions.NotFound("%s has no held %s port %d", in.Service, in.Proto, in.PublicPort)
		}
		return nil
	})
	if err != nil {
		return PortChangeOut{}, err
	}
	return d.applyPort(ctx, in)
}

func (d *svcDeps) portActivity(ctx context.Context, in PortRefIn) (PortActivityOut, error) {
	out := PortActivityOut{Counts: map[string]uint64{}, Last: []agentops.PortSeen{}}
	list, _, err := d.ports(ctx, in.Service)
	if err != nil {
		return out, err
	}
	if !slices.ContainsFunc(list, func(p PortOut) bool { return p.Proto == in.Proto && p.PublicPort == in.PublicPort }) {
		return out, actions.NotFound("%s has no %s port %d", in.Service, in.Proto, in.PublicPort)
	}
	now, err := d.portStates(ctx)
	if err != nil {
		return out, actions.Unavailable("the server could not be asked")
	}
	t := now.states[portName{in.Proto, in.PublicPort}]
	out.Active, out.Dropped = t.Active, t.Dropped
	if t.Counts != nil {
		out.Counts = t.Counts
	}
	if t.Last != nil {
		out.Last = t.Last
	}
	return out, nil
}

// sshPorts are the ports the SSH server's configuration names, 22 when it names none:
// ServerDock must not take SSH's port while sshd happens to be down. root is the file
// system from /; Include is followed as sshd does, relative to /etc/ssh.
func sshPorts(root fs.FS) []int {
	var out []int
	read := map[string]bool{}
	var file func(name string)
	file = func(name string) {
		if read[name] || len(read) >= 64 {
			return
		}
		read[name] = true
		b, err := fs.ReadFile(root, name)
		if err != nil || len(b) > 1<<20 {
			return
		}
		for line := range strings.Lines(string(b)) {
			// sshd takes "Port 22", "Port=22" and quoted values.
			f := strings.Fields(strings.NewReplacer("=", " ", `"`, "").Replace(line))
			if len(f) < 2 || strings.HasPrefix(f[0], "#") {
				continue
			}
			v := ""
			switch strings.ToLower(f[0]) {
			case "port":
				v = f[1]
			case "listenaddress":
				if at, err := netip.ParseAddrPort(f[1]); err == nil {
					v = strconv.Itoa(int(at.Port()))
				} else if host, port, ok := strings.Cut(f[1], ":"); ok && host != "" && !strings.Contains(port, ":") {
					v = port
				}
			case "include":
				for _, p := range f[1:] {
					if !strings.HasPrefix(p, "/") {
						p = "/etc/ssh/" + p
					}
					more, _ := fs.Glob(root, strings.TrimPrefix(p, "/"))
					for _, m := range more {
						file(m)
					}
				}
			}
			if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 65535 && !slices.Contains(out, n) {
				out = append(out, n)
			}
		}
	}
	file("etc/ssh/sshd_config")
	// Distributions include this folder; it is read also when that line was changed.
	more, _ := fs.Glob(root, "etc/ssh/sshd_config.d/*.conf")
	for _, m := range more {
		file(m)
	}
	if len(out) == 0 {
		out = []int{22}
	}
	return out
}

// portDatabase is how to connect to an opened database. It never holds the password.
func (d *svcDeps) portDatabase(ctx context.Context, service int64, names string, port int) (*PortDatabaseOut, error) {
	out := &PortDatabaseOut{}
	if err := json.Unmarshal([]byte(names), &out.Names); err != nil {
		return nil, err
	}
	creds, err := databaseCreds(ctx, d.DB, d.Box, service)
	if err != nil {
		if creds.engine == "" {
			return nil, err
		}
		out.Engine, out.CAUsage = creds.engine, caUsage(creds.engine)
		return out, nil // its variables cannot be read: the port is still listed
	}
	out.Engine, out.User, out.DBName, out.Password = creds.engine, creds.user, creds.dbName, creds.passVar
	out.CAUsage = caUsage(creds.engine)
	if len(out.Names) > 0 {
		out.URL = databaseURL(creds, net.JoinHostPort(out.Names[0], strconv.Itoa(port)))
	}
	return out, nil
}

// caUsage is how each engine's client is given the CA file. Checked against the real
// clients; none of them may be told to skip the check instead.
func caUsage(engine string) string {
	switch engine {
	case "postgres":
		return "The string names it (sslrootcert=serverdock-ca.pem): keep the file where the client runs, or put its full path there."
	case "mysql":
		return "MySQL has its own certificate authority: take the file of this database, again after a restore or an upgrade. The clients check it, not the server's name. The mysql command takes no connection string: use --ssl-mode=VERIFY_CA --ssl-ca=serverdock-mysql-ca.pem."
	case "redis":
		return "redis-cli needs --tls --cacert serverdock-ca.pem. redis-py reads the file from the string; other libraries take the CA file in their own TLS settings, so remove ssl_ca_certs from the string there."
	case "mongodb":
		return "The string names it (tlsCAFile=serverdock-ca.pem): keep the file where the client runs, or put its full path there."
	}
	return "The string cannot name it. Give clickhouse-client --config-file with a file that sets openSSL.client.caConfig to serverdock-ca.pem and verificationMode to strict."
}

// DatabaseURL is the connection string shown for an opened database; the password is never
// in it.
func DatabaseURL(engine, userName, dbName, at string) string {
	return databaseURL(dbCreds{engine: engine, user: userName, dbName: dbName}, at)
}

func databaseURL(c dbCreds, at string) string {
	user := url.PathEscape(c.user)
	switch c.engine {
	case "postgres":
		return "postgres://" + user + ":<password>@" + at + "/" + url.PathEscape(c.dbName) + "?sslmode=verify-full&sslrootcert=serverdock-ca.pem&require_auth=scram-sha-256"
	case "mysql":
		return "mysql://" + user + ":<password>@" + at + "/" + url.PathEscape(c.dbName) + "?ssl-mode=VERIFY_CA&ssl-ca=serverdock-mysql-ca.pem"
	case "redis":
		return "rediss://default:<password>@" + at + "?ssl_ca_certs=serverdock-ca.pem"
	case "mongodb":
		return "mongodb://" + user + ":<password>@" + at + "/?tls=true&tlsCAFile=serverdock-ca.pem&authSource=admin"
	}
	return "clickhouse://" + user + ":<password>@" + at + "/" + url.PathEscape(c.dbName) + "?secure"
}
