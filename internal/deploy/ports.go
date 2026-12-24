package deploy

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Public ports (plan 0043, D): what the routes send to the forwarder. The actions are in
// portactions.go.

// forward is one saved port forward that may be opened.
type forward struct {
	id       int64
	database bool
}

// forwardsToOpen lists the forwards that may be open. A held one (since a state restore,
// until an admin confirms it) is never among them. An error means none may be opened.
func forwardsToOpen(ctx context.Context, q queryer) ([]forward, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, mode <> 'plain' FROM port_forwards WHERE held = 0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []forward
	for rows.Next() {
		var f forward
		if err := rows.Scan(&f.id, &f.database); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DatabaseAccessOpen reports whether any database of this server may be reached from
// outside. The local agent asks before it starts a container made with raw sockets.
func DatabaseAccessOpen(ctx context.Context, db *sql.DB) (bool, error) {
	list, err := forwardsToOpen(ctx, db)
	return slices.ContainsFunc(list, func(f forward) bool { return f.database }), err
}

// PortsAgent is what opens the public ports of this server: *agentops.Client.
type PortsAgent interface {
	PortsApply(ctx context.Context, forwards []agentops.PortForward, retry bool) ([]agentops.PortStatus, error)
	PortsRead(ctx context.Context) ([]agentops.PortTrace, error)
}

// portsState is what one server's routes keep about its forwarder. A nil func is "there is
// nothing to send, and so nothing left to close". All but agent is under the route lock.
type portsState struct {
	before, after func(context.Context) error
	confirm       func(context.Context, int64) error

	agent   PortsAgent
	sent    []agentops.PortForward // the list the agent last confirmed
	unknown bool                   // send again: the agent may not hold sent
	unsure  map[int64]bool         // services that a send without an answer named
	retry   bool                   // the next send binds the failed ports again
}

// portsBefore runs before a proxy_apply, under the route lock: forwards that are gone or
// lost their target are closed first. portsAfter sends the full list after it.
func (r *Routes) portsBefore(ctx context.Context) error {
	if r.ports.before == nil {
		return nil
	}
	return r.ports.before(ctx)
}

func (r *Routes) portsAfter(ctx context.Context) error {
	if r.ports.after == nil {
		return nil
	}
	return r.ports.after(ctx)
}

// portsConfirm returns nil only when the agent's forwards no longer name a container of
// the service other than the one its routes now point at, so the previous one may be
// stopped or removed. A service without a forward always confirms.
func (r *Routes) portsConfirm(ctx context.Context, service int64) error {
	if r.ports.confirm == nil {
		return nil
	}
	return r.ports.confirm(ctx, service)
}

// enablePorts makes these routes send the public ports to a.
func (r *Routes) enablePorts(a PortsAgent) {
	r.ports.agent = a
	r.ports.before, r.ports.after, r.ports.confirm = r.closeForwards, r.sendForwards, r.confirmForwards
}

// closeForwards closes what is gone or points elsewhere now, and opens nothing: a port must
// be free before the proxy takes it, and no old address may stay while the rest is applied.
func (r *Routes) closeForwards(ctx context.Context) error {
	if len(r.ports.sent) == 0 {
		return nil
	}
	want, _, err := r.buildForwards(ctx)
	if err != nil {
		return err
	}
	keep := []agentops.PortForward{}
	for _, old := range r.ports.sent {
		i := slices.IndexFunc(want, func(f agentops.PortForward) bool { return f.Proto == old.Proto && f.Port == old.Port })
		if i >= 0 && want[i].Target == old.Target && want[i].Service == old.Service {
			keep = append(keep, old)
		}
	}
	if len(keep) == len(r.ports.sent) {
		return nil
	}
	return r.applyForwards(ctx, keep, false)
}

// sendForwards makes the agent's ports the ones the database and the containers say.
func (r *Routes) sendForwards(ctx context.Context) error {
	want, _, err := r.buildForwards(ctx)
	if err != nil {
		return err
	}
	if !r.ports.unknown && !r.ports.retry && slices.EqualFunc(want, r.ports.sent, sameForward) {
		return nil
	}
	return r.applyForwards(ctx, want, r.ports.retry)
}

func sameForward(a, b agentops.PortForward) bool {
	return a.Proto == b.Proto && a.Port == b.Port && a.Service == b.Service && a.Target == b.Target &&
		a.Public == b.Public && slices.Equal(a.Allow, b.Allow)
}

func (r *Routes) applyForwards(ctx context.Context, list []agentops.PortForward, retry bool) error {
	if _, err := r.ports.agent.PortsApply(ctx, list, retry); err != nil {
		r.ports.unknown = true
		if r.ports.unsure == nil {
			r.ports.unsure = map[int64]bool{}
		}
		for _, f := range list {
			r.ports.unsure[f.Service] = true
		}
		return fmt.Errorf("applying the public ports: %w", err)
	}
	r.ports.sent, r.ports.unknown, r.ports.unsure = list, false, nil
	return nil
}

func (r *Routes) confirmForwards(ctx context.Context, service int64) error {
	if err := r.acquire(ctx); err != nil {
		return err
	}
	defer r.release()
	named := slices.ContainsFunc(r.ports.sent, func(f agentops.PortForward) bool { return f.Service == service && f.Target != "" })
	if !named && !r.ports.unsure[service] {
		var has bool
		if err := r.db.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM port_forwards WHERE service_id = ?)`, service).Scan(&has); err != nil || !has {
			return err
		}
	}
	return r.syncForwards(ctx, false)
}

// SyncPorts sends the public ports now and reports whether the agent confirmed them; retry
// also tries the ports again that could not be bound.
func (r *Routes) SyncPorts(ctx context.Context, retry bool) error {
	if r.ports.agent == nil {
		return errNoPorts
	}
	if err := r.acquire(ctx); err != nil {
		return err
	}
	defer r.release()
	return r.syncForwards(ctx, retry)
}

var errNoPorts = errors.New("public ports are not available here")

// syncForwards is closeForwards and sendForwards outside an apply. The route lock is held.
func (r *Routes) syncForwards(ctx context.Context, retry bool) error {
	if !r.state.Ready() {
		return ErrRoutesNotReady // nothing has been sent: the ports are closed
	}
	replicas, err := replicaAddrs(ctx, r.db.R)
	if err != nil {
		return err
	}
	r.replicas = replicas
	if err := r.closeForwards(ctx); err != nil {
		return err
	}
	r.ports.retry = retry
	defer func() { r.ports.retry = false }()
	return r.sendForwards(ctx)
}

// buildForwards is the complete list for the agent, in a stable order, and for each closed
// port why it has no target. A forward has a target only while the version its app serves
// has a running container. The route lock is held and r.replicas is loaded.
func (r *Routes) buildForwards(ctx context.Context) ([]agentops.PortForward, map[portName]string, error) {
	rows, err := r.db.R.QueryContext(ctx, `
		SELECT f.proto, f.public_port, f.container_port, f.allow_json, f.public, s.id,
		       s.public_port IS NOT NULL OR EXISTS (SELECT 1 FROM domains x WHERE x.service_id = s.id),
		       COALESCE(s.container_port, 0),
		       COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.container_port') END, 0),
		       COALESCE(s.active_deploy_id, 0), COALESCE(d.ip, '')
		FROM port_forwards f JOIN services s ON s.id = f.service_id JOIN projects p ON p.id = s.project_id
		LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE f.held = 0 AND f.mode = 'plain' AND p.server_name IS NULL ORDER BY f.proto, f.public_port`)
	if err != nil {
		return nil, nil, fmt.Errorf("reading the public ports: %w", err)
	}
	defer rows.Close()
	containers := r.state.snapshot()
	list, why := []agentops.PortForward{}, map[portName]string{}
	for rows.Next() {
		var f agentops.PortForward
		var port, saved, live int
		var deploy int64
		var allow, ip string
		var web bool
		if err := rows.Scan(&f.Proto, &f.Port, &port, &allow, &f.Public, &f.Service, &web, &saved, &live, &deploy, &ip); err != nil {
			return nil, nil, err
		}
		if err := json.Unmarshal([]byte(allow), &f.Allow); err != nil {
			return nil, nil, fmt.Errorf("reading the public ports: %w", err)
		}
		name := portName{f.Proto, f.Port}
		switched := 0
		reason := "the app has no running container"
		if o, ok := r.overrideOf(f.Service); ok {
			switch o.Kind {
			case OverrideMaintenance, OverrideNotRunning:
				deploy, reason = 0, "the app is being deployed or removed"
			case OverrideUpstream:
				deploy, ip, switched = o.Deploy, o.IP, o.Port
			}
		}
		switch {
		// A forward to the web port would go around the logins and protection of the app.
		// A rollback or a saved change can make it one: it is checked at each send.
		case f.Proto == "tcp" && web && (port == saved || port == live || port == switched):
			why[name] = "it is the app's web port now, which is only reached through its domain or public port"
		default:
			if a := r.firstRunning(containers, f.Service, deploy, ip); a != "" {
				f.Target = net.JoinHostPort(a, strconv.Itoa(port))
			} else {
				why[name] = reason
			}
		}
		list = append(list, f)
	}
	return list, why, rows.Err()
}

type portName struct {
	proto string
	port  int
}

// firstRunning is the address of the first running main container of deploy, "" for none.
func (r *Routes) firstRunning(containers []Container, service, deploy int64, ip string) string {
	if deploy <= 0 {
		return ""
	}
	ips := r.replicas[deploy]
	if len(ips) < 2 {
		ips = []string{ip}
	}
	for _, a := range ips {
		if ownContainerIn(containers, service, deploy, a, StateRunning) {
			return a
		}
	}
	return ""
}
