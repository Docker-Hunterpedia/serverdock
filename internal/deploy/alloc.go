package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Failure codes of the allocator (deploy reason codes).
const (
	CodeDocker          = "docker"            // Docker is unreachable or failed: transient, retried
	CodeIPPoolExhausted = "ip_pool_exhausted" // no free static address: permanent
	CodeAppSubnet       = "app_subnet"        // the app subnet overlaps the host, or the network drifted: permanent
)

// Error is a deploy failure with a reason code.
type Error struct {
	Code string
	Msg  string
	// Retryable is true for a transient failure; the runner wraps it with jobs.Retryable.
	Retryable bool
	Err       error
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Err }

// ErrorCode returns the code of an *Error in err's chain, or "".
func ErrorCode(err error) string {
	var de *Error
	if errors.As(err, &de) {
		return de.Code
	}
	return ""
}

// Lister is what the allocator reads from Docker: *agentops.Client.
type Lister interface {
	ContainerList(ctx context.Context) (agentops.ListResult, error)
	NetworkInspect(ctx context.Context) (agentops.UsedAddrs, error)
}

// SubnetSource is the recorded subnet and its overlap check: *AppNet.
type SubnetSource interface {
	Subnet(ctx context.Context) (netip.Prefix, error)
	Check(ctx context.Context) error
}

// Allocator hands out static container addresses on the app network. One
// allocation runs at a time (the allocation lock), and each one asks Docker
// afresh, so a stale state map can never hand out a held address.
type Allocator struct {
	st     *store.Store
	docker Lister
	subnet SubnetSource
	mu     *sync.Mutex
	// server is "" for this server's allocator, else the enrolled server's name: its addresses
	// are the ones recorded for deploys of that server (plan 0031 D6 item 2).
	server string

	beforeWrite func(ip netip.Addr) // test hook: runs before the address is written
}

// NewAllocator returns an Allocator.
func NewAllocator(st *store.Store, docker Lister, subnet SubnetSource) *Allocator {
	return &Allocator{st: st, docker: docker, subnet: subnet, mu: &sync.Mutex{}}
}

// NewServerAllocator is the allocator of an enrolled server: its app subnet, its own network
// and the deploys recorded for it. mu is that server's allocation lock, shared by every job
// of the server (the caller keeps one per server).
func NewServerAllocator(st *store.Store, docker Lister, subnet SubnetSource, server string, mu *sync.Mutex) *Allocator {
	return &Allocator{st: st, docker: docker, subnet: subnet, mu: mu, server: server}
}

// Allocate is AllocateAll for a deploy with one container.
func (a *Allocator) Allocate(ctx context.Context, deployID int64) (netip.Addr, error) {
	ips, err := a.AllocateAll(ctx, deployID, slotsOf(1, nil))
	if err != nil {
		return netip.Addr{}, err
	}
	return ips[0], nil
}

