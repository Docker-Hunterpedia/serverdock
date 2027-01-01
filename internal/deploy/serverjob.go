package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
)

// This file gives a job on an enrolled server what the runner needs there (plan 0031 D6 item 2,
// "the per-server runner bundle"): the lease on that server's ops, its route list, its address
// allocator, its app network, its project networks and its registry credential gate. The runner
// asks for one bundle at the start of a job, before any lock, and releases it when the job ends.

// JobServers is what the runner asks of the enrolled servers: *ServerSync.
type JobServers interface {
	// ForJob prepares the bundle for a job on the named server, or fails with the resolver's
	// refusal (offline, revoked, pending, still syncing, too old, instance changed, busy).
	ForJob(ctx context.Context, server string) (*JobBundle, error)
	// AfterJob runs the per-service resync that ends a job on the server (D6 item 5).
	AfterJob(ctx context.Context, server string, service int64)
}

// JobBundle is the per-server part of a RunnerConfig. Release must be called once, after the
// job's last op (and after its resync).
type JobBundle struct {
	Lease    *Lease
	Ops      RunnerOps
	Alloc    AddressAllocator
	Tracker  StateTracker
	Routes   RouteControl
	Net      NetControl
	AppNet   SubnetSource
	Instance string
	Projects *ProjectNets
	Host     HostFactsSource
	// Registries is the credential gate for this server.
	Registries PullAuther
	KeepLog    func(ctx context.Context, deploy int64, container string) error
	KeepNote   func(ctx context.Context, deploy int64, container, note string) error
}

// Release ends the bundle's lease.
func (b *JobBundle) Release() { b.Lease.Release() }

// ForJob implements JobServers.
func (ss *ServerSync) ForJob(ctx context.Context, name string) (*JobBundle, error) {
	lease, err := ss.cfg.Resolver.For(ctx, RemoteServer(name), agent.CapDeploy)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			lease.Release()
		}
	}()
	row, err := ss.cfg.Servers.Get(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("reading the server: %w", err)
	}
	instance := row.InstanceID
	if instance == "" {
		instance = lease.caller.s.Facts().Instance
	}
	if len(instance) < 8 {
		return nil, serr(row.Name, ErrServerSyncing) // fail closed: not synced
	}
	b := ss.Bundle(row.Name)
	st, _ := ss.Status(row.Name)
	sub := serverSubnet{reg: ss.cfg.Servers, name: row.Name}
	jb := &JobBundle{
		Lease:    lease,
		Ops:      lease.Ops,
		Alloc:    NewServerAllocator(ss.cfg.DB, lease.Ops, sub, row.Name, &b.allocMu),
		Tracker:  b.routes,
		Routes:   b.routes,
		Net:      &serverNet{ops: lease.Ops, reg: ss.cfg.Servers, name: row.Name, instance: instance},
		AppNet:   sub,
		Instance: instance,
		Projects: NewProjectNets(ProjectNetsConfig{DB: ss.cfg.DB, Instance: instance, Ops: lease.Ops, Remote: true, Avoid: lease.HasCap(agent.CapNetworks), Log: ss.cfg.Log}),
		Host:     serverHost{mem: st.MemBytes, cpus: st.CPUs},
	}
	if ss.cfg.Nets != nil {
		ops := ss.cfg.Nets.Ops(lease.Ops, jb.Projects, instance, row.Name)
		ops.Capable = lease.HasCap(agent.CapNetworks)
		jb.Ops = ops
	}
	if ss.cfg.Registries != nil {
		jb.Registries = &serverRegistries{inner: ss.cfg.Registries, server: row.Name}
	}
	if l := ss.cfg.Logs; l != nil {
		jb.KeepLog = func(ctx context.Context, d int64, c string) error { return l.Keep(WithLease(ctx, lease), d, c) }
		jb.KeepNote = func(ctx context.Context, d int64, c, note string) error {
			return l.KeepWithNote(WithLease(ctx, lease), d, c, note)
		}
	}
	ok = true
	return jb, nil
}

