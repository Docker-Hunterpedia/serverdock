package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Per-project networks (plan 0005 step 9). Each project has one internal bridge,
// serverdock-<install id[:8]>-p<project id>, with its own /25 (projects.subnet), so
// the services of a project reach each other by name and no other project is on it.
// This file allocates the /25, checks that it still overlaps nothing, ensures the
// network through the agent and removes it. It has no goroutine and no timer.

// CodeProjectNet is the code of a permanent refusal of a project's network: no free
// range, or the project's range overlaps something on the host.
const CodeProjectNet = "project_net"

// projectBits is the size of a project's network (a /25: 125 addresses).
const projectBits = netpolicy.ProjectBits

// minPoolBits is the largest pool --project-pool accepts (a /16 holds 512 networks).
const minPoolBits = 16

// ParseProjectPool validates --project-pool: a canonical IPv4 CIDR from /16 to /25,
// wholly inside private space (RFC 1918 or 100.64.0.0/10).
func ParseProjectPool(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	switch {
	case err != nil || !p.Addr().Is4() || p.String() != s:
		return netip.Prefix{}, errors.New("must be a canonical IPv4 CIDR such as 10.250.0.0/16")
	case p.Masked() != p:
		return netip.Prefix{}, fmt.Errorf("host bits are set: did you mean %s", p.Masked())
	case p.Bits() < minPoolBits || p.Bits() > projectBits:
		return netip.Prefix{}, fmt.Errorf("the size must be /%d to /%d", minPoolBits, projectBits)
	case !inPrivateSpace(p):
		return netip.Prefix{}, errors.New("must be a private range: inside 10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16 or 100.64.0.0/10")
	}
	return p, nil
}

// ProjectNetOps is what ProjectNets asks of the agent: *agentops.Client.
type ProjectNetOps interface {
	ProjectNetworkEnsure(ctx context.Context, name, subnet string, project int64) (agentops.ProjectNetworkResult, error)
	NetworkRemove(ctx context.Context, name string) error
}

// avoidingNetOps is *agentops.Client's way to have an agent pick a range that is not one of
// the recorded ones.
type avoidingNetOps interface {
	ProjectNetworkEnsureAvoiding(ctx context.Context, name string, project int64, avoid []string) (agentops.ProjectNetworkResult, error)
}

// ProjectNetsConfig configures ProjectNets.
type ProjectNetsConfig struct {
	DB       *store.Store
	Instance string
	Ops      ProjectNetOps
	// Docker lists the Docker networks (*dockerapi.Client: the control plane's direct
	// connection, as for the app subnet).
	Docker DockerNetworks
	// Host lists the host's ranges, skipping the named bridge interface. Nil means HostNetworks.
	Host func(excludeIface string) ([]Used, error)
	// Pool is where new networks are allocated (--project-pool). Zero means DefaultPool.
	// It applies to allocations only: a project keeps the range it has.
	Pool netip.Prefix
	Log  *slog.Logger
	// Made, when set, is told that a project's network is there: the public ports are
	// sent again, so that the agent reads the networks anew (plan 0043).
	Made func(context.Context)
	// Remote is true for an enrolled server's project networks (plan 0031 D3, D6 item 2): the
	// agent there picks each /25 itself, so the hub sends none the first time and records the
	// one the agent reports. Docker and Host are not used.
	Remote bool
	// Avoid: the server's agent takes the recorded ranges to keep clear of (networks/1).
	Avoid bool
}

// ProjectNets owns the per-project networks.
type ProjectNets struct {
	cfg ProjectNetsConfig
	// ensuring lets one Ensure of a project at a time look at Docker's networks and the host's
	// ranges and create the network. Without it a deploy can list the networks, another service
	// of the same project create the network, and the first take the new bridge for somebody else's.
	ensuring ServiceLocks // by project id
}

