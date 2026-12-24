package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// slot is one container of a deploy (plan 0043, A). k counts from 1 over all of them:
// the main process's copies first, then each extra process's. replica counts from 1 within
// its process; process "" is the main one.
type slot struct {
	k       int
	process string
	replica int
}

// slotsOf is the containers a deploy with these copies and processes has, in order.
// replicas 0 means 1.
func slotsOf(replicas int, processes []Process) []slot {
	out := []slot{}
	add := func(process string, n int) {
		for i := 1; i <= n; i++ {
			out = append(out, slot{k: len(out) + 1, process: process, replica: i})
		}
	}
	add("", max(replicas, 1))
	for _, p := range processes {
		add(p.Name, p.Replicas)
	}
	return out
}

// label is how a container is named to a person: "web.2", "worker.1".
func (i slot) label() string {
	return cmp.Or(i.process, mainProcess) + "." + strconv.Itoa(i.replica)
}

// mainProcess is the name of the service's own process.
const mainProcess = "web"

// member is one container of the deploy that is running.
type member struct {
	slot
	name   string // the container's name
	ip     string
	cid    string // the container's id, once known
	sent   bool   // a create was sent for it
	create agentops.CreateArgs
	health SnapHealth
	port   int // 0: a process with no HTTP entry
	memory int // its memory limit in MB, 0: none

	// The restart count when its health gate began (plan 0005 step 10): with
	// unless-stopped Docker restarts an OOM-killed container within about 100 ms and
	// clears OOMKilled, so a count that grows is how the gate sees it.
	restartBase  int
	restartKnown bool
	grewAt       time.Time // when the gate first saw a restart with no oom event yet (zero: not seen)
	passes       int
	lastErr      string
	passed       bool
}

// parallelContainers is how many containers are stopped or removed at once.
const parallelContainers = 5

// inParallel runs fn(0..n-1), at most parallelContainers at a time, and waits.
func inParallel(n int, fn func(i int)) {
	if n == 1 {
		fn(0) // the single container of an ordinary app: nothing changes, not even the goroutine
		return
	}
	var wg sync.WaitGroup
	gate := make(chan struct{}, parallelContainers)
	for i := range n {
		gate <- struct{}{}
		wg.Go(func() {
			defer func() { <-gate }()
			fn(i)
		})
	}
	wg.Wait()
}

// logContainer is the one rule for which container's output the deploy's log keeps (there
// is one file per deploy): after a failure the one that failed (want, its name), otherwise
// container 1. names are the containers there are, by id. With none of those among them it
// is the first by name, and "" for no container.
func logContainer(names map[string]string, want string) string {
	best, bestName := "", ""
	rank := func(name string) int {
		switch {
		case want != "" && name == want:
			return 0
		case !furtherName().MatchString(name):
			return 1
		}
		return 2
	}
	for id, name := range names {
		if best == "" || rank(name) < rank(bestName) || rank(name) == rank(bestName) && (name < bestName || name == bestName && id < best) {
			best, bestName = id, name
		}
	}
	return best
}

var furtherName = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`-i[0-9]+$`) })

// checkContainers is where a queued deploy is refused for the limits of its project and
// server (plan 0043, "Limits"). The check stage asks again, and asks the server's agent.
func checkContainers(ctx context.Context, q queryer, service int64, f frozen) error {
	if err := unservedStatic(f.static); err != nil {
		return actions.Conflict("%v", err)
	}
	return containerLimits(ctx, q, service, len(slotsOf(f.replicas, f.processes)))
}

