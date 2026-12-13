package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/metrics"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// RuntimeDeps are what services.runtime needs. Collector nil means metrics are off;
// Inspect nil means Docker cannot be asked (every container then has no uptime).
type RuntimeDeps struct {
	DB        *store.Store
	Routes    *Routes
	Collector *metrics.Collector
	Inspect   func(ctx context.Context, id string) (agentops.ContainerState, error)
	// Servers reads a service on an enrolled server (*ServerSync): its own state map and
	// container_inspect through a lease bound to its session. Nil: such a service shows no figures.
	Servers RuntimeServers
	Now     func() time.Time
}

// RuntimeServers is *ServerSync as services.runtime sees it.
type RuntimeServers interface {
	Routes(name string) *Routes
	InspectOn(ctx context.Context, server, id string) (agentops.ContainerState, error)
}

// runtimeMaxContainers is the most containers one answer lists: a live one, a
// candidate during a switch, and one old one that is still stopping.
const runtimeMaxContainers = 3

// runtimeInspectTimeout bounds each container_inspect (the op is local and quick).
const runtimeInspectTimeout = 3 * time.Second

// RuntimeIn is the input of services.runtime.
type RuntimeIn struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// Validate implements actions.Validator.
func (in RuntimeIn) Validate() error {
	_, _, err := splitRef(in.Service)
	return err
}

// RuntimeContainer is one container of the service.
type RuntimeContainer struct {
	Name         string `json:"name,omitempty" doc:"the Docker container name; left out when it could not be confirmed"`
	Role         string `json:"role" doc:"live (the active deploy), candidate (newer, during a switch) or old"`
	State        string `json:"state" doc:"running, restarting, or Docker's own word (exited, created, ...)"`
	StartedAt    string `json:"started_at,omitempty" doc:"when the container last started (RFC 3339, UTC); left out when not read"`
	RestartCount *int   `json:"restart_count,omitempty" doc:"restarts since this container was created; left out when not read"`
}

// RuntimeOut is the output of services.runtime. An absent figure is unknown, never 0.
type RuntimeOut struct {
	Service       string             `json:"service"`
	SampledAt     time.Time          `json:"sampled_at" doc:"when this answer was read (uptime is measured against it)"`
	CPUPct        *float64           `json:"cpu_pct,omitempty" doc:"CPU as a percentage of one core, from the newest sample of the last minute"`
	MemBytes      *int64             `json:"mem_bytes,omitempty" doc:"memory without the page cache, in bytes, from the same sample"`
	MemLimitBytes *int64             `json:"mem_limit_bytes,omitempty" doc:"the memory limit the next deploy uses, in bytes, when there is one"`
	Containers    []RuntimeContainer `json:"containers" doc:"the service's containers: at most three, live first"`
	Note          string             `json:"note,omitempty"`
}