// NewProjectNets returns a ProjectNets; it panics on a missing dependency (a wiring bug).
func NewProjectNets(cfg ProjectNetsConfig) *ProjectNets {
	if cfg.DB == nil || cfg.Ops == nil || (cfg.Docker == nil && !cfg.Remote) || len(cfg.Instance) < 8 {
		panic("deploy: NewProjectNets needs a database, ops, Docker and the install id")
	}
	if cfg.Host == nil {
		cfg.Host = HostNetworks
	}
	if !cfg.Pool.IsValid() {
		cfg.Pool = netip.MustParsePrefix(DefaultPool)
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &ProjectNets{cfg: cfg, ensuring: ServiceLocks{kind: lockNetwork}}
}

// Name is the Docker name of a project's network.
func (p *ProjectNets) Name(project int64) string {
	return policy.ProjectNetworkName(p.cfg.Instance, project)
}

// Pool is the range new networks are allocated from.
func (p *ProjectNets) Pool() netip.Prefix { return p.cfg.Pool }

func (p *ProjectNets) projectName(ctx context.Context, project int64) string {
	var n string
	if err := p.cfg.DB.R.QueryRowContext(ctx, `SELECT name FROM projects WHERE id = ?`, project).Scan(&n); err != nil {
		return strconv.FormatInt(project, 10)
	}
	return n
}

// Ensure makes sure the project has its /25 (the first free one of the pool, chosen
// once), that the range still overlaps nothing, and that the network exists with it.
// It returns the range. Failures: *Error with CodeDocker (Docker did not answer:
// transient), *Error with CodeProjectNet (no free range, an overlap: this project
// only), or the agent's error from project_network_ensure (a foreign network, another
// range, a refused option).
func (p *ProjectNets) Ensure(ctx context.Context, project int64) (netip.Prefix, error) {
	if p.cfg.Remote {
		return p.ensureRemote(ctx, project)
	}
	unlock, err := p.ensuring.Lock(ctx, project)
	if err != nil {
		return netip.Prefix{}, err
	}
	defer unlock()
	subnet, err := p.subnetOf(ctx, project)
	if err != nil {
		return netip.Prefix{}, err
	}
	nets, err := p.cfg.Docker.NetworkSubnets(ctx)
	if err != nil {
		return netip.Prefix{}, dockerNetErr(err)
	}
	if subnet, err = p.keepOwnRange(ctx, project, subnet, nets); err != nil {
		return netip.Prefix{}, err
	}
	if err := p.overlap(ctx, project, subnet, nets); err != nil {
		// A range that something else took BEFORE this project's network was ever created
		// (another install that allocated at the same moment, say) leaves the project with a
		// range it can never use. If its own network is not among Docker's, it holds nothing:
		// the range is cleared and chosen again, once. When the network exists the refusal
		// stands (running apps are on it).
		own := false
		for _, n := range nets {
			if n.Name == p.Name(project) {
				own = true
			}
		}
		var oe *Error
		if own || !errors.As(err, &oe) || oe.Code != CodeProjectNet {
			return netip.Prefix{}, err
		}
		if uerr := p.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, e := tx.ExecContext(ctx, `UPDATE projects SET subnet = NULL WHERE id = ? AND subnet = ?`, project, subnet.String())
			return e
		}); uerr != nil {
			return netip.Prefix{}, err
		}
		p.cfg.Log.Warn("a project's range was taken before its network was created; a new range is chosen", "project", project, "range", subnet.String())
		if subnet, err = p.subnetOf(ctx, project); err != nil {
			return netip.Prefix{}, err
		}
		if nets, err = p.cfg.Docker.NetworkSubnets(ctx); err != nil {
			return netip.Prefix{}, dockerNetErr(err)
		}
		if subnet, err = p.keepOwnRange(ctx, project, subnet, nets); err != nil {
			return netip.Prefix{}, err
		}
		if err := p.overlap(ctx, project, subnet, nets); err != nil {
			return netip.Prefix{}, err
		}
	}
	if _, err := p.cfg.Ops.ProjectNetworkEnsure(ctx, p.Name(project), subnet.String(), project); err != nil {
		return netip.Prefix{}, err
	}
	if p.cfg.Made != nil {
		p.cfg.Made(ctx)
	}
	return subnet, nil
}

