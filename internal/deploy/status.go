package deploy

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
)

// The status of a service whose live version has several containers (plan 0043): it is
// running only when all of them run.

// wantedInstance is one container the live version should have.
type wantedInstance struct {
	slot
	ip string
}

// instancesColumn is the live version's rows of deploy_instances in one column, so that a list
// of services needs no query per service. The process comes last: it is empty for web.
const instancesColumn = `(SELECT group_concat(i.k || ' ' || i.replica || ' ' || i.ip || ' ' || i.process, ';')
	FROM deploy_instances i WHERE i.deploy_id = s.active_deploy_id)`

// parseInstances reads instancesColumn, in the order of k. A row that cannot be read is left out.
func parseInstances(column string) []wantedInstance {
	var out []wantedInstance
	for row := range strings.SplitSeq(column, ";") {
		f := strings.SplitN(row, " ", 4)
		if len(f) != 4 {
			continue
		}
		k, kerr := strconv.Atoi(f[0])
		replica, rerr := strconv.Atoi(f[1])
		if kerr != nil || rerr != nil {
			continue
		}
		out = append(out, wantedInstance{slot{k: k, process: f[3], replica: replica}, f[2]})
	}
	slices.SortFunc(out, func(a, b wantedInstance) int { return cmp.Compare(a.k, b.k) })
	return out
}

// versionInstances is the containers a version should have, in the order of k; none for a
// version made before there were rows.
func versionInstances(ctx context.Context, q rowQuerier, deploy int64) ([]wantedInstance, error) {
	var column sql.NullString
	err := q.QueryRowContext(ctx, `SELECT group_concat(i.k || ' ' || i.replica || ' ' || i.ip || ' ' || i.process, ';')
		FROM deploy_instances i WHERE i.deploy_id = ?`, deploy).Scan(&column)
	return parseInstances(column.String), err
}

// InstanceStatus is one container of the live version of a service that has several.
type InstanceStatus struct {
	Name    string `json:"name" doc:"web.2, worker.1"`
	Process string `json:"process" doc:"web, or the extra process's name"`
	Number  int    `json:"number" doc:"the copy of that process, from 1"`
	State   string `json:"state" doc:"running, restarting, exited (it is there and does not run) or missing (the container is gone)"`
	// Visitors is set for the copies of the web process.
	Visitors string `json:"visitors,omitempty" doc:"a web copy: yes, resting (taken out of the pool while it is restarted) or no (it does not run)"`
}

// RestartStatus is where a running restart is.
type RestartStatus struct {
	Container int `json:"container" doc:"the container being restarted, from 1"`
	Of        int `json:"of" doc:"how many the restart goes through"`
}

// LastRestart is how the last restart job ended.
type LastRestart struct {
	State  string `json:"state" doc:"succeeded, failed or cancelled"`
	Reason string `json:"reason,omitempty" doc:"why it did not succeed, with the container it stopped at"`
}

// The words of InstanceStatus.Visitors.
const (
	VisitorsYes     = "yes"
	VisitorsResting = "resting"
	VisitorsNo      = "no"
)

// instanceStatuses looks up each wanted container of the deploy in the state map.
func instanceStatuses(containers []Container, service, deploy int64, wanted []wantedInstance) []InstanceStatus {
	states := map[string]string{}
	for _, c := range containers {
		if c.Service != service || c.Deploy != deploy || c.IP == "" {
			continue
		}
		// Two containers at one address: the running one is the one that counts.
		if states[c.IP] != ServiceRunning {
			switch c.State {
			case StateRunning:
				states[c.IP] = ServiceRunning
			case StateRestarting:
				states[c.IP] = ServiceRestarting
			default:
				states[c.IP] = ServiceExited
			}
		}
	}
	out := make([]InstanceStatus, len(wanted))
	for i, w := range wanted {
		process := cmp.Or(w.process, mainProcess)
		out[i] = InstanceStatus{Name: w.label(), Process: process, Number: w.replica, State: cmp.Or(states[w.ip], ServiceMissing)}
		if w.process == "" {
			out[i].Visitors = VisitorsNo
			if out[i].State == ServiceRunning {
				out[i].Visitors = VisitorsYes
			}
		}
	}
	return out
}

// overallState is the state of the service: running only when all run, otherwise the worst
// of restarting, exited and missing, in that order.
func overallState(list []InstanceStatus) string {
	for _, state := range []string{ServiceRestarting, ServiceExited, ServiceMissing} {
		if slices.ContainsFunc(list, func(i InstanceStatus) bool { return i.State == state }) {
			return state
		}
	}
	return ServiceRunning
}

func runningCount(list []InstanceStatus) int {
	n := 0
	for _, i := range list {
		if i.State == ServiceRunning {
			n++
		}
	}
	return n
}

// wantedContainers is how many containers a deploy's version has: its rows, or 1 for a
// version made before there were rows.
func wantedContainers(ctx context.Context, q rowQuerier, deploy int64) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM deploy_instances WHERE deploy_id = ?`, deploy).Scan(&n)
	return max(n, 1), err
}

// recordedContainers is what a version should have, by address: true for a copy of the web
// process. The process is the recorded one, never a container's label (an older agent sets
// none). Empty for a version made before there were rows: then any container is web.
func recordedContainers(ctx context.Context, q queryer, deploy int64) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT ip, process FROM deploy_instances WHERE deploy_id = ?`, deploy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var ip, process string
		if err := rows.Scan(&ip, &process); err != nil {
			return nil, err
		}
		out[ip] = process == ""
	}
	return out, rows.Err()
}

// webServes reports whether one of the running addresses is a copy of the web process.
func webServes(recorded map[string]bool, running map[string]bool) bool {
	for ip := range running {
		if len(recorded) == 0 || recorded[ip] {
			return true
		}
	}
	return false
}

// allRun reports whether every recorded container is among the running addresses.
func allRun(recorded map[string]bool, running map[string]bool) bool {
	for ip := range recorded {
		if !running[ip] {
			return false
		}
	}
	return len(running) > 0
}
