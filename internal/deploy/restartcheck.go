package deploy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// The check after a restart (plan 0023 D8): two minutes after the latest detected restart a
// system job looks at every live service once. It reads the state map (no Docker call) and
// runs the service's own health check (up to 3 tries 5 s apart), under one deadline. It
// changes nothing, and it never claims the services are healthy without looking.

const (
	// ActionRestartCheck is the system-only action that records a finished check.
	ActionRestartCheck = "system.restart_check"

	restartCheckDeadline = 120 * time.Second
	restartCheckTries    = 3
	restartCheckGap      = 5 * time.Second
	restartCheckMax      = 200

	whyBusy     = "a deploy, restart or delete was running"
	whyTime     = "time ran out"
	whyTooMany  = "more than 200 services"
	whyNoAnswer = "health check failed (no answer)"
	whyUnknown  = "its state was not known yet"
	// Of an app whose health is Docker's own check.
	whyStarting  = "its health check has not finished yet"
	whyUnread    = "its health check could not be read"
	whyUnhealthy = "health check failed (its own check says unhealthy)"
	whyNoCheck   = "health check failed (it has no health check)"

	// restartCountMax is the largest count the audit row and the activity list accept.
	restartCountMax = 9999
)

// ErrServicesNotHealthy is the error of a recorded check that found a service that did not
// come back: it makes the audit result "error". RunJob does not treat it as a failure of the job.
var ErrServicesNotHealthy = errors.New("some services did not come back healthy")

// ServiceWhy is a service and the fixed words that say why it is listed.
type ServiceWhy struct {
	Service string // "<project>/<service>"
	Why     string
}

// RestartCheckReport is what one finished check found.
type RestartCheckReport struct {
	First, Latest RestartEvent
	Events        int
	StartedAt     time.Time
	Checked       int
	Healthy       int
	DockerDown    bool
	Bad           []ServiceWhy
	NotChecked    []ServiceWhy
	// Stopped counts the services that are stopped on purpose (plan 0052): left out.
	Stopped int
}

// HealthChecker is the one agent op the check uses.
type HealthChecker interface {
	HealthCheck(ctx context.Context, a agentops.HealthArgs) (agentops.HealthResult, error)
}

type liveService struct {
	id       int64
	ref      string
	deploy   int64
	ip       string
	snapshot string
	// The addresses of the deploy's containers (plan 0043): the main process's, which are
	// asked, and the extra processes', which only have to run.
	main, extra []string
}

func (rw *RestartWatch) liveServices(ctx context.Context) ([]liveService, error) {
	rows, err := rw.d.DB.R.QueryContext(ctx, `SELECT s.id, p.name, s.name, d.id, COALESCE(d.ip, ''), d.snapshot_json
		FROM services s JOIN projects p ON p.id = s.project_id JOIN deploys d ON d.id = s.active_deploy_id
		WHERE s.active_deploy_id IS NOT NULL AND p.server_name IS NULL AND s.static_json IS NULL AND s.stopped_at IS NULL ORDER BY s.id`) // a static site has no container
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []liveService
	for rows.Next() {
		var l liveService
		var proj, name string
		if err := rows.Scan(&l.id, &proj, &name, &l.deploy, &l.ip, &l.snapshot); err != nil {
			return nil, err
		}
		l.ref = proj + "/" + name
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, rw.addresses(ctx, out)
}

// addresses fills in where each service's containers are, in one query. A deploy with no
// copies on record keeps its one address.
func (rw *RestartWatch) addresses(ctx context.Context, list []liveService) error {
	rows, err := rw.d.DB.R.QueryContext(ctx, `SELECT i.deploy_id, i.process, i.ip FROM deploy_instances i
		JOIN services s ON s.active_deploy_id = i.deploy_id WHERE s.active_deploy_id IS NOT NULL ORDER BY i.deploy_id, i.k`)
	if err != nil {
		return err
	}
	defer rows.Close()
	at := map[int64]*liveService{}
	for i := range list {
		at[list[i].deploy] = &list[i]
	}
	for rows.Next() {
		var deploy int64
		var process, ip string
		if err := rows.Scan(&deploy, &process, &ip); err != nil {
			return err
		}
		switch l := at[deploy]; {
		case l == nil:
		case process == "":
			l.main = append(l.main, ip)
		default:
			l.extra = append(l.extra, ip)
		}
	}
	for i := range list {
		if len(list[i].main) == 0 {
			list[i].main = []string{list[i].ip}
		}
	}
	return rows.Err()
}

// busySet lists the services that have a queued or running job, in one query (a failed look
// returns ok=false: nothing is claimed then).
func (rw *RestartWatch) busySet(ctx context.Context, list []liveService) (busy map[string]bool, ok bool) {
	if len(list) == 0 {
		return nil, true
	}
	args := make([]any, len(list))
	marks := make([]byte, 0, 2*len(list))
	for i, l := range list {
		args[i] = fmt.Sprintf("service:%d", l.id)
		if i > 0 {
			marks = append(marks, ',')
		}
		marks = append(marks, '?')
	}
	rows, err := rw.d.DB.R.QueryContext(ctx, `SELECT DISTINCT lock_key FROM jobs WHERE state IN ('running', 'queued') AND lock_key IN (`+string(marks)+`)`, args...)
	if err != nil {
		return nil, false
	}
	defer rows.Close()
	busy = map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, false
		}
		busy[k] = true
	}
	return busy, rows.Err() == nil
}