// keepOwnRange believes the project's network when it is there: if it has another range than the
// recorded one, the network's is recorded. A create that timed out for ServerDock and that Docker
// finished later leaves the two apart, and a network's range cannot be changed. The agent checks
// the network's labels and settings again afterwards.
func (p *ProjectNets) keepOwnRange(ctx context.Context, project int64, recorded netip.Prefix, nets []dockerapi.NetworkSubnet) (netip.Prefix, error) {
	for _, n := range nets {
		if id, ok := p.ours(n); !ok || id != project || len(n.Subnets) != 1 || n.Subnets[0] == recorded {
			continue
		}
		has, err := parseProjectSubnet(n.Subnets[0].String())
		if err != nil {
			return recorded, nil // not one ServerDock makes: the agent refuses it by name
		}
		if err := p.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE projects SET subnet = ? WHERE id = ?`, has.String(), project)
			return err
		}); isUnique(err) {
			return netip.Prefix{}, &Error{Code: CodeProjectNet, Msg: fmt.Sprintf("the network of project %s has the range %s, which is recorded for another project that has no network yet: deploy an app of that project, then this one again", p.projectName(ctx, project), has)}
		} else if err != nil {
			return netip.Prefix{}, err
		}
		p.cfg.Log.Warn("a project's network has another range than the recorded one; the network's is kept", "project", project, "recorded", recorded.String(), "range", has.String())
		return has, nil
	}
	return recorded, nil
}

// ours reports whether a Docker network is one of this install's project networks, and which
// project's: its name is exactly serverdock-<id8>-p<N>, it carries the managed and instance
// labels, and serverdock.project is the canonical decimal N.
func (p *ProjectNets) ours(n dockerapi.NetworkSubnet) (project int64, ok bool) {
	project, ok = policy.ParseProjectNetworkName(p.cfg.Instance, n.Name)
	return project, ok && !n.LabelsDropped && n.Labels[agentops.LabelManaged] == "1" &&
		n.Labels[agentops.LabelInstance] == p.cfg.Instance && n.Labels[agentops.LabelProject] == strconv.FormatInt(project, 10)
}

// ensureRemote is Ensure on an enrolled server: the recorded /25, or none the first time, and the
// agent's answer recorded. A range the agent reports that the unique index (per server) refuses
// is returned as an error rather than guessed.
func (p *ProjectNets) ensureRemote(ctx context.Context, project int64) (netip.Prefix, error) {
	var cur sql.NullString
	err := p.cfg.DB.R.QueryRowContext(ctx, `SELECT subnet FROM projects WHERE id = ?`, project).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return netip.Prefix{}, &Error{Code: CodeProjectNet, Msg: "the project no longer exists"}
	}
	if err != nil {
		return netip.Prefix{}, err
	}
	want := ""
	if cur.Valid {
		pr, err := parseProjectSubnet(cur.String)
		if err != nil {
			return netip.Prefix{}, err
		}
		want = pr.String()
	}
	var res agentops.ProjectNetworkResult
	if o, ok := p.cfg.Ops.(avoidingNetOps); ok && p.cfg.Avoid && want == "" {
		var avoid []string
		var server sql.NullString
		if err = p.cfg.DB.R.QueryRowContext(ctx, `SELECT server_name FROM projects WHERE id = ?`, project).Scan(&server); err == nil {
			if avoid, err = recordedRanges(ctx, p.cfg.DB, server.String); err == nil {
				res, err = o.ProjectNetworkEnsureAvoiding(ctx, p.Name(project), project, avoid)
			}
		}
	} else {
		res, err = p.cfg.Ops.ProjectNetworkEnsure(ctx, p.Name(project), want, project)
	}
	if err != nil {
		return netip.Prefix{}, err
	}
	got, err := parseProjectSubnet(res.Subnet)
	if err != nil {
		return netip.Prefix{}, err
	}
	if want != "" {
		if got.String() != want {
			return netip.Prefix{}, &Error{Code: CodeProjectNet, Msg: fmt.Sprintf("the server reports the range %s for this project's network, but %s is recorded", got, agentCleanShort(want))}
		}
		return got, nil
	}
	if err := p.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE projects SET subnet = ? WHERE id = ? AND subnet IS NULL`, got.String(), project)
		return err
	}); err != nil {
		return netip.Prefix{}, err
	}
	return got, nil
}

