package actions

import (
	"context"
	"database/sql"
	"errors"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/memstat"
)

// Deps are what the built-in actions need.
type Deps struct {
	Version string
	Started time.Time
	Audit   *audit.Logger
	// Docker reports the engine and negotiated API version (dockerapi.Client).
	Docker interface {
		Info(ctx context.Context) (engine, api string, err error)
	}
	// Engine, if set, adds what ServerDock remembers about the engine to system.docker
	// (the acknowledged version, the pre-28 and changed flags, the host's memory and
	// CPUs) and registers system.docker_ack (plan 0005 step 11). Nil leaves both out.
	Engine EngineSource
	// BindFacts, if set, adds whether bind mounts are on and the start's warnings about the
	// bind roots to system.docker.
	BindFacts func() BindFacts
	// DB is a reader on the database, for audit.verify.
	DB *sql.DB
	// PanelCert returns the panel certificate's public data; nil when the server
	// runs without the HTTPS panel (--proxy=false), in which case system.panel_cert
	// is not registered.
	PanelCert func() PanelCert
	// ReadMem returns the process memory snapshot; nil uses memstat.Read. Tests set it.
	ReadMem func() memstat.Snapshot
}

// PanelCert is the output of system.panel_cert: public data only.
type PanelCert struct {
	// Fingerprint is the SHA-256 of the certificate, colon-separated hex.
	Fingerprint string    `json:"fingerprint"`
	Created     time.Time `json:"created"`
	NotAfter    time.Time `json:"not_after"`
	// RenewSoon is true when fewer than 60 days remain; restarting renews it.
	RenewSoon bool `json:"renew_soon"`
}

// BindFacts is what the server's start found out about bind mounts.
type BindFacts struct {
	Enabled bool
	// Warnings are the start's warnings about the bind roots (nosuid,nodev, group members).
	Warnings []string
}

// None is the input of an action that takes no arguments.
type None struct{}

// Validate implements Validator.
func (None) Validate() error { return nil }

// SystemInfo is the output of system.info.
type SystemInfo struct {
	Version       string `json:"version"`
	UptimeSeconds int64  `json:"uptime_seconds"`
	// RSSBytes is left out when /proc/self/status gave no VmRSS line (not Linux, or /proc
	// hidden), so the panel says "unknown" instead of 0 MB (plan 0016 D8).
	RSSBytes   *uint64 `json:"rss_bytes,omitempty"`
	CPUSeconds float64 `json:"cpu_seconds"`
	Goroutines int     `json:"goroutines"`
	// AuditHead and AuditRows let an operator (and M7b's state backups) notice a
	// truncated audit log by comparing against an older copy.
	AuditHead string `json:"audit_head"`
	AuditRows int64  `json:"audit_rows"`
}

// EngineSource is what the control plane remembers about the Docker engine
// (*deploy.Engine): the facts it read when the events stream last connected, and
// the version an admin acknowledged.
type EngineSource interface {
	// Status is what is known now. live is the engine version the caller just read from
	// Docker ("" if it could not): the flags always describe the engine in use, so what
	// is shown and what an ack names agree. Known is false until a read worked.
	Status(ctx context.Context, live string) (EngineStatus, error)
	// Ack records version as acknowledged. It refuses (a conflict) when version is not the
	// one the engine has now (live, when given), so an admin never acknowledges a change
	// they have not seen.
	Ack(ctx context.Context, live, version string) (EngineStatus, error)
}

// EngineStatus is the engine as ServerDock last read it.
type EngineStatus struct {
	Known bool
	// Version is the engine's version string, as read at the last (re)connect.
	Version string
	// Acknowledged is the last acknowledged version ("" before the first read).
	Acknowledged string
	// Pre28 is true only for a recognised version below 28.0.0.
	Pre28 bool
	// Unrecognised is true when the version string has no recognisable start: no claim
	// is made about it.
	Unrecognised bool
	// Changed is true when Version is not the acknowledged one.
	Changed    bool
	MemTotalMB int64
	NCPU       int
}