// containerLimits refuses a service that wants n containers where that is more than one
// and the project or the server would have too many. A service with one container is never
// refused, whatever is already there.
func containerLimits(ctx context.Context, q queryer, service int64, n int) error {
	if n <= 1 {
		return nil
	}
	var database bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM databases WHERE service_id = ?1) OR EXISTS (SELECT 1 FROM db_poolers WHERE service_id = ?1)`,
		service).Scan(&database); err != nil {
		return err
	}
	if database {
		return actions.Conflict("a managed database and its connection pooler run one container")
	}
	// Every other service counts with the larger of what is saved and what is live.
	rows, err := q.QueryContext(ctx, `SELECT s.project_id = me.project_id, s.replicas, s.processes_json,
		(SELECT count(*) FROM deploy_instances i WHERE i.deploy_id = s.active_deploy_id)
		FROM services s JOIN projects p ON p.id = s.project_id,
		(SELECT s2.project_id, p2.server_name FROM services s2 JOIN projects p2 ON p2.id = s2.project_id WHERE s2.id = ?1) me
		WHERE s.id <> ?1 AND s.static_json IS NULL AND ifnull(p.server_name, '') = ifnull(me.server_name, '') COLLATE NOCASE`, service)
	if err != nil {
		return err
	}
	defer rows.Close()
	project, server := n, n
	for rows.Next() {
		var same bool
		var replicas, live int
		var raw sql.NullString
		if err := rows.Scan(&same, &replicas, &raw, &live); err != nil {
			return err
		}
		var processes []Process
		if raw.Valid {
			if err := json.Unmarshal([]byte(raw.String), &processes); err != nil {
				return errors.New("the stored processes cannot be read")
			}
		}
		count := max(len(slotsOf(replicas, processes)), live)
		server += count
		if same {
			project += count
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if project > MaxContainersPerProject {
		return actions.Conflict("the project would have %d containers, more than %d: lower the copies of a service", project, MaxContainersPerProject)
	}
	if server > MaxContainersPerServer {
		return actions.Conflict("the server would have %d containers, more than %d: lower the copies of a service", server, MaxContainersPerServer)
	}
	return nil
}

// liveContainer is one container of a service's live version.
type liveContainer struct {
	ID, IP  string
	Process string // "" is the main process (web)
	Grace   int    // the version's stop grace
	Running bool   // running or restarting
}

// liveVersion is every container of the service's live deploy, running or not: the web
// copies and the extra processes, the web ones first, each kind in the order of its copies.
// The list is Docker's (only containers that are ours and carry this service and deploy);
// one that is missing is not in it. An error means Docker or the database did not answer.
func (r *Runner) liveVersion(ctx context.Context, service, deploy int64) ([]liveContainer, error) {
	lctx, cancel := context.WithTimeout(ctx, RemoveBound)
	defer cancel()
	var grace int
	var raw string
	if err := r.cfg.DB.R.QueryRowContext(lctx, `SELECT snapshot_json FROM deploys WHERE id = ?`, deploy).Scan(&raw); err != nil {
		return nil, err
	}
	if snap, err := ParseSnapshot(raw); err == nil {
		grace = snap.StopGraceS
	}
	type at struct {
		process string
		k       int
	}
	where := map[string]at{}
	rows, err := r.cfg.DB.R.QueryContext(lctx, `SELECT ip, process, k FROM deploy_instances WHERE deploy_id = ?`, deploy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ip string
		var a at
		if err := rows.Scan(&ip, &a.process, &a.k); err != nil {
			return nil, err
		}
		where[ip] = a
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	list, err := r.cfg.Ops.ContainerList(lctx)
	if err != nil {
		return nil, err
	}
	svc, dep := strconv.FormatInt(service, 10), strconv.FormatInt(deploy, 10)
	var out []liveContainer
	for _, c := range list.Containers {
		if c.Unowned || c.Labels.Service != svc || c.Labels.Deploy != dep {
			continue
		}
		st, err := r.cfg.Ops.ContainerInspect(lctx, c.ID)
		if agentops.IsCode(err, agent.CodeNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Owned || st.ID != c.ID || st.Labels[agentops.LabelService] != svc || st.Labels[agentops.LabelDeploy] != dep {
			continue
		}
		out = append(out, liveContainer{ID: c.ID, IP: st.ConfiguredIP, Process: where[st.ConfiguredIP].process, Grace: grace,
			Running: st.Running || st.Restarting})
	}
	slices.SortFunc(out, func(a, b liveContainer) int {
		x, y := where[a.IP], where[b.IP]
		return cmp.Or(cmp.Compare(x.k, y.k), strings.Compare(a.ID, b.ID))
	})
	return out, nil
}