func dockerNetErr(err error) error {
	return &Error{Code: CodeDocker, Msg: "Docker could not list its networks: " + err.Error(), Retryable: true, Err: err}
}

// subnetOf returns the project's recorded /25, choosing and recording it first if
// this is the project's first use.
func (p *ProjectNets) subnetOf(ctx context.Context, project int64) (netip.Prefix, error) {
	for attempt := 0; ; attempt++ {
		var cur sql.NullString
		err := p.cfg.DB.R.QueryRowContext(ctx, `SELECT subnet FROM projects WHERE id = ?`, project).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return netip.Prefix{}, &Error{Code: CodeProjectNet, Msg: "the project no longer exists"}
		}
		if err != nil {
			return netip.Prefix{}, err
		}
		if cur.Valid {
			return parseProjectSubnet(cur.String)
		}
		// Docker's networks and the host's ranges are read just before the transaction (a
		// Docker call must not run inside the single writer); the database part and the
		// unique index make two allocations that raced pick different ranges.
		nets, err := p.cfg.Docker.NetworkSubnets(ctx)
		if err != nil {
			return netip.Prefix{}, dockerNetErr(err)
		}
		host, err := p.cfg.Host("")
		if err != nil {
			return netip.Prefix{}, &Error{Code: CodeProjectNet, Msg: "the host's networks could not be read: " + err.Error()}
		}
		var chosen netip.Prefix
		err = p.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			var now sql.NullString
			if err := tx.QueryRowContext(ctx, `SELECT subnet FROM projects WHERE id = ?`, project).Scan(&now); err != nil {
				return err
			}
			if now.Valid { // another allocation of this project won
				var perr error
				chosen, perr = parseProjectSubnet(now.String)
				return perr
			}
			avoid, err := p.avoidInTx(ctx, tx, nets, host)
			if err != nil {
				return err
			}
			c, ok := firstFree25(p.cfg.Pool, avoid)
			if !ok {
				return &Error{Code: CodeProjectNet, Msg: fmt.Sprintf("no free address range for project %s's network in %s; free one, or start ServerDock with --project-pool",
					p.projectName(ctx, project), p.cfg.Pool)}
			}
			res, err := tx.ExecContext(ctx, `UPDATE projects SET subnet = ? WHERE id = ? AND subnet IS NULL`, c.String(), project)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n != 1 {
				return errors.New("the project's range was set meanwhile")
			}
			chosen = c
			return nil
		})
		switch {
		case err == nil:
			return chosen, nil
		case isUnique(err) && attempt == 0:
			continue // another project took the same range: read again and pick the next
		}
		return netip.Prefix{}, err
	}
}

func parseProjectSubnet(s string) (netip.Prefix, error) {
	pr, err := netip.ParsePrefix(s)
	if err != nil || !pr.Addr().Is4() || pr.Bits() != projectBits || pr.Masked() != pr || pr.String() != s || !inPrivateSpace(pr) {
		return netip.Prefix{}, &Error{Code: CodeProjectNet, Msg: fmt.Sprintf("the recorded range %q of the project's network is not a private IPv4 /25", agentCleanShort(s))}
	}
	return pr, nil
}

