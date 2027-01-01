package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Own and shared networks, and "no internet" (plan 0053). The rows say what every service
// should be on; this file brings containers there: before a start, after a change, and at
// a resync. It has no goroutine and no timer.

const (
	// netCallBound bounds every call to Docker or an agent here; one that runs out leaves
	// the service pending.
	netCallBound = 30 * time.Second
	// netReserve is how many free /25 own and shared networks leave for new projects.
	netReserve = 64
)

// The limits of plan 0053 D1.
const (
	maxOwnNetworks    = 10
	maxSharedNetworks = 20
	maxServiceNets    = 5
)

// NetOps is what networks ask of a server's agent: *agentops.Client.
type NetOps interface {
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
	TaskList(ctx context.Context) ([]agentops.ListedTask, error)
	OwnNetworkEnsure(ctx context.Context, a agentops.OwnNetworkArgs) (agentops.ProjectNetworkResult, error)
	NetworkApply(ctx context.Context, a agentops.NetworkApplyArgs) (agentops.NetworkApplyResult, error)
	NetworkSweep(ctx context.Context, a agentops.NetworkSweepArgs) (agentops.NetworkSweepResult, error)
	NetworkRemove(ctx context.Context, name string) error
	NetProbe(ctx context.Context, a agentops.ProbeArgs) (agentops.ProbeResult, error)
}

// NetHost is one server as networks see it.
type NetHost struct {
	Ops      NetOps
	Instance string
	// Projects ensures project networks on this server.
	Projects *ProjectNets
	// Remote: the server's agent picks the ranges.
	Remote bool
	// Unsupported says why this server cannot have own networks ("" it can): an older agent.
	Unsupported string
	// Engine is its Docker version, "" when unknown.
	Engine  string
	Release func()
}

// NetsConfig configures Nets.
type NetsConfig struct {
	DB    *store.Store
	Audit audit.Appender
	Log   *slog.Logger
	// Host connects to a server ("" is this one). Release must be called.
	Host func(ctx context.Context, server string) (NetHost, error)
	// Alert tells what a repair could not do on a server; "" means it is well again. May be nil.
	Alert func(server, why string)
}

// Nets brings containers to the networks their services should be on.
type Nets struct {
	cfg NetsConfig
	mu  sync.Mutex
	// locks: reading what is wanted and applying it to containers is one step per server.
	locks map[string]chan struct{}
	// again holds the servers a repair runs for; true: asked again meanwhile.
	again map[string]bool
	wg    sync.WaitGroup
	base  context.Context
	stop  context.CancelFunc
}

// NewNets returns a Nets.
func NewNets(cfg NetsConfig) *Nets {
	if cfg.DB == nil || cfg.Host == nil {
		panic("deploy: NewNets needs a database and Host")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	base, stop := context.WithCancel(context.Background())
	return &Nets{cfg: cfg, locks: map[string]chan struct{}{}, again: map[string]bool{}, base: base, stop: stop}
}

// repairBound bounds one repair that runs by itself.
const repairBound = 3 * time.Minute

// RepairSoon runs Repair outside the caller, which may not block: one at a time per server,
// and once more when asked while one runs.
func (n *Nets) RepairSoon(server string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	k := strings.ToLower(server)
	if _, running := n.again[k]; running {
		n.again[k] = true
		return
	}
	if n.base.Err() != nil {
		return
	}
	n.again[k] = false
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		for {
			ctx, cancel := context.WithTimeout(n.base, repairBound)
			n.Repair(ctx, server)
			cancel()
			n.mu.Lock()
			if !n.again[k] || n.base.Err() != nil {
				delete(n.again, k)
				n.mu.Unlock()
				return
			}
			n.again[k] = false
			n.mu.Unlock()
		}
	}()
}

// Wait waits for the repairs that run by themselves.
func (n *Nets) Wait() { n.wg.Wait() }

// Close ends them and waits.
func (n *Nets) Close() {
	n.stop()
	n.wg.Wait()
}

// ranges is held while a server's networks are chosen, made or removed: a sweep that read
// the rows before a new one must not remove it.
func (n *Nets) ranges(ctx context.Context, server string) (func(), error) {
	return n.lock(ctx, "ranges/"+server)
}