// serverSubnet is the app subnet the agent picked, as the hub recorded it.
type serverSubnet struct {
	reg  SyncRegistry
	name string
}

func (s serverSubnet) Subnet(ctx context.Context) (netip.Prefix, error) {
	row, err := s.reg.Get(ctx, s.name)
	if err != nil {
		return netip.Prefix{}, err
	}
	if row.AppSubnet == "" {
		return netip.Prefix{}, errors.New("the server's app subnet is not known yet")
	}
	return netip.ParsePrefix(row.AppSubnet)
}

// Check: the agent checks its own subnet against its host when it ensures the network.
func (serverSubnet) Check(context.Context) error { return nil }

// serverNet is the NetControl of an enrolled server: its status is what its own network_ensure
// last said, and Run is that op (recorded subnet, or the agent's pick the first time).
type serverNet struct {
	ops      *agentops.Client
	reg      SyncRegistry
	name     string
	instance string

	mu sync.Mutex
	st NetStatus
}

func (n *serverNet) NetworkStatus() NetStatus {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

func (n *serverNet) NetworkGone() {
	n.mu.Lock()
	n.st = NetStatus{}
	n.mu.Unlock()
}

func (n *serverNet) Run(ctx context.Context) error {
	row, err := n.reg.Get(ctx, n.name)
	if err != nil {
		return err
	}
	res, err := n.ops.NetworkEnsure(ctx, policy.AppNetworkName(n.instance), row.AppSubnet)
	n.mu.Lock()
	defer n.mu.Unlock()
	var oe *agent.OpError
	switch {
	case err == nil:
		n.st = NetStatus{State: NetOK}
	case errors.As(err, &oe) && (oe.Code == agent.CodeConflict || oe.Code == agent.CodePolicy || oe.Code == agent.CodeRefusedUnowned || oe.Code == agent.CodeInvalid):
		n.st = NetStatus{State: NetProblem, Reason: "the app network on " + n.name + " cannot be used: " + agent.CleanText(oe.Msg, 200)}
	default:
		n.st = NetStatus{}
		return err
	}
	if err == nil && row.AppSubnet == "" {
		var rec string
		if rec, err = n.reg.RecordSubnet(ctx, n.name, res.Subnet); err == nil && rec != res.Subnet {
			n.st = NetStatus{State: NetProblem, Reason: "the app network's subnet differs from the one recorded for " + n.name}
		}
	}
	return err
}

// serverHost is the host's totals from the server's last server_info; missing totals fail closed,
// as they do on this server.
type serverHost struct {
	mem  int64
	cpus int
}

func (h serverHost) Facts(context.Context) (dockerapi.HostFacts, error) {
	if h.mem <= 0 || h.cpus <= 0 {
		return dockerapi.HostFacts{}, errors.New("the server's memory and CPU totals are not known")
	}
	return dockerapi.HostFacts{MemTotal: h.mem, NCPU: h.cpus}, nil
}

// serverRegistries is the per-server credential gate (plan 0031 D5, D8): a registry's stored
// credential is built only when that registry may be used from the server. The refusal names the
// registry and the server, never the credential.
type serverRegistries struct {
	inner  *RegistryResolver
	server string
}

func (g *serverRegistries) ForPull(ctx context.Context, ref string) (string, bool, error) {
	pr, err := policy.ParseRef(ref)
	if err != nil {
		return "", false, &RegistryError{Msg: "the image reference is not valid"}
	}
	key := policy.RegistryKeyOfRef(pr)
	var hasCred bool
	err = g.inner.DB.R.QueryRowContext(ctx, `SELECT secret IS NOT NULL FROM registries WHERE host = ?`, key).Scan(&hasCred)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		hasCred = false
	case err != nil:
		return "", false, &RegistryError{Msg: "the registry settings could not be read", Transient: true}
	}
	if hasCred {
		ok, err := servers.RegistryAllowedOn(ctx, g.inner.DB.R, key, g.server)
		if err != nil {
			return "", false, &RegistryError{Msg: "the registry settings could not be read", Transient: true}
		}
		if !ok {
			return "", false, &RegistryError{Msg: "the credentials stored for " + shownHost(key) + " are not allowed on " + g.server + " (Settings > Registries)"}
		}
	}
	return g.inner.ForPull(ctx, ref)
}