// avoidInTx is every range a new /25 must not overlap: the host's, Docker's, the app
// network's recorded range and every project's recorded range.
func (p *ProjectNets) avoidInTx(ctx context.Context, tx *sql.Tx, nets []dockerapi.NetworkSubnet, host []Used) ([]netip.Prefix, error) {
	var avoid []netip.Prefix
	for _, u := range host {
		avoid = append(avoid, u.Prefix)
	}
	for _, n := range nets {
		avoid = append(avoid, n.Subnets...)
	}
	var app sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaAppSubnet).Scan(&app); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if app.Valid {
		if pr, err := netip.ParsePrefix(app.String); err == nil {
			avoid = append(avoid, pr)
		}
	}
	// Own and shared networks come from the same pool (plan 0053 D1).
	rows, err := tx.QueryContext(ctx, `SELECT subnet FROM projects WHERE subnet IS NOT NULL UNION ALL SELECT subnet FROM networks WHERE subnet IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		if pr, err := netip.ParsePrefix(s); err == nil {
			avoid = append(avoid, pr)
		}
	}
	return avoid, rows.Err()
}

// firstFree25 is the first /25 of pool that overlaps none of avoid (internal/netpolicy).
func firstFree25(pool netip.Prefix, avoid []netip.Prefix) (netip.Prefix, bool) {
	return netpolicy.FirstFree25(pool, avoid)
}

// overlap checks the project's recorded range against the host and the other Docker
// networks (its own network and its bridge are skipped), and against the app
// network's recorded range. A later overlap (a VPN added since) refuses this project's
// deploys only; running apps are unaffected.
func (p *ProjectNets) overlap(ctx context.Context, project int64, subnet netip.Prefix, nets []dockerapi.NetworkSubnet) error {
	ours := p.Name(project)
	exclude := ""
	for _, n := range nets {
		if n.Name == ours && len(n.ID) >= 12 {
			exclude = "br-" + n.ID[:12]
		}
	}
	host, err := p.cfg.Host(exclude)
	if err != nil {
		return &Error{Code: CodeProjectNet, Msg: "the host's networks could not be read: " + err.Error()}
	}
	name := p.projectName(ctx, project)
	refuse := func(what string) error {
		return &Error{Code: CodeProjectNet, Msg: fmt.Sprintf("the network range %s of project %s overlaps %s; running apps are not affected, but this project cannot be deployed until the overlap is gone (a project keeps the range it has; --project-pool applies only to projects that have none yet)", subnet, name, what)}
	}
	for _, u := range host {
		if u.Prefix.Overlaps(subnet) {
			return refuse(u.What + " (" + u.Prefix.String() + ")")
		}
	}
	for _, n := range nets {
		if n.Name == ours {
			continue
		}
		for _, pr := range n.Subnets {
			if pr.Overlaps(subnet) {
				return refuse(fmt.Sprintf("the Docker network %q (%s)", n.Name, pr))
			}
		}
	}
	var app sql.NullString
	if err := p.cfg.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, metaAppSubnet).Scan(&app); err == nil && app.Valid {
		if pr, err := netip.ParsePrefix(app.String); err == nil && pr.Overlaps(subnet) {
			return refuse("the app network (" + pr.String() + ")")
		}
	}
	return nil
}

// Remove removes the project's network, never forced. The agent refuses while any
// container labelled with the project exists, in any state, and while an endpoint is
// connected (a conflict); a network that is already gone is not_found. The caller
// holds the project's exclusive lock: only then does not_found mean it is done.
func (p *ProjectNets) Remove(ctx context.Context, project int64) error {
	return p.cfg.Ops.NetworkRemove(ctx, p.Name(project))
}

// OrphanNetworks lists this install's project networks, from Docker, whose project
// has no row: the networks the resync rule removes. Docker is asked BEFORE the
// project rows are read, so a project created during the pass is never an orphan, and
// a failure to read the rows returns no orphan at all. Only networks of this install
// count (ours).
func (p *ProjectNets) OrphanNetworks(ctx context.Context) ([]int64, error) {
	nets, err := p.cfg.Docker.NetworkSubnets(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := p.cfg.DB.R.QueryContext(ctx, `SELECT id FROM projects`)
	if err != nil {
		return nil, err
	}
	have := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		have[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, n := range nets {
		if project, ok := p.ours(n); ok && !have[project] {
			out = append(out, project)
		}
	}
	return out, nil
}

// ProjectExists reports whether the project has a row.
func (p *ProjectNets) ProjectExists(ctx context.Context, project int64) (bool, error) {
	var one int
	err := p.cfg.DB.R.QueryRowContext(ctx, `SELECT 1 FROM projects WHERE id = ?`, project).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

func agentCleanShort(s string) string {
	if len(s) > 40 {
		s = s[:40]
	}
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}
		return r
	}, s)
}
