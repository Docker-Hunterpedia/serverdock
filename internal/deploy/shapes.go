package deploy

// The shapes of an app (docs/plans/0043): replicas and extra processes, a static
// site and a public port. Their types and Validate() are here and nowhere else:
// every way in (the actions, a config file of plan 0044) calls these and adds no
// rules of its own. What needs the database or the host (who owns a port, the live
// container port, the limits of a project and a server) is checked where that is known.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The limits of processes and replicas (plan 0043, "Limits").
const (
	MaxReplicas             = 10
	MaxExtraProcesses       = 5
	MaxContainersPerService = 20
	// The two below hold once a service wants more than one container.
	MaxContainersPerProject = 80
	MaxContainersPerServer  = 150
	maxProcessesJSON        = 32 << 10
)

// The kinds of health check of an extra process: it runs, or Docker's own check of the image
// passes (HealthContainer; for the main process also the check of its run options).
const (
	HealthRunning   = "running"
	HealthContainer = "container"
)

// Process is one extra process of a service: the service's image, variables, files
// and mounts with its own command, copies and limits.
type Process struct {
	Name      string        `json:"name"`
	Command   []string      `json:"command"`
	Replicas  int           `json:"replicas"`
	MemoryMB  int           `json:"memory_mb,omitempty"`
	CPUsMilli int           `json:"cpus_milli,omitempty"`
	Health    ProcessHealth `json:"health"`
}

// ProcessHealth is the health check of an extra process.
type ProcessHealth struct {
	Kind     string `json:"kind"`
	TimeoutS int    `json:"timeout_s"`
	Passes   int    `json:"passes"`
}

var processNameRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z][a-z0-9-]{0,19}$`) })

// Validate checks one extra process.
func (p Process) Validate() error {
	if !processNameRe().MatchString(p.Name) || p.Name == "web" {
		return errors.New(`a process name is 1 to 20 lowercase letters, digits and -, starts with a letter and is not "web"`)
	}
	wrap := func(err error) error { return fmt.Errorf("process %s: %w", p.Name, err) }
	if len(p.Command) == 0 {
		return wrap(errors.New("a command is required"))
	}
	if err := policy.ValidateCommand(p.Command); err != nil {
		return wrap(err)
	}
	if p.Replicas < 1 || p.Replicas > MaxReplicas {
		return wrap(fmt.Errorf("copies must be 1 to %d", MaxReplicas))
	}
	if p.MemoryMB != 0 {
		if p.MemoryMB > maxMemoryMB {
			return wrap(errors.New("memory_mb is too large"))
		}
		if err := policy.ValidateMemoryMB(p.MemoryMB); err != nil {
			return wrap(err)
		}
	}
	if p.CPUsMilli != 0 {
		if p.CPUsMilli > maxCPUsMilli {
			return wrap(errors.New("cpus_milli is too large"))
		}
		if err := policy.ValidateCPUsMilli(p.CPUsMilli); err != nil {
			return wrap(err)
		}
	}
	switch p.Health.Kind {
	case HealthRunning, HealthContainer:
	default:
		return wrap(errors.New("health.kind must be running or container"))
	}
	if err := policy.ValidateHealthTimeoutS(p.Health.TimeoutS); err != nil {
		return wrap(err)
	}
	if err := policy.ValidateHealthPasses(p.Health.Passes); err != nil {
		return wrap(err)
	}
	return nil
}

// ValidateProcesses checks the main process's copies and the extra processes
// together. replicas 0 means 1.
func ValidateProcesses(replicas int, processes []Process) error {
	total := max(replicas, 1)
	if replicas < 0 || total > MaxReplicas {
		return fmt.Errorf("copies must be 1 to %d", MaxReplicas)
	}
	if len(processes) > MaxExtraProcesses {
		return fmt.Errorf("at most %d extra processes", MaxExtraProcesses)
	}
	seen := map[string]bool{}
	for _, p := range processes {
		if err := p.Validate(); err != nil {
			return err
		}
		if seen[p.Name] {
			return fmt.Errorf("process %s is listed twice", p.Name)
		}
		seen[p.Name] = true
		total += p.Replicas
	}
	if total > MaxContainersPerService {
		return fmt.Errorf("at most %d containers per service, this is %d", MaxContainersPerService, total)
	}
	if b, err := json.Marshal(processes); err != nil || len(b) > maxProcessesJSON {
		return errors.New("the processes are too large to store")
	}
	return nil
}

// StaticSpec makes a service a static site: its deploy ends in files.
type StaticSpec struct {
	Dir string `json:"dir"`
	SPA bool   `json:"spa"`
}

// Validate checks a site built from an image: dir is a folder of the image.
func (s StaticSpec) Validate() error {
	if len(s.Dir) < 2 || len(s.Dir) > 255 || s.Dir[0] != '/' || path.Clean(s.Dir) != s.Dir ||
		strings.ContainsFunc(s.Dir, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return errors.New("static.dir must be a clean absolute folder of the image, not /")
	}
	return nil
}

// ValidateFolder checks a site built from a folder of a repository without a
// Dockerfile: dir is that folder.
func (s StaticSpec) ValidateFolder() error {
	if len(s.Dir) > 255 || build.ValidPath(s.Dir, false) != nil {
		return errors.New("static.dir must be a folder of the repository, such as dist or site/public")
	}
	return nil
}

func (s *StaticSpec) valid() error {
	if s.Dir != "" && s.Dir[0] != '/' {
		return s.ValidateFolder()
	}
	return s.Validate()
}

func (s *StaticSpec) equal(t *StaticSpec) bool {
	return s == t || s != nil && t != nil && *s == *t
}

// The modes of a port forward: plain is an app's, the others a database's.
const (
	PortPlain    = "plain"
	PortPostgres = "postgres"
	PortMySQL    = "mysql"
	PortTLS      = "tls"
)

// The limits of port forwards (plan 0043, D).
const (
	MinForwardPort    = 1024
	MaxForwards       = 50
	MaxForwardRanges  = 200
	MaxAllowRanges    = 50
	maxCertNames      = 10
	minDatabaseBitsV4 = 16
	minDatabaseBitsV6 = 32
)

// PortForward is one public TCP or UDP port of a service.
type PortForward struct {
	Proto         string   `json:"proto"`
	PublicPort    int      `json:"public_port"`
	ContainerPort int      `json:"container_port"`
	Mode          string   `json:"mode"`
	Allow         []string `json:"allow,omitempty"`
	Public        bool     `json:"public,omitempty"` // everyone, said on purpose
	Names         []string `json:"names,omitempty"`  // of a database's certificate
}

var certNameRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
})

// Validate checks a forward by itself. ServerDock's own ports, a port that is
// taken and the service's web port are checked where they are known.
func (f PortForward) Validate() error {
	if f.Proto != "tcp" && f.Proto != "udp" {
		return errors.New("proto must be tcp or udp")
	}
	if f.PublicPort < MinForwardPort || f.PublicPort > 65535 {
		return fmt.Errorf("the public port must be %d to 65535", MinForwardPort)
	}
	if err := policy.ValidateContainerPort(f.ContainerPort); err != nil {
		return err
	}
	switch f.Mode {
	case PortPlain:
		if len(f.Names) != 0 {
			return errors.New("only a database has certificate names")
		}
	case PortPostgres, PortMySQL, PortTLS:
		if f.Proto != "tcp" {
			return errors.New("database access is over tcp")
		}
		if f.Public {
			return errors.New("a database cannot be open to everyone: list who may connect")
		}
	default:
		return errors.New("mode must be plain, postgres, mysql or tls")
	}
	switch {
	case f.Public && len(f.Allow) != 0:
		return errors.New("either everyone may connect or the listed ranges, not both")
	case !f.Public && len(f.Allow) == 0:
		return errors.New("say who may connect: list ranges, or open it to everyone")
	case len(f.Allow) > MaxAllowRanges:
		return fmt.Errorf("at most %d ranges", MaxAllowRanges)
	}
	for _, a := range f.Allow {
		p, err := netip.ParsePrefix(a)
		switch {
		case err != nil || p.Addr().Zone() != "":
			return errors.New("a range looks like 203.0.113.0/24 or 2001:db8::/48")
		case p.Addr().Is4In6():
			return errors.New("write an IPv4 range as IPv4, not inside IPv6")
		case p != p.Masked():
			return fmt.Errorf("%s has host bits set: write %s", p, p.Masked())
		case p.Bits() == 0:
			return fmt.Errorf("%s is everyone: open it to everyone instead", p)
		case f.Mode != PortPlain && p.Addr().Is4() && p.Bits() < minDatabaseBitsV4:
			return fmt.Errorf("%s is too wide for a database: at most /%d", p, minDatabaseBitsV4)
		case f.Mode != PortPlain && p.Addr().Is6() && p.Bits() < minDatabaseBitsV6:
			return fmt.Errorf("%s is too wide for a database: at most /%d", p, minDatabaseBitsV6)
		}
	}
	if len(f.Names) > maxCertNames {
		return fmt.Errorf("at most %d certificate names", maxCertNames)
	}
	for _, n := range f.Names {
		if _, err := netip.ParseAddr(n); err != nil && (len(n) > 253 || !certNameRe().MatchString(n)) {
			return errors.New("a certificate name is a lowercase host name or an IP address")
		}
	}
	return nil
}

func (p Process) equal(q Process) bool {
	return p.Name == q.Name && slices.Equal(p.Command, q.Command) && p.Replicas == q.Replicas &&
		p.MemoryMB == q.MemoryMB && p.CPUsMilli == q.CPUsMilli && p.Health == q.Health
}

// checkShape is what a service's processes, static setting and mounts must agree on.
// It is checked when saved, when a deploy is queued and in its snapshot.
func checkShape(replicas int, processes []Process, static *StaticSpec, mounts []SnapMount, command []string) error {
	if err := ValidateProcesses(replicas, processes); err != nil {
		return err
	}
	many := replicas > 1 || slices.ContainsFunc(processes, func(p Process) bool { return p.Replicas > 1 })
	if many && slices.ContainsFunc(mounts, func(m SnapMount) bool { return !m.ReadOnly }) {
		return errors.New("a writable mount allows 1 copy of each process: two containers must not write to it")
	}
	if static != nil {
		if err := static.valid(); err != nil {
			return err
		}
		if replicas > 1 || len(processes) != 0 || len(mounts) != 0 || len(command) != 0 {
			return errors.New("a static site has no container, so no processes, copies, volumes or command")
		}
	}
	return nil
}

// checkSavedShape is checkShape on what tx holds, for a save that changes one part.
func checkSavedShape(ctx context.Context, tx *sql.Tx, service int64) error {
	f, err := loadFrozen(ctx, tx, service)
	if err != nil {
		return err
	}
	if err := checkShape(f.replicas, f.processes, f.static, f.mounts, f.command); err != nil {
		return actions.Conflict("%v", err)
	}
	return nil
}

// StaticMessage refuses whatever needs a container for a static site.
const StaticMessage = "A static site has no container."

// refuseStatic refuses an action that needs a container when the service is a static site.
func refuseStatic(ctx context.Context, q queryer, service int64) error {
	var static bool
	err := q.QueryRowContext(ctx, `SELECT static_json IS NOT NULL FROM services WHERE id = ?`, service).Scan(&static)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if static {
		return actions.Conflict("%s", StaticMessage)
	}
	return nil
}

// isStatic reports whether the service is a static site.
func isStatic(ctx context.Context, q queryer, service int64) bool {
	var static bool
	err := q.QueryRowContext(ctx, `SELECT static_json IS NOT NULL FROM services WHERE id = ?`, service).Scan(&static)
	return err == nil && static
}

// hasWebPort: there is something to send visitors to. It is the service's own port, a static
// site, or the port of the live version, which its serverdock.toml may have named: the routes
// read that one first.
func hasWebPort(ctx context.Context, q queryer, r svcRow) bool {
	if r.containerPort.Valid || isStatic(ctx, q, r.id) {
		return true
	}
	var live bool
	err := q.QueryRowContext(ctx, `SELECT COALESCE(CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.container_port') END, 0) > 0
		FROM services s JOIN deploys d ON d.id = s.active_deploy_id WHERE s.id = ?`, r.id).Scan(&live)
	return err == nil && live
}

// portRefusal words the refusals of migration 0027's triggers, which are the last line
// behind the checks above; any other error is returned as it is.
func portRefusal(err error) error {
	if err == nil {
		return nil
	}
	for _, m := range []string{"the port is used by a port forward", "the web port of the service has a port forward", "close the public ports of the service first",
		"a service with a domain, a public port or database access from outside cannot be without internet", "the service has no internet, so it cannot be opened to outside: allow internet first"} {
		if strings.Contains(err.Error(), m) {
			return actions.Conflict("%s", m)
		}
	}
	return err
}

// checkWebPort refuses a change that would make a forwarded TCP port the web port of
// the service, where a forward would pass its logins and protection. saved is the
// container port being saved (0: the one the service has); the live deploy's port
// counts too. The caller knows the service has, or gets, a public port or a domain.
func checkWebPort(ctx context.Context, q rowQuerier, service int64, saved int) error {
	var port, public int
	err := q.QueryRowContext(ctx, `SELECT f.container_port, f.public_port FROM port_forwards f JOIN services s ON s.id = f.service_id
		LEFT JOIN deploys d ON d.id = s.active_deploy_id
		WHERE f.service_id = ?1 AND f.proto = 'tcp' AND f.mode = 'plain' AND (f.container_port = COALESCE(NULLIF(?2, 0), s.container_port)
			OR f.container_port = CASE WHEN json_valid(d.snapshot_json) THEN json_extract(d.snapshot_json, '$.container_port') END)
		LIMIT 1`, service, saved).Scan(&port, &public)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return err
	}
	return actions.Conflict("port %d of the app is forwarded on public port %d, so it cannot be its web port; close that port first", port, public)
}