// stateOf is the state the control plane derives for a live service (svcDeps.state's rules).
func (rw *RestartWatch) stateOf(l liveService, snap []Container) string {
	rt := rw.d.Routes
	if rt == nil || !rt.Ready() || rt.State().Unknown(l.id) {
		return ServiceUnknown
	}
	seen := false
	state := map[string]string{} // by address
	for _, c := range snap {
		if c.Service != l.id || c.Deploy != l.deploy {
			continue
		}
		seen = true
		if c.IP != "" {
			state[c.IP] = c.State
		}
	}
	// Running only when every container of the live deploy runs.
	out := ServiceRunning
	for _, ip := range slices.Concat(l.main, l.extra) {
		switch state[ip] {
		case StateRunning:
		case StateRestarting:
			out = ServiceRestarting
		default:
			if seen {
				return ServiceExited
			}
			return ServiceMissing
		}
	}
	return out
}

// probe runs the deploy's own health check: running passes as it is; tcp and http run the
// agent's check against the deploy's address, up to 3 tries 5 s apart (one pass is enough).
// A check of Docker's own is asked once, of the container. Every copy of the main process is
// asked. Both results are "" when healthy; why is the fixed words of a failure, unchecked
// those of a look that gave no answer.
func (rw *RestartWatch) probe(ctx context.Context, l liveService, containers []Container, deadline time.Time) (why, unchecked string) {
	if snap, err := ParseSnapshot(l.snapshot); err == nil && snap.Health.Kind == HealthContainer {
		return rw.ownChecks(ctx, l, containers, deadline)
	}
	for _, ip := range l.main {
		w, ok := rw.probeAt(ctx, l, ip, deadline)
		if !ok {
			return "", whyTime
		}
		if w != "" {
			return w, ""
		}
	}
	return "", ""
}

// ownChecks asks what Docker's health check says of each copy. One bad copy decides.
func (rw *RestartWatch) ownChecks(ctx context.Context, l liveService, containers []Container, deadline time.Time) (why, unchecked string) {
	for _, ip := range l.main {
		i := slices.IndexFunc(containers, func(c Container) bool { return c.Service == l.id && c.Deploy == l.deploy && c.IP == ip })
		if i < 0 || rw.d.Ops == nil {
			unchecked = whyUnread
			continue
		}
		if !rw.d.Now().Before(deadline) {
			return "", whyTime
		}
		cctx, cancel := context.WithTimeout(ctx, time.Duration(agentops.MaxHealthMS+2000)*time.Millisecond)
		res, err := rw.d.Ops.HealthCheck(cctx, agentops.HealthArgs{Target: containers[i].ID, Kind: agentops.KindContainer})
		cancel()
		switch {
		case err != nil:
			unchecked = whyUnread
		case res.OK:
		case strings.HasPrefix(res.Err, agentops.HealthStarting):
			unchecked = whyStarting
		case res.Err == agentops.NoHealthCheck:
			return whyNoCheck, ""
		default:
			return whyUnhealthy, ""
		}
	}
	return "", unchecked
}

