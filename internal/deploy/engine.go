package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// This file is plan 0005 steps 10 and 11, "Docker engine version and host facts".
// There is ONE source: the control plane's direct dockerapi.Client.Facts call (it
// reads /info and /version), made on every successful events (re)connect by the
// reconciler (Observe). What it reads is kept in memory only: the engine and API
// version, MemTotal, NCPU and DockerRootDir. The one stored value is
// meta.docker_engine_version, the version an admin last acknowledged (recorded
// silently on the first run). Nothing here runs on a timer, and a failed read is
// logged and never fails a resync.

// MetaEngineVersion is the meta key of the last acknowledged engine version.
const MetaEngineVersion = "docker_engine_version"

// engineReadBound bounds one Facts read (two short Docker calls of their own).
const engineReadBound = 12 * time.Second

// Pre28Warning is the startup-log text for an engine older than 28.0.0 (research 06,
// and docs/security.md N13). It says "may": ServerDock cannot see the host's
// firewall.
const Pre28Warning = "Docker Engine is older than 28.0.0: a machine on the same local network may be able to reach app containers' ports directly, even ones ServerDock never publishes (this needs the host's iptables FORWARD policy to be ACCEPT). Upgrade Docker to 28.3.3 or later, or set the FORWARD policy to DROP; see docs/security.md, N13"

// FactsReader reads the engine and host facts: (*dockerapi.Client).Facts.
type FactsReader func(ctx context.Context) (dockerapi.HostFacts, error)

// EngineConfig is what Engine needs.
type EngineConfig struct {
	DB   *store.Store
	Read FactsReader
	Log  *slog.Logger
}

// Engine keeps the engine facts in memory and the acknowledged version in meta. It
// implements actions.EngineSource. A nil *Engine does nothing.
type Engine struct {
	cfg EngineConfig

	mu    sync.Mutex
	facts dockerapi.HostFacts
	known bool
	// What has been logged, so a reconnect does not repeat a line: the version a
	// pre-28 warning was written for, and the one a change was written for.
	warnedPre28, loggedChange string
}