var runtimeSuffix = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]{1,18}-a[0-9]{1,9}$`) })

// runtimeNameOK is the control plane's second check of a container name: it must be
// "sd-<project>-<service>-d<deploy id>-a<attempt>" for this very service.
func runtimeNameOK(name, project, service string) bool {
	rest, ok := strings.CutPrefix(name, "sd-"+project+"-"+service+"-d")
	return ok && runtimeSuffix().MatchString(rest)
}

// RegisterRuntimeActions adds services.runtime (plan 0020 D2): one on-request read for
// the service page's Running now and Runtime cards. Read scope, like metrics.service.
func RegisterRuntimeActions(r *actions.Registry, d RuntimeDeps) {
	if d.Now == nil {
		d.Now = time.Now
	}
	actions.Register(r, actions.Def[RuntimeIn, RuntimeOut]{
		Name: "services.runtime", Summary: "A service's live figures: CPU and memory from the newest sample of the last minute, and each container's name, role, state, start time and restart count. A figure that was not read is left out, never 0.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, in RuntimeIn) (RuntimeOut, error) {
			project, name, _ := splitRef(in.Service)
			var id int64
			var memMB sql.NullInt64
			var active sql.NullInt64
			var server sql.NullString
			err := d.DB.R.QueryRowContext(ctx, `SELECT s.id, s.memory_mb, s.active_deploy_id, p.server_name FROM services s JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ?`, project, name).Scan(&id, &memMB, &active, &server)
			if errors.Is(err, sql.ErrNoRows) {
				return RuntimeOut{}, actions.NotFound("no service %s/%s", project, name)
			}
			if err != nil {
				return RuntimeOut{}, err
			}
			now := d.Now().UTC()
			out := RuntimeOut{Service: project + "/" + name, SampledAt: now, Containers: []RuntimeContainer{}}
			if memMB.Valid {
				b := memMB.Int64 << 20
				out.MemLimitBytes = &b
			}
			if !active.Valid {
				return out, nil // nothing is live: no containers, no figures
			}
			routes, inspect := d.Routes, d.Inspect
			var notes []string
			if server.Valid {
				// A service on another server: its state map, its own inspect, and no figures
				// (metrics are not collected there: "not available", never 0).
				if d.Servers == nil {
					out.Note = "The service runs on " + agent.CleanText(server.String, 64) + ", which cannot be read from here."
					return out, nil
				}
				routes = d.Servers.Routes(server.String)
				sname := server.String
				inspect = func(ctx context.Context, id string) (agentops.ContainerState, error) {
					return d.Servers.InspectOn(ctx, sname, id)
				}
				notes = append(notes, "CPU and memory are not available for services on other servers yet.")
			} else if d.Collector != nil {
				if fine, ok := d.Collector.Fine(id, now.Add(-time.Minute)); ok && len(fine) > 0 {
					p := toPoint(fine[len(fine)-1]) // the same figure metrics.service returns as latest
					out.CPUPct, out.MemBytes = p.CPUPct, p.MemBytes
				}
			}
			var cs []Container
			if routes != nil {
				for _, c := range routes.State().snapshot() {
					if c.Service == id {
						cs = append(cs, c)
					}
				}
			}
			// Live first, then the candidates (newer), then the old ones (older, newest first).
			rank := func(c Container) int {
				switch {
				case c.Deploy == active.Int64:
					return 0
				case c.Deploy > active.Int64:
					return 1
				}
				return 2
			}
			sort.Slice(cs, func(i, j int) bool {
				if ri, rj := rank(cs[i]), rank(cs[j]); ri != rj {
					return ri < rj
				}
				return cs[i].Deploy > cs[j].Deploy
			})
			if len(cs) > runtimeMaxContainers {
				cs = cs[:runtimeMaxContainers]
			}
			for _, c := range cs {
				rc := RuntimeContainer{State: c.State, Role: [...]string{"live", "candidate", "old"}[rank(c)]}
				if inspect == nil {
					notes = append(notes, "Docker was not asked.")
				} else {
					ictx, cancel := context.WithTimeout(ctx, runtimeInspectTimeout)
					st, err := inspect(ictx, c.ID)
					cancel()
					if err != nil {
						notes = append(notes, fmt.Sprintf("A %s container could not be inspected.", rc.Role))
					} else {
						if st.StartedAt != "" {
							if t, err := time.Parse(time.RFC3339Nano, st.StartedAt); err == nil {
								rc.StartedAt = t.UTC().Format(time.RFC3339)
							}
						}
						n := st.RestartCount
						rc.RestartCount = &n
						switch {
						case st.Name == "":
						case runtimeNameOK(st.Name, project, name):
							rc.Name = st.Name
						default:
							notes = append(notes, "A container name could not be confirmed.")
						}
					}
				}
				out.Containers = append(out.Containers, rc)
			}
			out.Note = strings.Join(dedupe(notes), " ")
			return out, nil
		},
	})
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