func (rw *RestartWatch) probeAt(ctx context.Context, l liveService, ip string, deadline time.Time) (why string, ok bool) {
	snap, err := ParseSnapshot(l.snapshot)
	if err != nil {
		return "", true // not readable: the state map's word stands
	}
	h := snap.Health
	if h.Kind == "running" || (h.Kind != "http" && h.Kind != "tcp") || snap.ContainerPort < 1 || ip == "" || rw.d.Ops == nil {
		return "", true
	}
	kind := agentops.KindTCP
	if h.Kind == "http" {
		kind = agentops.KindHTTP
	}
	target := net.JoinHostPort(ip, strconv.Itoa(snap.ContainerPort))
	why = whyNoAnswer
	for try := range restartCheckTries {
		if try > 0 {
			if !rw.d.Now().Add(restartCheckGap).Before(deadline) {
				return why, false
			}
			if err := rw.d.Sleep(ctx, restartCheckGap); err != nil {
				return why, false
			}
		}
		cctx, cancel := context.WithTimeout(ctx, time.Duration(agentops.MaxHealthMS+2000)*time.Millisecond)
		res, err := rw.d.Ops.HealthCheck(cctx, agentops.HealthArgs{Target: target, Kind: kind, Path: h.Path, TimeoutMS: agentops.MaxHealthMS})
		cancel()
		switch {
		case err == nil && res.OK:
			return "", true
		case err == nil && res.Status > 0:
			why = fmt.Sprintf("health check failed (HTTP %d)", res.Status)
		default:
			why = whyNoAnswer
		}
	}
	return why, true
}

// check looks at every live service once.
func (rw *RestartWatch) check(ctx context.Context, started time.Time) (RestartCheckReport, error) {
	rep := RestartCheckReport{StartedAt: started}
	if rw.d.Up != nil && !rw.d.Up() {
		rep.DockerDown = true
		return rep, nil
	}
	list, err := rw.liveServices(ctx)
	if err != nil {
		return rep, err
	}
	if err := rw.d.DB.R.QueryRowContext(ctx, `SELECT COUNT(*) FROM services s JOIN projects p ON p.id = s.project_id
		WHERE s.stopped_at IS NOT NULL AND p.server_name IS NULL`).Scan(&rep.Stopped); err != nil {
		return rep, err
	}
	deadline := started.Add(restartCheckDeadline)
	busy, busyOK := rw.busySet(ctx, list)
	var snap []Container // one copy of the state map for the whole check
	if rw.d.Routes != nil {
		snap = rw.d.Routes.State().snapshot()
	}
	for i, l := range list {
		switch {
		case i >= restartCheckMax:
			rep.NotChecked = append(rep.NotChecked, ServiceWhy{l.ref, whyTooMany})
			continue
		case !rw.d.Now().Before(deadline):
			rep.NotChecked = append(rep.NotChecked, ServiceWhy{l.ref, whyTime})
			continue
		case !busyOK || busy[fmt.Sprintf("service:%d", l.id)]:
			rep.NotChecked = append(rep.NotChecked, ServiceWhy{l.ref, whyBusy})
			continue
		}
		rep.Checked++
		st := rw.stateOf(l, snap)
		if st == ServiceUnknown {
			// Nothing was looked at: not a failure, and never counted as checked.
			rep.Checked--
			rep.NotChecked = append(rep.NotChecked, ServiceWhy{l.ref, whyUnknown})
			continue
		}
		if st != ServiceRunning {
			rep.Bad = append(rep.Bad, ServiceWhy{l.ref, st})
			continue
		}
		why, unchecked := rw.probe(ctx, l, snap, deadline)
		switch {
		case unchecked != "":
			rep.Checked--
			rep.NotChecked = append(rep.NotChecked, ServiceWhy{l.ref, unchecked})
		case why != "":
			rep.Bad = append(rep.Bad, ServiceWhy{l.ref, why})
		default:
			rep.Healthy++
		}
	}
	return rep, nil
}