// NewEngine returns an Engine; it panics on a missing dependency (a wiring bug).
func NewEngine(cfg EngineConfig) *Engine {
	if cfg.DB == nil || cfg.Read == nil {
		panic("deploy: NewEngine needs DB and Read")
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	return &Engine{cfg: cfg}
}

// Observe reads the facts (the reconciler calls it on every successful events
// (re)connect). A failed read is logged and changes nothing: the facts last read stay,
// and the resync goes on. It never returns an error for that reason.
func (e *Engine) Observe(ctx context.Context) {
	if e == nil {
		return
	}
	f, err := e.read(ctx)
	if err != nil {
		if ctx.Err() == nil {
			e.cfg.Log.Warn("the Docker engine's version and host facts could not be read", "err", err.Error())
		}
		return
	}
	e.noted(ctx, f)
}

func (e *Engine) read(ctx context.Context) (dockerapi.HostFacts, error) {
	rctx, cancel := context.WithTimeout(ctx, engineReadBound)
	defer cancel()
	f, err := e.cfg.Read(rctx)
	if err != nil {
		return dockerapi.HostFacts{}, err
	}
	e.mu.Lock()
	e.facts, e.known = f, true
	e.mu.Unlock()
	return f, nil
}

// noted does what a fresh read calls for: the silent first record, the pre-28 line,
// the change line.
func (e *Engine) noted(ctx context.Context, f dockerapi.HostFacts) {
	log := e.cfg.Log
	if pre, known := dockerapi.Pre28(f.Version); known && pre {
		e.mu.Lock()
		first := e.warnedPre28 != f.Version
		e.warnedPre28 = f.Version
		e.mu.Unlock()
		if first {
			log.Warn(Pre28Warning, "version", f.Version)
		}
	} else if !known && f.Version != "" {
		log.Info("the Docker engine's version was not recognised, so nothing is claimed about it", "version", f.Version)
	}
	if f.Version == "" {
		return
	}
	acked, ok, err := e.acknowledged(ctx)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			log.Warn("the acknowledged Docker engine version could not be read", "err", err.Error())
		}
	case !ok:
		// The first run: recorded silently (INSERT OR IGNORE: a second process cannot overwrite).
		werr := e.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO meta(key, value) VALUES (?, ?)`, MetaEngineVersion, f.Version)
			return err
		})
		if werr != nil {
			if ctx.Err() == nil {
				log.Warn("the Docker engine version could not be recorded", "err", werr.Error())
			}
			return
		}
		log.Info("the Docker engine's version was recorded as the baseline (a later change will ask for an acknowledgement)", "version", f.Version, "mem_total_mb", f.MemTotal>>20, "ncpu", f.NCPU)
	case acked != f.Version:
		e.mu.Lock()
		first := e.loggedChange != f.Version
		e.loggedChange = f.Version
		e.mu.Unlock()
		if first {
			log.Warn("the Docker engine's version changed since it was last acknowledged; acknowledge it in the Overview", "was", acked, "now", f.Version)
		}
	}
}

// acknowledged reads meta.docker_engine_version (ok is false when it was never recorded).
func (e *Engine) acknowledged(ctx context.Context) (v string, ok bool, err error) {
	err = e.cfg.DB.R.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, MetaEngineVersion).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

// Facts is what the engine facts are now: the last read, or, when none worked yet
// (Docker was down at start), one read made now. It is what set_resources and the
// check stage use for the host's totals.
func (e *Engine) Facts(ctx context.Context) (dockerapi.HostFacts, error) {
	if e == nil {
		return dockerapi.HostFacts{}, errors.New("the host's totals are not available on this server")
	}
	e.mu.Lock()
	f, ok := e.facts, e.known
	e.mu.Unlock()
	if ok {
		return f, nil
	}
	f, err := e.read(ctx)
	if err != nil {
		return dockerapi.HostFacts{}, fmt.Errorf("the host's totals are not known and Docker did not answer: %w", err)
	}
	e.noted(ctx, f)
	return f, nil
}

// Status implements actions.EngineSource.
func (e *Engine) Status(ctx context.Context) (actions.EngineStatus, error) {
	if e == nil {
		return actions.EngineStatus{}, nil
	}
	e.mu.Lock()
	f, known := e.facts, e.known
	e.mu.Unlock()
	if !known {
		return actions.EngineStatus{}, nil
	}
	acked, _, err := e.acknowledged(ctx)
	if err != nil {
		return actions.EngineStatus{}, err
	}
	pre, recognised := dockerapi.Pre28(f.Version)
	return actions.EngineStatus{
		Known: true, Version: f.Version, Acknowledged: acked, Pre28: pre && recognised, Unrecognised: !recognised,
		Changed: f.Version != "" && acked != "" && acked != f.Version, MemTotalMB: f.MemTotal >> 20, NCPU: f.NCPU,
	}, nil
}

// Ack implements actions.EngineSource. The version must be the engine's current one:
// an admin acknowledges what they were shown, never a change that came after.
func (e *Engine) Ack(ctx context.Context, version string) (actions.EngineStatus, error) {
	st, err := e.Status(ctx)
	if err != nil {
		return actions.EngineStatus{}, err
	}
	if !st.Known {
		return actions.EngineStatus{}, actions.Unavailable("the Docker engine's version is not known yet: Docker has not answered since ServerDock started")
	}
	if version != st.Version {
		return actions.EngineStatus{}, actions.Conflict("the Docker engine's version is now %s, not the one you were shown; reload and acknowledge that one", st.Version)
	}
	err = e.cfg.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, MetaEngineVersion, st.Version)
		return err
	})
	if err != nil {
		return actions.EngineStatus{}, err
	}
	e.cfg.Log.Info("the Docker engine's version was acknowledged", "version", st.Version, "was", st.Acknowledged)
	st.Acknowledged, st.Changed = st.Version, false
	return st, nil
}
