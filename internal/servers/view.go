package servers

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Live is what the last sync of a server found; the hub keeps it in memory.
type Live struct {
	Synced  bool   // the sync reached its end
	Failed  bool   // it ended in an error
	Err     string // why (cleaned), when Failed
	TooOld  bool   // the agent has no server_info
	Changed bool   // the instance id differs from the recorded one
	Reason  string // the attention reason, "" for none
	OffsetS float64
}

// status words the D6 table names.
func statusOf(s Server, connected bool, l Live, known, sessionSynced bool) string {
	switch {
	case s.State == StatePending:
		return "pending"
	case s.State == StateRevoked:
		return "revoked"
	case !connected:
		return "offline"
	case !known || (!l.Synced && !l.Failed):
		return "syncing"
	case l.Failed && !sessionSynced:
		return "sync_failed" // never synced: deploys are refused. A synced session stays usable after a failed Check now
	case l.TooOld:
		return "too_old"
	case l.Changed:
		return "instance_changed"
	}
	return "connected"
}

// counts returns how many projects and services run on a server ("" is this one).
func (r *Registry) counts(ctx context.Context, name string) (projects, services int, err error) {
	q := `SELECT count(DISTINCT p.id), count(s.id) FROM projects p LEFT JOIN services s ON s.project_id = p.id WHERE `
	if name == "" {
		err = r.DB.R.QueryRowContext(ctx, q+`p.server_name IS NULL`).Scan(&projects, &services)
	} else {
		err = r.DB.R.QueryRowContext(ctx, q+`p.server_name = ? COLLATE NOCASE`, name).Scan(&projects, &services)
	}
	return
}

func (r *Registry) apps(ctx context.Context, name string) ([]ServerApp, error) {
	rows, err := r.DB.R.QueryContext(ctx, `SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE p.server_name = ? COLLATE NOCASE ORDER BY p.name, s.name LIMIT 500`, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ServerApp{}
	for rows.Next() {
		var a ServerApp
		if err := rows.Scan(&a.Service); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (d Deps) localRow(ctx context.Context) (ServerOut, error) {
	p, sv, err := d.Registry.counts(ctx, "")
	if err != nil {
		return ServerOut{}, err
	}
	return ServerOut{Name: "local", Kind: "local", State: StateEnrolled, Connected: true, Status: "connected", Projects: p, Services: sv, HubVersion: d.HubVersion}, nil
}

// fillRemote adds the live and recorded facts of one remote server to its row.
func (d Deps) fillRemote(ctx context.Context, s Server, o *ServerOut) (agent.ServerInfoResult, error) {
	o.Kind = "remote"
	var l Live
	var known bool
	if d.Live != nil {
		l, known = d.Live(s.Name, o.seq)
	}
	o.Status = statusOf(s, o.Connected, l, known, o.synced)
	o.Attention, o.LastSeenAt, o.HubVersion = l.Reason, s.LastSeenAt, d.HubVersion
	if l.Failed {
		o.Attention = l.Err // the check did not finish: its reason
		if o.synced {
			o.Attention = "the last check did not finish: " + l.Err
		}
	}
	if d.Upgrading != nil {
		if until, ok := d.Upgrading(s.Name); ok {
			o.Status, o.UpgradingUntil = "upgrading", stamp(until)
		}
	}
	if known && o.Connected {
		off := l.OffsetS
		o.ClockOffsetS = &off
	}
	var err error
	o.Projects, o.Services, err = d.Registry.counts(ctx, s.Name)
	if err != nil {
		return agent.ServerInfoResult{}, err
	}
	var info agent.ServerInfoResult
	raw, err := d.Registry.InfoJSON(ctx, s.Name)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return info, err
	}
	if raw != "" && json.Unmarshal([]byte(raw), &info) == nil {
		o.Caps, o.DockerVersion, o.DockerRootFreeBytes = info.Caps, info.Docker.Engine, info.DockerRootFreeBytes
		if u := info.LastUpgrade; u != nil {
			o.LastUpgrade = &LastUpgradeOut{From: u.From, To: u.To, Phase: u.Phase, Reason: u.Reason, At: u.At}
			// A rollback or a kept-despite-timeout is something the operator must see (D5).
			if o.Attention == "" {
				switch u.Phase {
				case "rolled_back":
					o.Attention = "the last agent upgrade to " + u.To + " was rolled back: " + u.Reason
				case "kept_below_floor_risk":
					o.Attention = "the agent upgrade to " + u.To + " found no hub session and was kept: " + u.Reason
				case "hub_timeout":
					o.Attention = "the agent upgrade to " + u.To + " found no hub session within five minutes"
				}
			}
		}
	}
	return info, nil
}

func (d Deps) getOut(ctx context.Context, name string) (GetOut, error) {
	if strings.EqualFold(name, "local") {
		o, err := d.localRow(ctx)
		return GetOut{ServerOut: o, Apps: []ServerApp{}}, err
	}
	s, err := d.Registry.Get(ctx, name)
	if errors.Is(err, ErrNotFound) {
		return GetOut{}, actions.NotFound("no server named %q", name)
	}
	if err != nil {
		return GetOut{}, err
	}
	o := d.row(ctx, s)
	info, err := d.fillRemote(ctx, s, &o)
	if err != nil {
		return GetOut{}, err
	}
	g := GetOut{ServerOut: o, InstanceID: s.InstanceID, AppSubnet: s.AppSubnet}
	if info.ProxyState.Reason != "" {
		g.ProxyState = info.ProxyState.Reason
	} else if info.ProxyState.Saved {
		g.ProxyState = "saved"
	}
	if g.Apps, err = d.Registry.apps(ctx, s.Name); err != nil {
		return GetOut{}, err
	}
	return g, nil
}