// ---- the post-job resync (D6 item 5) ----

// PostJobBound bounds the per-service resync that ends a job on an enrolled server.
const PostJobBound = 2 * time.Minute

// AfterJob implements JobServers: when the server's CURRENT session is synced, the service is
// settled on it now (inline, bounded, holding no lock of the job's). A server whose session is
// not synced is left to that session's sync.
func (ss *ServerSync) AfterJob(ctx context.Context, server string, service int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), PostJobBound)
	defer cancel()
	s, ok := ss.cfg.Resolver.CurrentSynced(ctx, RemoteServer(server))
	if !ok {
		// A sync that is running may have passed this service while the job held it.
		if _, up := ss.cfg.Resolver.cfg.Hub.Get(server); up {
			ss.Unsettled(server)
		}
		return
	}
	// Said before and after: a sync may begin, and read the containers, while this runs.
	note := func() {
		if s.Syncing() {
			ss.Bundle(server).noteEnded(service)
		}
	}
	note()
	lease, err := ss.cfg.Resolver.ForSync(s) // not For: the lease is the current synced session's, with no second wait
	if err != nil {
		ss.Unsettled(server)
		return
	}
	defer lease.Release()
	ctx = WithLease(ctx, lease)
	b := ss.Bundle(server)
	f := s.Facts()
	if !f.HasInfo || f.InstanceChanged {
		return
	}
	rc := ss.reconciler(server, f.Instance, lease.Ops, b, f.HasCap(agent.CapProxy), lease.HasCap(agent.CapNetworks))
	err = rc.serviceResync(ctx, service)
	note()
	if err != nil && ctx.Err() == nil {
		ss.cfg.Log.Warn("a server's service could not be settled after a job", "server", server, "service", service, "err", agent.CleanText(err.Error(), 200))
	}
	if err != nil || rc.undone != "" {
		ss.Unsettled(server)
	}
	// A renewal that was due and skipped today (the server was busy) is tried once now, with the
	// gate given back first (plan 0033 D1, trigger 2).
	lease.Release()
	ss.RenewAfterJob(ctx, server)
}

// ---- the queue-time gate (D8, D11) ----

// ServerGate is *Resolver's Check.
type ServerGate interface {
	Check(ctx context.Context, srv Server, caps ...string) error
}

// builtImageGate refuses a new app that is built, for a project on an enrolled server whose
// agent cannot take a built image. named is the server asked for, or "".
func (d *svcDeps) builtImageGate(ctx context.Context, project, named string) error {
	server := named
	if server == "" {
		var have sql.NullString
		err := d.DB.R.QueryRowContext(ctx, `SELECT server_name FROM projects WHERE name = ?`, project).Scan(&have)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		server = have.String
	}
	if server == "" {
		return nil
	}
	if d.Gate == nil {
		return actions.Conflict("apps that are built cannot run on %s here", server)
	}
	if err := d.Gate.Check(ctx, RemoteServer(server), agent.CapDeploy, agent.CapImage); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

// serverGate refuses, with a 409 that names the reason and the fix, a job for a service whose
// server cannot run it now. A service on this server always passes.
func (d *svcDeps) serverGate(ctx context.Context, service int64) error {
	var n sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !n.Valid) {
		return nil
	}
	if err != nil {
		return err
	}
	if d.Gate == nil {
		return actions.Conflict("this service runs on %s, which is not available here", agent.CleanText(n.String, 64))
	}
	if gerr := d.Gate.Check(ctx, RemoteServer(n.String), agent.CapDeploy); gerr != nil {
		return gateConflict(gerr)
	}
	return nil
}