func (n *Nets) lock(ctx context.Context, server string) (func(), error) {
	n.mu.Lock()
	c := n.locks[strings.ToLower(server)]
	if c == nil {
		c = make(chan struct{}, 1)
		n.locks[strings.ToLower(server)] = c
	}
	n.mu.Unlock()
	select {
	case c <- struct{}{}:
		return func() { <-c }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ---- what is wanted ----

type netRow struct {
	ID      int64
	Name    string
	Project int64 // 0: shared
	Subnet  string
}

type netService struct {
	ID, Project       int64
	ProjectName, Name string
	Environment       string
	Preview           bool
	Static            bool
	NoInternet        bool
	Rev, Applied      int64
	Database          int64 // of a pooler: the database whose networks it follows
	Own, Shared       []netRow
	IsDatabase        bool
	Port              int
	PublicPort        int
	DatabaseOpen      bool
	Domains, Forwards []string
	ActiveDeploy      int64
}

// needs: the service has settings of its own, or had some; anything else is left as every
// version before made it.
func (s *netService) needs() bool {
	return s.Rev > 0 || s.NoInternet || len(s.Own)+len(s.Shared) > 0 || s.pending()
}

// pending: a change has not reached the containers yet.
func (s *netService) pending() bool { return s.Rev != s.Applied }

type netModel struct {
	services map[int64]*netService
	networks []netRow // of the server, by id
}

func (m *netModel) network(id int64) (netRow, bool) {
	for _, n := range m.networks {
		if n.ID == id {
			return n, true
		}
	}
	return netRow{}, false
}

func (m *netModel) ids() []int64 {
	out := make([]int64, 0, len(m.services))
	for id := range m.services {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

type rowsQuerier interface {
	QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error)
}

// loadNetModel reads the services and networks of one server.
func loadNetModel(ctx context.Context, q rowsQuerier, server string) (*netModel, error) {
	m := &netModel{services: map[int64]*netService{}}
	const onServer = ` ifnull(p.server_name, '') = ?1 COLLATE NOCASE`
	each := func(query string, scan func(*sql.Rows) error) error {
		rows, err := q.QueryContext(ctx, query, server)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err := each(`SELECT s.id, s.project_id, p.name, s.name, p.environment, p.environment_of IS NOT NULL AND EXISTS (SELECT 1 FROM previews v WHERE v.project_id = p.id),
		s.static_json IS NOT NULL, s.no_internet, s.network_rev, s.network_applied_rev, ifnull(o.database_id, 0),
		ifnull((SELECT d.engine FROM databases d WHERE d.service_id = s.id), ''), ifnull(s.container_port, 0), ifnull(s.public_port, 0), s.database_open, ifnull(s.active_deploy_id, 0)
		FROM services s JOIN projects p ON p.id = s.project_id LEFT JOIN db_poolers o ON o.service_id = s.id WHERE`+onServer, func(r *sql.Rows) error {
		var s netService
		var engine string
		if err := r.Scan(&s.ID, &s.Project, &s.ProjectName, &s.Name, &s.Environment, &s.Preview, &s.Static, &s.NoInternet, &s.Rev, &s.Applied,
			&s.Database, &engine, &s.Port, &s.PublicPort, &s.DatabaseOpen, &s.ActiveDeploy); err != nil {
			return err
		}
		s.IsDatabase = engine != ""
		// A managed database and its pooler have no port in services: the engine fixes it.
		switch {
		case s.Port != 0:
		case s.IsDatabase:
			s.Port = DatabasePort(engine)
		case s.Database != 0:
			s.Port = DatabasePort("postgres") // only Postgres has a pooler
		}
		m.services[s.ID] = &s
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = each(`SELECT n.id, n.name, ifnull(n.project_id, 0), ifnull(n.subnet, '') FROM networks n WHERE ifnull(n.server_name, '') = ?1 COLLATE NOCASE ORDER BY n.id`, func(r *sql.Rows) error {
		var n netRow
		if err := r.Scan(&n.ID, &n.Name, &n.Project, &n.Subnet); err != nil {
			return err
		}
		m.networks = append(m.networks, n)
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = each(`SELECT nm.network_id, nm.service_id FROM network_members nm JOIN networks n ON n.id = nm.network_id
		WHERE ifnull(n.server_name, '') = ?1 COLLATE NOCASE ORDER BY nm.network_id`, func(r *sql.Rows) error {
		var nid, sid int64
		if err := r.Scan(&nid, &sid); err != nil {
			return err
		}
		s := m.services[sid]
		n, ok := m.network(nid)
		if s == nil || !ok {
			return nil
		}
		if n.Project == 0 {
			s.Shared = append(s.Shared, n)
		} else {
			s.Own = append(s.Own, n)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = each(`SELECT d.service_id, d.name FROM domains d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE`+onServer+` ORDER BY d.name`, func(r *sql.Rows) error {
		var sid int64
		var name string
		if err := r.Scan(&sid, &name); err != nil {
			return err
		}
		if s := m.services[sid]; s != nil {
			s.Domains = append(s.Domains, name)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	err = each(`SELECT f.service_id, f.proto, f.public_port FROM port_forwards f JOIN services s ON s.id = f.service_id JOIN projects p ON p.id = s.project_id WHERE`+onServer+` ORDER BY f.public_port`, func(r *sql.Rows) error {
		var sid int64
		var proto string
		var port int
		if err := r.Scan(&sid, &proto, &port); err != nil {
			return err
		}
		if s := m.services[sid]; s != nil {
			s.Forwards = append(s.Forwards, proto+" "+strconv.Itoa(port))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A pooler is in its database's networks and has no choice of its own.
	for _, s := range m.services {
		if d := m.services[s.Database]; d != nil {
			s.Own, s.Shared = d.Own, d.Shared
			// What a pooler should be on changes with its database, so its revision is that one.
			s.Rev = d.Rev
		}
	}
	return m, nil
}

// joins is what one container of s should be on. main: a container of the web process, the
// only one that has a name.
func (s *netService) joins(instance string, main bool) []agentops.NetworkJoin {
	alias := func(a string) string {
		if !main {
			return ""
		}
		return a
	}
	var out []agentops.NetworkJoin
	if len(s.Own) == 0 {
		out = append(out, agentops.NetworkJoin{Name: policy.ProjectNetworkName(instance, s.Project), Alias: alias(s.Name)})
	}
	for _, n := range s.Own {
		out = append(out, agentops.NetworkJoin{Name: policy.OwnNetworkName(instance, n.ID), Alias: alias(s.Name)})
	}
	for _, n := range s.Shared {
		out = append(out, agentops.NetworkJoin{Name: policy.OwnNetworkName(instance, n.ID), Alias: alias(policy.SharedAlias(s.Name, s.ProjectName))})
	}
	return out
}

// ---- making the networks ----

func bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, netCallBound)
}

// Prepare makes what a deploy of the service will join, before the deploy stops or starts
// anything: a network that cannot be made ends the deploy while the running version still
// runs.
func (n *Nets) Prepare(ctx context.Context, server string, service int64) error {
	m, err := loadNetModel(ctx, n.cfg.DB.R, server)
	if err != nil {
		return err
	}
	s := m.services[service]
	if s == nil || !s.needs() || s.Static {
		return nil
	}
	fail := func(err error) error {
		return &refusedStart{msg: fmt.Sprintf("the networks of %s/%s cannot be made, so nothing was stopped or started: %s", s.ProjectName, s.Name, err), err: err}
	}
	h, err := n.cfg.Host(ctx, server)
	if err != nil {
		return fail(err)
	}
	if h.Release != nil {
		defer h.Release()
	}
	if h.Unsupported != "" {
		return fail(errors.New(h.Unsupported))
	}
	if err := n.ensure(ctx, h, server, s); err != nil {
		return fail(err)
	}
	if s.NoInternet {
		cctx, cancel := bounded(ctx)
		defer cancel()
		if _, err := h.Ops.NetworkSweep(cctx, agentops.NetworkSweepArgs{Look: true, MakeOff: true}); err != nil {
			return fail(err)
		}
	}
	return nil
}

// ensure makes the networks s should be on, before the server's lock is taken.
func (n *Nets) ensure(ctx context.Context, h NetHost, server string, s *netService) error {
	if len(s.Own) == 0 {
		if h.Projects == nil {
			return errors.New("the project's network cannot be made here")
		}
		cctx, cancel := bounded(ctx)
		defer cancel()
		if _, err := h.Projects.Ensure(cctx, s.Project); err != nil {
			return err
		}
	}
	for _, row := range slices.Concat(s.Own, s.Shared) {
		if err := n.ensureOwn(ctx, h, server, row.ID); err != nil {
			return err
		}
	}
	return nil
}

func (n *Nets) ensureOwn(ctx context.Context, h NetHost, server string, id int64) error {
	unlock, err := n.ranges(ctx, server)
	if err != nil {
		return err
	}
	defer unlock()
	ctx, cancel := bounded(ctx)
	defer cancel()
	var subnet string
	var project int64
	var made bool
	err = n.cfg.DB.R.QueryRowContext(ctx, `SELECT ifnull(subnet, ''), ifnull(project_id, 0), made FROM networks WHERE id = ?`, id).Scan(&subnet, &project, &made)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // removed meanwhile: the desired set read under the lock no longer has it
	}
	if err != nil {
		return err
	}
	a := agentops.OwnNetworkArgs{Name: policy.OwnNetworkName(h.Instance, id), Subnet: subnet, Project: project, New: !made}
	switch {
	case h.Remote:
		a.Reserve = netReserve
		if a.Avoid, err = recordedRanges(ctx, n.cfg.DB, server); err != nil {
			return err
		}
	default:
		if a.Subnet, err = h.Projects.ownRange(ctx, id, a.Name, subnet); err != nil {
			return err
		}
	}
	res, err := h.Ops.OwnNetworkEnsure(ctx, a)
	if err != nil {
		return err
	}
	if res.Subnet != subnet || !made {
		return n.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE networks SET subnet = ?, made = 1 WHERE id = ?`, res.Subnet, id)
			return err
		})
	}
	return nil
}

// recordedRanges are the ranges of one server's projects and networks.
func recordedRanges(ctx context.Context, db *store.Store, server string) ([]string, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT subnet FROM projects WHERE subnet IS NOT NULL AND ifnull(server_name, '') = ?1 COLLATE NOCASE
		UNION SELECT subnet FROM networks WHERE subnet IS NOT NULL AND ifnull(server_name, '') = ?1 COLLATE NOCASE LIMIT 600`, server)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ownReserve is how many free /25 own and shared networks leave for new projects: netReserve,
// and in a small pool (--project-pool) a quarter of it.
func ownReserve(pool netip.Prefix) int {
	if pool.Bits() > projectBits {
		return 0
	}
	return min(netReserve, (1<<(projectBits-pool.Bits()))/4)
}

// ownRoom is how many more own or shared networks the pool of this server has room for.
func (p *ProjectNets) ownRoom(ctx context.Context) (int, error) {
	nets, err := p.cfg.Docker.NetworkSubnets(ctx)
	if err != nil {
		return 0, dockerNetErr(err)
	}
	host, err := p.cfg.Host("")
	if err != nil {
		return 0, &Error{Code: CodeProjectNet, Msg: "the host's networks could not be read: " + err.Error()}
	}
	room := 0
	err = p.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		avoid, err := p.avoidInTx(ctx, tx, nets, host)
		if err != nil {
			return err
		}
		netpolicy.FreeBlocks(p.cfg.Pool, projectBits, avoid, func(netip.Prefix) bool {
			room++
			return true
		})
		return nil
	})
	return max(0, room-ownReserve(p.cfg.Pool)), err
}

// ownRange is the /25 of an own or shared network on this server: the recorded one while
// its network exists or nothing overlaps it, else the first free one that leaves
// netReserve free for new projects, recorded here.
func (p *ProjectNets) ownRange(ctx context.Context, id int64, name, recorded string) (string, error) {
	nets, err := p.cfg.Docker.NetworkSubnets(ctx)
	if err != nil {
		return "", dockerNetErr(err)
	}
	if recorded != "" && slices.ContainsFunc(nets, func(n dockerapi.NetworkSubnet) bool { return n.Name == name }) {
		return recorded, nil
	}
	host, err := p.cfg.Host("")
	if err != nil {
		return "", &Error{Code: CodeProjectNet, Msg: "the host's networks could not be read: " + err.Error()}
	}
	var chosen string
	err = p.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE networks SET subnet = NULL WHERE id = ?`, id); err != nil {
			return err
		}
		avoid, err := p.avoidInTx(ctx, tx, nets, host)
		if err != nil {
			return err
		}
		if w, werr := netip.ParsePrefix(recorded); werr == nil && !slices.ContainsFunc(avoid, w.Overlaps) {
			chosen = recorded
		} else {
			var first netip.Prefix
			free := 0
			reserve := ownReserve(p.cfg.Pool)
			netpolicy.FreeBlocks(p.cfg.Pool, projectBits, avoid, func(b netip.Prefix) bool {
				if free == 0 {
					first = b
				}
				free++
				return free <= reserve
			})
			if free <= reserve {
				return &Error{Code: CodeProjectNet, Msg: fmt.Sprintf("no free range is left in %s for another network: the rest is kept for new projects", p.cfg.Pool)}
			}
			chosen = first.String()
		}
		_, err = tx.ExecContext(ctx, `UPDATE networks SET subnet = ? WHERE id = ?`, chosen, id)
		return err
	})
	return chosen, err
}

// ---- applying ----

type netContainer struct {
	service *netService
	id      string
	task    bool
	main    bool
	ok      bool
	// gone: removed since it was listed.
	gone bool
}

// named says which container still has the old reach, when it is a task.
func (c *netContainer) named(err error) error {
	if !c.task {
		return err
	}
	return fmt.Errorf("a task of it is still running with the networks it started with: %w", err)
}

func (c *netContainer) args(phase, instance string) agentops.NetworkApplyArgs {
	return agentops.NetworkApplyArgs{Phase: phase, Container: c.id, NoInternet: c.service.NoInternet, Networks: c.service.joins(instance, c.main)}
}

func apply(ctx context.Context, ops NetOps, a agentops.NetworkApplyArgs) (agentops.NetworkApplyResult, error) {
	ctx, cancel := bounded(ctx)
	defer cancel()
	return ops.NetworkApply(ctx, a)
}

// taskGone reports that a task is no longer listed. Unknown is not gone.
func taskGone(ctx context.Context, ops NetOps, id string) bool {
	ctx, cancel := bounded(ctx)
	defer cancel()
	tasks, err := ops.TaskList(ctx)
	return err == nil && !slices.ContainsFunc(tasks, func(t agentops.ListedTask) bool { return t.ID == id })
}

// containersOf lists the app and running task containers of the services in want.
func containersOf(ctx context.Context, ops NetOps, want map[int64]*netService) ([]*netContainer, error) {
	lctx, cancel := bounded(ctx)
	defer cancel()
	list, err := ops.ContainerList(lctx)
	if err != nil {
		return nil, err
	}
	var out []*netContainer
	for _, c := range list.Containers {
		id, _ := strconv.ParseInt(c.Labels.Service, 10, 64)
		s := want[id]
		if s == nil || c.Unowned {
			continue
		}
		st, err := ops.ContainerInspect(lctx, c.ID)
		if agentops.IsCode(err, agent.CodeNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, &netContainer{service: s, id: c.ID, main: st.Labels[agentops.LabelProcess] == ""})
	}
	tasks, err := ops.TaskList(lctx)
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		id, _ := strconv.ParseInt(t.Service, 10, 64)
		if s := want[id]; s != nil {
			out = append(out, &netContainer{service: s, id: t.ID, task: true})
		}
	}
	return out, nil
}

// Apply brings every container of the services to what the rows say now. It returns why a
// service is still pending, by service. All connects run before all disconnects, and no
// disconnect runs after a failed connect, except the way out of a container whose own two
// steps succeeded.
func (n *Nets) Apply(ctx context.Context, server string, ids []int64) map[int64]error {
	failed := map[int64]error{}
	all := func(err error) map[int64]error {
		for _, id := range ids {
			if failed[id] == nil {
				failed[id] = err
			}
		}
		return failed
	}
	if len(ids) == 0 {
		return failed
	}
	h, err := n.cfg.Host(ctx, server)
	if err != nil {
		return all(err)
	}
	if h.Release != nil {
		defer h.Release()
	}
	return n.applyOn(ctx, server, h, ids)
}

func (n *Nets) applyOn(ctx context.Context, server string, h NetHost, ids []int64) map[int64]error {
	failed := map[int64]error{}
	all := func(err error) map[int64]error {
		for _, id := range ids {
			if failed[id] == nil {
				failed[id] = err
			}
		}
		return failed
	}
	if h.Unsupported != "" {
		return all(errors.New(h.Unsupported))
	}
	m, err := loadNetModel(ctx, n.cfg.DB.R, server)
	if err != nil {
		return all(err)
	}
	for _, id := range ids {
		if s := m.services[id]; s != nil && !s.Static {
			if err := n.ensure(ctx, h, server, s); err != nil {
				failed[id] = err
			}
		}
	}
	unlock, err := n.lock(ctx, server)
	if err != nil {
		return all(err)
	}
	defer unlock()
	if m, err = loadNetModel(ctx, n.cfg.DB.R, server); err != nil {
		return all(err)
	}
	want := map[int64]*netService{}
	for _, id := range ids {
		if s := m.services[id]; s != nil && failed[id] == nil {
			want[id] = s
		}
	}
	cs, err := containersOf(ctx, h.Ops, want)
	if err != nil {
		return all(err)
	}
	// Projects that share a network change together; the others do not wait for them.
	group := groups(m)
	broken := map[int64]error{}
	for id, err := range failed {
		if svc := m.services[id]; svc != nil {
			broken[group(svc.Project)] = err
		}
	}
	for _, c := range cs {
		if _, err := apply(ctx, h.Ops, c.args(agentops.PhaseConnect, h.Instance)); err != nil {
			// "Not found" is also a network that is gone: the container is asked for itself.
			if agentops.IsCode(err, agent.CodeNotFound) && !c.task {
				if _, gerr := h.Ops.ContainerInspect(ctx, c.id); agentops.IsCode(gerr, agent.CodeNotFound) {
					c.gone = true // removed since it was listed: nothing of it reaches anything
					continue
				}
			}
			if agentops.IsCode(err, agent.CodeNotFound) && c.task && taskGone(ctx, h.Ops, c.id) {
				c.gone = true
				continue
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return all(err) // a server that does not answer is not asked again and again
			}
			err = c.named(err)
			failed[c.service.ID], broken[group(c.service.Project)] = err, err
			continue
		}
		c.ok = true
	}
	for _, c := range cs {
		phase := agentops.PhaseDisconnect
		if broken[group(c.service.Project)] != nil {
			if !c.ok || !c.service.NoInternet {
				continue
			}
			phase = agentops.PhaseInternet
		}
		if c.gone {
			continue
		}
		if _, err := apply(ctx, h.Ops, c.args(phase, h.Instance)); err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
			if errors.Is(err, context.DeadlineExceeded) {
				return all(err)
			}
			failed[c.service.ID] = c.named(err)
		}
	}
	for id, s := range want {
		if failed[id] == nil && broken[group(s.Project)] != nil {
			failed[id] = errors.New("another service that shares a network with it could not be joined, so nothing was disconnected")
		}
	}
	for id, s := range want {
		if failed[id] != nil {
			continue
		}
		// The revision that was read: a change saved meanwhile stays pending.
		if err := n.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE services SET network_applied_rev = ? WHERE id = ?`, s.Rev, id)
			return err
		}); err != nil {
			failed[id] = err
		}
	}
	return failed
}

// groups says which projects of a server have to change together: those that have a shared
// network in common, through any number of them.
func groups(m *netModel) func(project int64) int64 {
	root := map[int64]int64{}
	var find func(int64) int64
	find = func(p int64) int64 {
		up, ok := root[p]
		if !ok || up == p {
			return p
		}
		root[p] = find(up)
		return root[p]
	}
	first := map[int64]int64{}
	for _, id := range m.ids() {
		s := m.services[id]
		for _, n := range s.Shared {
			if other, ok := first[n.ID]; ok {
				root[find(s.Project)] = find(other)
			} else {
				first[n.ID] = s.Project
			}
		}
	}
	return find
}

// Settle applies a service's saved networks once after its deploy went live: its containers
// were joined before they started, and this records it, so that "Not applied yet" ends.
func (n *Nets) Settle(ctx context.Context, server string, service int64) {
	var pending bool
	err := n.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services s LEFT JOIN db_poolers o ON o.service_id = s.id
		JOIN services d ON d.id = ifnull(o.database_id, s.id) WHERE s.id = ? AND d.network_rev <> s.network_applied_rev)`, service).Scan(&pending)
	if err == nil && pending {
		err = n.Apply(ctx, server, []int64{service})[service]
	}
	if err != nil {
		n.cfg.Log.Warn("a deployed service's networks are still pending", "service", service, "err", agent.CleanText(err.Error(), 200))
	}
}

// inUse reports whether any service has networks of its own: while none has, nothing here
// asks an agent anything.
func (n *Nets) inUse(ctx context.Context) (bool, error) {
	var one int
	err := n.cfg.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE network_rev > 0 OR no_internet = 1)`).Scan(&one)
	return one == 1, err
}

// applyContainer brings one container to its service's networks before it starts. Its error
// means the container must not start.
func (n *Nets) applyContainer(ctx context.Context, ops NetOps, projects *ProjectNets, instance, server string, service int64, id, process string, task bool) error {
	h := NetHost{Ops: ops, Instance: instance, Projects: projects, Remote: server != ""}
	m, err := loadNetModel(ctx, n.cfg.DB.R, server)
	if err != nil {
		return err
	}
	s := m.services[service]
	if s == nil || !s.needs() {
		return nil
	}
	fail := func(err error) error {
		return &refusedStart{msg: fmt.Sprintf("the networks of %s/%s could not be applied, so it was not started: %s", s.ProjectName, s.Name, err), err: err}
	}
	if !task {
		_, outside, err := n.outsideUp(ctx, ops, service)
		if err != nil {
			return fail(err)
		}
		// It starts on the networks it has: the restored settings are older than it.
		if outside[id] {
			return n.markPending(ctx, service)
		}
	}
	if err := n.ensure(ctx, h, server, s); err != nil {
		return fail(err)
	}
	unlock, err := n.lock(ctx, server)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	if m, err = loadNetModel(ctx, n.cfg.DB.R, server); err != nil {
		return fail(err)
	}
	if s = m.services[service]; s == nil {
		return nil
	}
	c := &netContainer{service: s, id: id, task: task, main: process == "" && !task}
	for _, phase := range []string{agentops.PhaseConnect, agentops.PhaseDisconnect} {
		if _, err := apply(ctx, ops, c.args(phase, instance)); err != nil {
			return fail(err)
		}
	}
	return nil
}

// ---- repair ----

// Repair is the resync rule of a server (start and reconnect): every service with settings
// of its own or a pending change, and every container found on an own network or on the
// bridge without internet, is brought to what the rows say; a missing network is made
// again, and a network that has no row and no container is removed.
func (n *Nets) Repair(ctx context.Context, server string) {
	warn := func(err error) {
		n.cfg.Log.Warn("the networks of a server could not be repaired", "server", server, "err", agent.CleanText(err.Error(), 200))
	}
	h, err := n.cfg.Host(ctx, server)
	if err != nil {
		warn(err)
		return
	}
	if h.Release != nil {
		defer h.Release()
	}
	n.RepairOn(ctx, server, h)
}

// RepairOn is Repair over a connection the caller holds: a server's sync.
func (n *Nets) RepairOn(ctx context.Context, server string, h NetHost) {
	warn := func(err error) {
		n.cfg.Log.Warn("the networks of a server could not be repaired", "server", server, "err", agent.CleanText(err.Error(), 200))
	}
	if h.Unsupported != "" {
		n.sayUnsupported(ctx, server, h.Unsupported, warn)
		return
	}
	m, res, err := n.sweep(ctx, server, h)
	if err != nil {
		warn(err)
		return
	}
	on := map[int64]bool{}
	for _, mem := range res.Members {
		if id, err := strconv.ParseInt(mem.Service, 10, 64); err == nil {
			on[id] = true
		}
	}
	var ids []int64
	pending := 0
	for _, id := range m.ids() {
		s := m.services[id]
		if s.needs() || on[id] {
			ids = append(ids, id)
		}
		if s.pending() {
			pending++
		}
	}
	held, _, err := n.outsideUp(ctx, h.Ops)
	if err != nil {
		warn(err)
		return
	}
	var failed map[int64]error
	if held {
		// Only what is not as saved is said to be so: an "Apply now" that worked stays done.
		differ, err := n.holdOn(ctx, server, h, ids)
		if err != nil {
			warn(err)
			return
		}
		failed = map[int64]error{}
		for _, id := range differ {
			failed[id] = errors.New(outsideNetworks)
		}
	} else {
		failed = n.applyOn(ctx, server, h, ids)
	}
	for id, err := range failed {
		n.cfg.Log.Warn("a service's networks are still pending", "service", id, "err", agent.CleanText(err.Error(), 200))
		if held {
			continue // marked by holdOn, under the lock
		}
		// What could not be repaired is pending, so that the page says so.
		if werr := n.markPending(ctx, id); werr != nil {
			warn(werr)
		}
	}
	if n.cfg.Alert != nil {
		why := ""
		switch {
		case res.Filtering.FilterOff != "" && len(ids) > 0:
			why = filterDoubt(res.Filtering)
		case held && len(failed) > 0:
			why = "Networks are not as saved: " + outsideNetworks + "."
		case len(failed) > 0:
			why = fmt.Sprintf("The networks of %d services could not be applied: they still reach what they reached before. Open the project's Networks page.", len(failed))
		}
		n.cfg.Alert(server, why)
	}
	if n.cfg.Audit != nil && (pending > 0 || res.Removed > 0) {
		e := audit.Entry{ActorKind: "system", ActorID: "system", Action: "networks.repair", Target: "server:" + cmpOr(server, "local"), Risk: "mutate",
			Phase: audit.PhaseOutcome, Result: audit.ResultOK, ArgsJSON: fmt.Sprintf(`{"services":%d,"pending":%d,"networks_removed":%d,"failed":%d}`, len(ids), pending, res.Removed, len(failed))}
		if len(failed) > 0 {
			e.Result = audit.ResultError
		}
		if _, err := n.cfg.Audit.Append(context.WithoutCancel(ctx), e); err != nil {
			warn(err)
		}
	}
}

// markPending says a service's networks are not as saved.
func (n *Nets) markPending(ctx context.Context, service int64) error {
	ctx = context.WithoutCancel(ctx)
	return n.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE services SET network_applied_rev = -1 WHERE id = ?`, service)
		return err
	})
}

// sayUnsupported raises the server's alert when something on it is to be separated and it
// cannot do that.
func (n *Nets) sayUnsupported(ctx context.Context, server, why string, warn func(error)) {
	m, err := loadNetModel(ctx, n.cfg.DB.R, server)
	if err != nil {
		warn(err)
		return
	}
	if n.cfg.Alert == nil {
		return
	}
	for _, id := range m.ids() {
		if m.services[id].needs() {
			n.cfg.Alert(server, "Services here are to be separated, but "+why+". None of them is started until then.")
			return
		}
	}
	n.cfg.Alert(server, "")
}

func cmpOr(a, b string) string {
	if a == "" {
		return b
	}
	return a
}

// Look asks a server what it says about its networks; nothing is changed.
func (n *Nets) Look(ctx context.Context, server string) (agentops.NetworkSweepResult, error) {
	h, err := n.cfg.Host(ctx, server)
	if err != nil {
		return agentops.NetworkSweepResult{}, err
	}
	if h.Release != nil {
		defer h.Release()
	}
	if h.Unsupported != "" {
		return agentops.NetworkSweepResult{}, errors.New(h.Unsupported)
	}
	ctx, cancel := bounded(ctx)
	defer cancel()
	return h.Ops.NetworkSweep(ctx, agentops.NetworkSweepArgs{Look: true})
}

// sweep reads the rows and removes what has none, in one step with the making of networks.
func (n *Nets) sweep(ctx context.Context, server string, h NetHost) (*netModel, agentops.NetworkSweepResult, error) {
	var res agentops.NetworkSweepResult
	unlock, err := n.ranges(ctx, server)
	if err != nil {
		return nil, res, err
	}
	defer unlock()
	m, err := loadNetModel(ctx, n.cfg.DB.R, server)
	if err != nil {
		return nil, res, err
	}
	keep := []int64{}
	for _, row := range m.networks {
		keep = append(keep, row.ID)
	}
	sctx, cancel := bounded(ctx)
	defer cancel()
	res, err = h.Ops.NetworkSweep(sctx, agentops.NetworkSweepArgs{Keep: keep})
	return m, res, err
}

// Sweep removes the own and shared networks of a server that have no row and no container.
// What cannot be removed now is tried again at the next resync.
func (n *Nets) Sweep(ctx context.Context, server string) {
	h, err := n.cfg.Host(ctx, server)
	if err != nil {
		return
	}
	if h.Release != nil {
		defer h.Release()
	}
	if h.Unsupported != "" {
		return
	}
	if _, _, err := n.sweep(ctx, server, h); err != nil {
		n.cfg.Log.Warn("a gone network could not be removed", "server", server, "err", agent.CleanText(err.Error(), 200))
	}
}

// ---- before every start ----

// StartOps is a server's agent client that applies a service's networks before every start:
// deploy, stop-first, reconciler, Start, Restart and tasks all go through it. Starts inside
// an agent and Docker's own restarts keep the stored endpoints.
type StartOps struct {
	*agentops.Client
	nets     *Nets
	projects *ProjectNets
	instance string
	server   string
	// Capable: the server's agent has networks/1 (this server's always does). Where it has
	// not, nothing that is to be separated is started.
	Capable bool
}

// Ops returns c wrapped so that every start applies networks first.
func (n *Nets) Ops(c *agentops.Client, projects *ProjectNets, instance, server string) StartOps {
	return StartOps{Client: c, nets: n, projects: projects, instance: instance, server: server, Capable: server == ""}
}

func (o StartOps) before(ctx context.Context, id string) error {
	if o.nets == nil {
		return nil
	}
	if used, err := o.nets.inUse(ctx); err != nil || !used {
		return err
	}
	st, err := o.Client.ContainerInspect(ctx, id)
	if err != nil {
		return err
	}
	service, err := strconv.ParseInt(st.Labels[agentops.LabelService], 10, 64)
	if err != nil {
		return nil // not a service's container
	}
	if err := o.refuseOld(ctx, service); err != nil {
		return err
	}
	if !o.Capable {
		return nil
	}
	return o.nets.applyContainer(ctx, o.Client, o.projects, o.instance, o.server, service, id, st.Labels[agentops.LabelProcess], false)
}

// refuseOld refuses the start of a service with settings of its own on a server whose agent
// cannot keep them.
func (o StartOps) refuseOld(ctx context.Context, service int64) error {
	if o.Capable {
		return nil
	}
	var name string
	var set bool
	err := o.nets.cfg.DB.R.QueryRowContext(ctx, `SELECT p.name || '/' || s.name, d.no_internet = 1 OR d.network_rev > 0 FROM services s
		JOIN projects p ON p.id = s.project_id LEFT JOIN db_poolers o ON o.service_id = s.id JOIN services d ON d.id = ifnull(o.database_id, s.id)
		WHERE s.id = ?`, service).Scan(&name, &set)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !set {
		return nil
	}
	if err != nil {
		return err
	}
	return &refusedStart{msg: fmt.Sprintf("%s was not started: it is to be separated, and the agent on %s is too old for networks: update the agent", name, o.server)}
}

// refusedStart is ServerDock's own reason not to start a container: it is shown as it is,
// where another error would read "Docker did not answer".
type refusedStart struct {
	msg string
	err error // what it came from, for those that ask for its code
}

func (e *refusedStart) Error() string { return e.msg }
func (e *refusedStart) Unwrap() error { return e.err }

// ContainerStart applies the service's networks, then starts.
func (o StartOps) ContainerStart(ctx context.Context, id string) error {
	if err := o.before(ctx, id); err != nil {
		return err
	}
	return o.Client.ContainerStart(ctx, id)
}

// ContainerRestart applies the service's networks, then restarts.
func (o StartOps) ContainerRestart(ctx context.Context, id string, grace int) error {
	if err := o.before(ctx, id); err != nil {
		return err
	}
	return o.Client.ContainerRestart(ctx, id, grace)
}

// TaskStart applies the service's networks between the task's create and its start.
func (o StartOps) TaskStart(ctx context.Context, a agentops.TaskStartArgs) (string, error) {
	if o.nets != nil {
		service, err := strconv.ParseInt(a.Spec.Labels[agentops.LabelService], 10, 64)
		if err == nil {
			if err := o.refuseOld(ctx, service); err != nil {
				return "", err
			}
		}
		// Always between create and start where the agent can: a change saved while the task is
		// made then finds its container, or is read by it.
		if err == nil && o.Capable {
			a.Before = func(ctx context.Context, id string) error {
				return o.nets.applyContainer(ctx, o.Client, o.projects, o.instance, o.server, service, id, "", true)
			}
		}
	}
	return o.Client.TaskStart(ctx, a)
}

// ---- the servers ----

// NetHosts connects Nets to this server and to the enrolled ones.
type NetHosts struct {
	DB       *store.Store
	Resolver *Resolver
	Servers  SyncRegistry
	Log      *slog.Logger
	// Local is this server; its Engine is asked through Engine each time.
	Local  NetHost
	Engine func(ctx context.Context) string
}

// Host is NetsConfig.Host.
func (c NetHosts) Host(ctx context.Context, server string) (NetHost, error) {
	if server == "" {
		h := c.Local
		if c.Engine != nil {
			h.Engine = c.Engine(ctx)
		}
		return h, nil
	}
	lease, err := c.Resolver.For(ctx, RemoteServer(server), agent.CapDeploy)
	if err != nil {
		return NetHost{}, err
	}
	h, err := c.remote(ctx, server, lease)
	if err != nil {
		lease.Release()
		return NetHost{}, err
	}
	h.Release = lease.Release
	return h, nil
}

func (c NetHosts) remote(ctx context.Context, server string, lease *Lease) (NetHost, error) {
	row, err := c.Servers.Get(ctx, server)
	if err != nil {
		return NetHost{}, fmt.Errorf("reading the server: %w", err)
	}
	instance := row.InstanceID
	if instance == "" {
		instance = lease.caller.s.Facts().Instance
	}
	if len(instance) < 8 {
		return NetHost{}, serr(row.Name, ErrServerSyncing)
	}
	h := NetHost{Ops: lease.Ops, Instance: instance, Remote: true,
		Projects: NewProjectNets(ProjectNetsConfig{DB: c.DB, Instance: instance, Ops: lease.Ops, Remote: true, Avoid: lease.HasCap(agent.CapNetworks), Log: c.Log})}
	if !lease.HasCap(agent.CapNetworks) {
		h.Unsupported = fmt.Sprintf("update the agent on %s: it is too old for networks", row.Name)
	}
	return h, nil
}