// AllocateAll picks a free static address for each container of deployID and records them
// in deploy_instances, and the first in deploys.ip, in one transaction: all or none (plan
// 0043). The deploy must be queued or running. An address is held (never handed out) when
// any of these is true:
//   - its deploy is some service's active deploy, or is queued or running
//     (the database);
//   - a container with our instance label still exists with it as its configured
//     address, in any state (a fresh container_list with all states, so a stopped
//     or exited container still holds it);
//   - network_inspect shows it in use (a hand-attached container).
//
// The unique indexes deploys_ip_live and deploy_instances_ip_live back the lock up: two
// live deploys with one address are impossible even if the lock were bypassed. Docker
// unreachable is a retryable CodeDocker; no free address is CodeIPPoolExhausted.
func (a *Allocator) AllocateAll(ctx context.Context, deployID int64, slots []slot) ([]netip.Addr, error) {
	a.mu.Lock()
	lockTaken(lockAlloc, a, 0)
	defer func() {
		lockReleased(lockAlloc, a, 0)
		a.mu.Unlock()
	}()

	if err := a.subnet.Check(ctx); err != nil {
		var oe *OverlapError
		if errors.As(err, &oe) {
			return nil, &Error{Code: CodeAppSubnet, Msg: oe.Error(), Err: err}
		}
		return nil, dockerErr(ctx, "the app subnet could not be checked", err)
	}
	subnet, err := a.subnet.Subnet(ctx)
	if err != nil {
		return nil, dockerErr(ctx, "the app subnet is not known yet", err)
	}
	list, err := a.docker.ContainerList(ctx)
	if err != nil {
		return nil, dockerErr(ctx, "Docker could not list the containers", err)
	}
	used, err := a.docker.NetworkInspect(ctx)
	switch {
	case agentops.IsCode(err, agent.CodeConflict):
		return nil, &Error{Code: CodeIPPoolExhausted, Msg: "the app network has more addresses in use than ServerDock can track", Err: err}
	case err != nil:
		return nil, dockerErr(ctx, "Docker could not inspect the app network", err)
	}
	if used.Subnet != subnet.String() {
		return nil, &Error{Code: CodeAppSubnet, Msg: fmt.Sprintf("the app network's subnet is %s but %s is recorded: restore that subnet or recreate the network", used.Subnet, subnet)}
	}

	held := map[netip.Addr]bool{}
	hold := func(s string) {
		if ip, err := netip.ParseAddr(s); err == nil {
			held[ip] = true
		}
	}
	for _, c := range list.Containers {
		hold(c.ConfiguredIP)
		hold(c.IP) // a running container's actual address, in case the configured one is missing
	}
	for _, ip := range used.Used {
		hold(ip)
	}
	// This server's addresses only: another server's apps live in another network (plan 0031 D5).
	rows, err := a.st.R.QueryContext(ctx, `SELECT ip FROM deploys WHERE ip IS NOT NULL AND id <> ?1 AND ifnull(server_name, '') = ?2 COLLATE NOCASE
		AND (status IN ('queued', 'running') OR id IN (SELECT active_deploy_id FROM services WHERE active_deploy_id IS NOT NULL))
		UNION ALL SELECT ip FROM deploy_instances WHERE deploy_id <> ?1 AND ifnull(server_name, '') = ?2 COLLATE NOCASE
		AND (live = 1 OR deploy_id IN (SELECT active_deploy_id FROM services WHERE active_deploy_id IS NOT NULL))`, deployID, a.server)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			rows.Close()
			return nil, err
		}
		hold(s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	info := dockerapi.NetworkInfo{Subnet: used.Subnet, Gateway: used.Gateway, IPRange: used.IPRange}
	next := subnet.Masked().Addr().Next().Next()
	free := func() (netip.Addr, bool) {
		for ; subnet.Contains(next); next = next.Next() {
			if held[next] || agentops.StaticAddr(info, next) != nil {
				continue
			}
			ip := next
			next = next.Next()
			return ip, true
		}
		return netip.Addr{}, false
	}
	exhausted := &Error{Code: CodeIPPoolExhausted, Msg: "no free address is left on the app network (" + subnet.String() + ")"}
	first, ok := free()
	if !ok {
		return nil, exhausted
	}
	if a.beforeWrite != nil {
		a.beforeWrite(first)
	}
	ips, err := a.record(ctx, deployID, slots, first, free)
	if errors.Is(err, errNoAddress) {
		return nil, exhausted
	}
	return ips, err
}

var errNoAddress = errors.New("deploy: not enough free addresses")

// record writes the addresses of the deploy, starting at first. An address that a unique
// index says another live deploy has is passed over. Nothing is kept unless every slot
// got one.
func (a *Allocator) record(ctx context.Context, deployID int64, slots []slot, first netip.Addr, free func() (netip.Addr, bool)) ([]netip.Addr, error) {
	ips := make([]netip.Addr, 0, len(slots))
	err := a.st.WriteTx(ctx, func(tx *sql.Tx) error {
		// A retry gets new addresses: the rows of the attempt before are written again.
		if _, err := tx.ExecContext(ctx, `DELETE FROM deploy_instances WHERE deploy_id = ?`, deployID); err != nil {
			return err
		}
		ip, ok := first, true
		for _, s := range slots {
			for {
				if !ok {
					return errNoAddress
				}
				taken, err := recordOne(ctx, tx, deployID, s, ip)
				if err != nil {
					return err
				}
				if !taken {
					ips = append(ips, ip)
					ip, ok = free()
					break
				}
				ip, ok = free()
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return ips, nil
}

// recordOne writes one container's address. taken is true when another live deploy has it.
func recordOne(ctx context.Context, tx *sql.Tx, deployID int64, s slot, ip netip.Addr) (taken bool, err error) {
	unique := func(err error) bool { return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed") }
	var res sql.Result
	if s.k == 1 { // deploys.ip stays container 1's address, so its readers work
		res, err = tx.ExecContext(ctx, `UPDATE deploys SET ip = ? WHERE id = ? AND status IN ('queued', 'running')`, ip.String(), deployID)
	} else {
		res, err = tx.ExecContext(ctx, `UPDATE deploys SET id = id WHERE id = ? AND status IN ('queued', 'running')`, deployID)
	}
	if unique(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return false, fmt.Errorf("deploy %d is not queued or running", deployID)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO deploy_instances(deploy_id, k, process, replica, server_name, ip)
		SELECT id, ?, ?, ?, server_name, ? FROM deploys WHERE id = ?`, s.k, s.process, s.replica, ip.String(), deployID)
	if unique(err) {
		return true, nil
	}
	return false, err
}

// dockerErr is the retryable failure for an unreachable Docker; a cancelled or
// expired context is returned as it is.
func dockerErr(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return &Error{Code: CodeDocker, Msg: what + ": " + agent.CleanText(err.Error(), 200), Retryable: true, Err: err}
}