// DockerInfo is the output of system.docker.
type DockerInfo struct {
	Available bool   `json:"available"`
	Engine    string `json:"engine,omitempty"`
	API       string `json:"api,omitempty"`
	Error     string `json:"error,omitempty"`
	// What ServerDock remembers (plan 0005 step 11). Empty or false until the engine
	// has been read once.
	Acknowledged string `json:"acknowledged,omitempty" doc:"the engine version an admin last acknowledged; recorded silently on the first run"`
	Pre28        bool   `json:"pre_28,omitempty" doc:"the engine is a recognised version older than 28.0.0: other machines on the local network may be able to reach app ports directly (docs/security.md N13)"`
	Unrecognised bool   `json:"version_unrecognised,omitempty" doc:"the engine's version string was not recognised, so nothing is claimed about it"`
	Changed      bool   `json:"changed,omitempty" doc:"the engine's version differs from the acknowledged one; acknowledge it with system.docker_ack"`
	MemTotalMB   int64  `json:"mem_total_mb,omitempty" doc:"the host's memory as Docker reports it, in MB"`
	// Plan 0017 D4: from one short GET /info; both are left out when it fails or the client cannot count.
	ContainersRunning *int `json:"containers_running,omitempty" doc:"containers running now (all containers on the engine, not only ServerDock's); present together with containers_total or not at all"`
	ContainersTotal   *int `json:"containers_total,omitempty" doc:"containers that exist on the engine, running or not"`
	NCPU              int  `json:"ncpu,omitempty" doc:"the host's CPUs as Docker reports them"`
	// BindsEnabled is false when ServerDock was started with no --bind-root (bind mounts are refused).
	BindsEnabled *bool    `json:"binds_enabled,omitempty" doc:"whether bind mounts are on: false when ServerDock was started with no --bind-root"`
	BindWarnings []string `json:"bind_warnings,omitempty" doc:"admin callers only: what the start found wrong about the bind roots: not on a nosuid,nodev mount, other members in ServerDock's group or root's group"`
}

// DockerAckIn is the input of system.docker_ack.
type DockerAckIn struct {
	Version string `json:"version" doc:"the engine version being acknowledged: the engine field of system.docker"`
}

// Validate implements Validator.
func (in DockerAckIn) Validate() error {
	if in.Version == "" || len(in.Version) > 64 {
		return errors.New("version must be the engine version, 1 to 64 characters")
	}
	return nil
}

// DockerAckOut is the output of system.docker_ack.
type DockerAckOut struct {
	Acknowledged string `json:"acknowledged"`
}

// AuditVerifyResult is the output of audit.verify.
type AuditVerifyResult struct {
	OK       bool   `json:"ok"`
	BrokenID int64  `json:"broken_id,omitempty"`
	Rows     int64  `json:"rows"`
	Head     string `json:"head,omitempty"`
}