// RestartCheckIn is the input of system.restart_check: the latest restart and what the
// check found, as counts. The text of what was found never enters the audit row.
type RestartCheckIn struct {
	What       string `json:"what" doc:"docker, server or docker_connection"`
	At         string `json:"at" doc:"when the latest restart happened, RFC 3339 (when it was noticed, if its time was not known)"`
	Checked    int    `json:"checked" doc:"services that were looked at"`
	Healthy    int    `json:"healthy" doc:"services that were healthy"`
	Bad        int    `json:"bad" doc:"services that did not come back healthy"`
	NotChecked int    `json:"not_checked" doc:"services that were not looked at"`
	DockerDown bool   `json:"docker_down,omitempty" doc:"Docker did not answer, so no service could be checked"`
}

// Validate implements actions.Validator.
func (in RestartCheckIn) Validate() error {
	if err := validateRestartEvent(in.What, in.At); err != nil {
		return err
	}
	for _, n := range []int{in.Checked, in.Healthy, in.Bad, in.NotChecked} {
		if n < 0 || n > restartCountMax {
			return errors.New("the counts must be 0..9999")
		}
	}
	return nil
}

// RestartCheckOut is the output of system.restart_check.
type RestartCheckOut struct {
	Recorded bool `json:"recorded"`
}

func registerRestartCheckAction(reg *actions.Registry) {
	actions.Register(reg, actions.Def[RestartCheckIn, RestartCheckOut]{
		Name: ActionRestartCheck, Summary: "Record the result of the check that ran after Docker or the server restarted (only ServerDock itself can run this, as the system).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, ConsoleOnly: true,
		System: "record what the restart check found: how many services did not come back healthy (plan 0023)",
		Target: func(in RestartCheckIn) string {
			if in.DockerDown {
				return in.What + " docker_down"
			}
			return in.What + " " + strconv.Itoa(in.Bad)
		},
		Execute: func(_ context.Context, _ actions.Call, in RestartCheckIn) (RestartCheckOut, error) {
			if in.Bad > 0 || in.DockerDown {
				return RestartCheckOut{}, ErrServicesNotHealthy
			}
			return RestartCheckOut{Recorded: true}, nil
		},
	})
}

func parsePoint(p jobs.RestartPoint) (RestartEvent, error) {
	t, err := time.Parse(time.RFC3339, p.At)
	if err != nil {
		return RestartEvent{}, err
	}
	switch p.What {
	case RestartDocker, RestartServer, RestartConnection:
	default:
		return RestartEvent{}, errors.New("not a restart kind")
	}
	return RestartEvent{What: p.What, At: t.UTC(), Unknown: p.Unknown}, nil
}

// RunJob is the restart_check job: look at every service, record the result as the system,
// and report it (the alert). The job itself succeeds even when services are not healthy:
// that is the answer, not a failure of the check.
func (rw *RestartWatch) RunJob(ctx context.Context, j jobs.Job) error {
	var p jobs.RestartCheckPayload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return fmt.Errorf("the restart check payload is not valid: %w", err)
	}
	first, err := parsePoint(p.First)
	if err != nil {
		return fmt.Errorf("the restart check payload is not valid: %w", err)
	}
	latest, err := parsePoint(p.Latest)
	if err != nil {
		return fmt.Errorf("the restart check payload is not valid: %w", err)
	}
	rep, err := rw.check(ctx, rw.d.Now())
	if err != nil {
		return fmt.Errorf("the services could not be listed: %w", err)
	}
	rep.First, rep.Latest, rep.Events = first, latest, max(p.Events, 1)
	raw, _ := json.Marshal(RestartCheckIn{What: latest.What, At: latest.At.Format(time.RFC3339), Checked: min(rep.Checked, restartCountMax), Healthy: min(rep.Healthy, restartCountMax),
		Bad: min(len(rep.Bad), restartCountMax), NotChecked: min(len(rep.NotChecked), restartCountMax), DockerDown: rep.DockerDown})
	if _, err := rw.d.Act.Invoke(ctx, ActionRestartCheck, raw, actions.Options{RequestID: jobs.RequestID(j.ID, j.Attempt)}); err != nil && !errors.Is(err, ErrServicesNotHealthy) {
		rw.d.Log.Warn("the restart check could not be recorded", "err", err.Error())
	}
	if rw.d.Report != nil {
		rw.d.Report(rep)
	}
	return nil
}