// gateConflict words a resolver refusal as a 409 with its fix.
func gateConflict(err error) error {
	var se *ServerError
	if !errors.As(err, &se) {
		return err
	}
	fix := ""
	switch {
	case errors.Is(err, ErrServerOffline):
		fix = "; start its agent, or wait for it to reconnect"
	case errors.Is(err, ErrServerRevoked):
		fix = "; its apps may still run there. Delete the service with forget to remove it from ServerDock"
	case errors.Is(err, ErrServerPending):
		fix = "; run the enrollment command on that host"
	case errors.Is(err, ErrAgentTooOld):
		fix = "; upgrade the agent on that server"
	case errors.Is(err, ErrInstanceChanged):
		fix = "; if you reinstalled or moved it, re-enroll it, otherwise revoke it"
	case errors.Is(err, ErrServerSyncing):
		fix = "; try again in a moment"
	}
	return actions.ConflictCode("server_"+codeWord(err), "%s%s", agent.CleanText(err.Error(), 200), fix)
}

func codeWord(err error) string {
	switch serverErrCode(err) {
	case CodeServerRevoked:
		return "revoked"
	case CodeServerSyncing:
		return "syncing"
	case CodeAgentTooOld:
		return "too_old"
	case CodeInstanceChanged:
		return "instance_changed"
	}
	return "offline"
}

// LogView implements LogServers (and the runtime read): the server's state map, always, and a
// lease for reading its output while it is connected and has finished its sync. The logs op is
// read-only and allowed for any session of the server, so an instance change does not refuse it.
// The lease is a stream's: it does not enter the ops-in-use gate (R-5).
func (ss *ServerSync) LogView(ctx context.Context, server string) (*Routes, LiveLogSource, func(), error) {
	row, err := ss.cfg.Servers.Get(ctx, server)
	if err != nil {
		return nil, nil, nil, serr(server, ErrServerRevoked)
	}
	routes := ss.Routes(row.Name)
	lease, err := ss.cfg.Resolver.ForStream(ctx, RemoteServer(row.Name))
	if err != nil {
		return routes, nil, nil, err
	}
	return routes, lease, lease.Release, nil
}

// InspectOn is container_inspect on an enrolled server for services.runtime. It fails with the
// resolver's reason when the server is not connected.
func (ss *ServerSync) InspectOn(ctx context.Context, server, id string) (agentops.ContainerState, error) {
	lease, err := ss.cfg.Resolver.ForRead(ctx, RemoteServer(server), agent.CapDeploy)
	if err != nil {
		return agentops.ContainerState{}, err
	}
	defer lease.Release()
	return lease.Ops.ContainerInspect(ctx, id)
}

// ---- domains on an enrolled server (D9) ----

// DomainServers is *ServerSync as the domain actions use it.
type DomainServers interface {
	// DomainRoutes returns the server's route list and a lease on its session for the apply. It
	// fails with the resolver's refusal, and with ErrAgentTooOld when the server has no proxy/1
	// (its agent runs without --proxy).
	DomainRoutes(ctx context.Context, server string) (*Routes, *Lease, error)
	Routes(name string) *Routes
	// View is what services.get may show of the server's services: its state map, whether its
	// current session has finished its sync, and when it last did (zero: not since the start).
	View(ctx context.Context, server string) ServerView
	// CertStatus is cert_status on that server (an error when it is not connected).
	CertStatus(ctx context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error)
}

// ServerView is the read of one enrolled server's state map (plan 0031 R-1).
type ServerView struct {
	Routes *Routes
	Synced bool
	AsOf   time.Time
	// Offset is the server's clock minus this one, when OffsetKnown.
	Offset      time.Duration
	OffsetKnown bool
}

// View implements DomainServers.View. The server counts as synced only when its current session
// (the one of its current certificate) is synced AND that session's own sync is the one recorded.
func (ss *ServerSync) View(ctx context.Context, server string) ServerView {
	v := ServerView{Routes: ss.Routes(server)}
	st, ok := ss.Status(server)
	if ok {
		v.AsOf = st.ReadAt
		v.Offset, v.OffsetKnown = time.Duration(st.OffsetMS)*time.Millisecond, st.Measured
	}
	if s, cur := ss.cfg.Resolver.CurrentSynced(ctx, RemoteServer(server)); cur && ok && st.Seq == s.Seq {
		v.Synced = true
	}
	return v
}