// RegisterBuiltins registers system.info, system.docker and audit.verify. All
// are plain reads: no HTTP route exposes them in M1.
func RegisterBuiltins(r *Registry, d Deps) {
	Register(r, Def[None, SystemInfo]{
		Name: "system.info", Summary: "Version, uptime, own memory and CPU, and the audit log head.",
		Risk: RiskRead, Scope: ScopeRead,
		Execute: func(ctx context.Context, _ Call, _ None) (SystemInfo, error) {
			out := SystemInfo{Version: d.Version, UptimeSeconds: int64(time.Since(d.Started).Seconds())}
			read := d.ReadMem
			if read == nil {
				read = memstat.Read
			}
			snap := read()
			out.Goroutines = snap.Goroutines
			if snap.Proc.HasVmRSS {
				rss := snap.Proc.VmRSS
				out.RSSBytes = &rss
			}
			var ru syscall.Rusage
			if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
				out.CPUSeconds = float64(ru.Utime.Sec) + float64(ru.Utime.Usec)/1e6 + float64(ru.Stime.Sec) + float64(ru.Stime.Usec)/1e6
			}
			if d.Audit != nil {
				h, err := d.Audit.Head(ctx)
				if err != nil {
					return out, err
				}
				out.AuditHead, out.AuditRows = h.HashHex(), h.Count
			}
			return out, nil
		},
	})
	Register(r, Def[None, DockerInfo]{
		Name: "system.docker", Summary: "Docker engine version, the negotiated API version, and what ServerDock remembers: the acknowledged version, whether it is older than 28 or changed, and the host's memory and CPUs.",
		Risk: RiskRead, Scope: ScopeRead,
		Execute: func(ctx context.Context, c Call, _ None) (DockerInfo, error) {
			var out DockerInfo
			if d.Docker == nil {
				out.Error = "no docker client"
			} else if engine, api, err := d.Docker.Info(ctx); err != nil {
				out.Error = err.Error() // an unreachable Docker is a result, not a failure
			} else {
				out.Available, out.Engine, out.API = true, engine, api
			}
			// A separate optional interface: a Docker that cannot count just leaves the counts out.
			if cn, ok := d.Docker.(interface {
				Counts(ctx context.Context) (running, total int, err error)
			}); ok && out.Available {
				if run, total, err := cn.Counts(ctx); err == nil && run <= total {
					out.ContainersRunning, out.ContainersTotal = &run, &total
				}
			}
			if d.Engine != nil {
				st, err := d.Engine.Status(ctx, out.Engine)
				if err != nil {
					return out, err
				}
				if st.Known {
					// The flags describe st.Version, which is the version shown (the live one when
					// Docker answers); with no Docker it is the last version read.
					out.Engine = st.Version
					out.Acknowledged, out.Pre28, out.Unrecognised, out.Changed = st.Acknowledged, st.Pre28, st.Unrecognised, st.Changed
					out.MemTotalMB, out.NCPU = st.MemTotalMB, st.NCPU
				}
			}
			if d.BindFacts != nil {
				f := d.BindFacts()
				out.BindsEnabled = &f.Enabled
				// The warnings name bind-root paths, mount points and host account names: admin
				// actors only (a read-scope token or MCP client sees whether binds are on, no more).
				if c.Actor.Scope() >= ScopeAdmin {
					out.BindWarnings = f.Warnings
				}
			}
			return out, nil
		},
	})
	if d.Engine != nil {
		Register(r, Def[DockerAckIn, DockerAckOut]{
			Name: "system.docker_ack", Summary: "Acknowledge the Docker engine's current version, which clears the \"engine version changed\" entry. The version must be the one system.docker shows now.",
			Risk: RiskMutate, Scope: ScopeAdmin, Target: func(DockerAckIn) string { return "docker_engine" },
			Execute: func(ctx context.Context, _ Call, in DockerAckIn) (DockerAckOut, error) {
				live := ""
				if d.Docker != nil {
					if v, _, err := d.Docker.Info(ctx); err == nil {
						live = v
					}
				}
				st, err := d.Engine.Ack(ctx, live, in.Version)
				if err != nil {
					return DockerAckOut{}, err
				}
				return DockerAckOut{Acknowledged: st.Acknowledged}, nil
			},
		})
	}
	if d.PanelCert != nil {
		Register(r, Def[None, PanelCert]{
			Name: "system.panel_cert", Summary: "The panel certificate's fingerprint and dates.",
			Risk: RiskRead, Scope: ScopeRead,
			Execute: func(context.Context, Call, None) (PanelCert, error) { return d.PanelCert(), nil },
		})
	}
	Register(r, Def[None, AuditVerifyResult]{
		Name: "audit.verify", Summary: "Walk the audit chain and report the first broken row.",
		Risk: RiskRead, Scope: ScopeAdmin, // a full scan: admins only
		Execute: func(ctx context.Context, _ Call, _ None) (AuditVerifyResult, error) {
			res, err := audit.Verify(ctx, d.DB)
			if err != nil {
				return AuditVerifyResult{}, err
			}
			out := AuditVerifyResult{OK: res.OK, BrokenID: res.BrokenID, Rows: res.Rows}
			if res.Rows > 0 {
				out.Head = audit.Head{Hash: res.Head, Count: res.Rows}.HashHex()
			}
			return out, nil
		},
	})
}