type domainServerKey struct{}

// withDomainServer marks the context of a domain action for a service on server.
func withDomainServer(ctx context.Context, server string) context.Context {
	return context.WithValue(ctx, domainServerKey{}, server)
}

func domainServerOf(ctx context.Context) string {
	s, _ := ctx.Value(domainServerKey{}).(string)
	return s
}

// DomainRoutes implements DomainServers.
func (ss *ServerSync) DomainRoutes(ctx context.Context, server string) (*Routes, *Lease, error) {
	lease, err := ss.cfg.Resolver.For(ctx, RemoteServer(server), agent.CapProxy)
	if err != nil {
		return nil, nil, err
	}
	return ss.Routes(server), lease, nil
}

// CertStatus implements DomainServers.
func (ss *ServerSync) CertStatus(ctx context.Context, server string, hosts []string) ([]agentops.HostCertStatus, error) {
	lease, err := ss.cfg.Resolver.ForRead(ctx, RemoteServer(server), agent.CapProxy)
	if err != nil {
		return nil, err
	}
	defer lease.Release()
	return certStatusOn(ctx, lease, server, hosts)
}

// certStatusOn is cert_status under a lease of that server.
func certStatusOn(ctx context.Context, lease *Lease, server string, hosts []string) ([]agentops.HostCertStatus, error) {
	if !lease.HasCap(agent.CapProxy) {
		return nil, serr(server, ErrAgentTooOld)
	}
	if lease.HasCap(agent.CapDNS01) { // an older agent refuses the field
		return lease.Ops.CertStatusFailures(ctx, hosts)
	}
	return lease.Ops.CertStatus(ctx, hosts)
}

// domainGateConflict words a refusal of a server's route list as a 409.
func domainGateConflict(err error, server string) error {
	if errors.Is(err, ErrAgentTooOld) {
		return actions.ConflictCode("server_no_proxy", "%s cannot serve domains: its agent runs without --proxy (or needs an upgrade). Restart it with serverdock agent --proxy, then add the domain", agent.CleanText(server, 64))
	}
	return gateConflict(err)
}

// proxyGate refuses with a 409 unless the server is connected, synced and lists the proxy.
func (d *svcDeps) proxyGate(ctx context.Context, server string) error {
	if err := d.Gate.Check(ctx, RemoteServer(server), agent.CapProxy); err != nil {
		return domainGateConflict(err, server)
	}
	return nil
}

// dns01Gate refuses a server whose agent does not ask for DNS-01 records.
func (d *svcDeps) dns01Gate(ctx context.Context, server string) error {
	err := d.Gate.Check(ctx, RemoteServer(server), agent.CapProxy, agent.CapDNS01)
	if errors.Is(err, ErrAgentTooOld) {
		return actions.ConflictCode("server_agent_old", "%s needs a newer agent for a certificate by DNS check: upgrade it first", agent.CleanText(server, 64))
	}
	if err != nil {
		return domainGateConflict(err, server)
	}
	return nil
}

// serverOfServiceID is the server a service runs on ("" for this server).
func (d *svcDeps) serverOfServiceID(ctx context.Context, service int64) (string, error) {
	var n sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return n.String, err
}

// serverOfDomain is the server of the service a domain belongs to ("" for this server or for a
// name that has no row: the caller's own lookup reports that).
func (d *svcDeps) serverOfDomain(ctx context.Context, name string) (string, error) {
	var n sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT p.server_name FROM domains dm JOIN services s ON s.id = dm.service_id JOIN projects p ON p.id = s.project_id WHERE dm.name = ?`, name).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return n.String, err
}

// refuseRemoteDomain refuses a change that is not available yet for a domain of a service on
// another server (only add and remove are).
func (d *svcDeps) refuseRemoteDomain(ctx context.Context, name string) error {
	server, err := d.serverOfDomain(ctx, name)
	if err != nil {
		return err
	}
	if server != "" {
		return actions.Conflict("this change is not available for domains on other servers yet (%s)", agent.CleanText(server, 64))
	}
	return nil
}
