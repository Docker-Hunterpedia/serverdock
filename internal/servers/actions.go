package servers

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
)

// The servers actions (plan 0028 D7): servers.list, servers.add (Sensitive,
// session only: it mints a credential) and servers.revoke (access removal: always
// runs). The Servers page that calls them is M10b.

// Session is what the actions need from the hub.
type Session struct {
	Name         string
	Serial       string
	AgentVersion string
	Since        time.Time
	// Seq identifies the session; a sync's status counts only for the session it ran on.
	Seq uint64
	// Synced: this session's own sync has finished, whatever a later check found.
	Synced bool
}

// Deps wires the actions.
type Deps struct {
	// Now is the clock of the fresh two-factor window (nil: time.Now).
	Now      func() time.Time
	Registry *Registry
	// Sessions lists the hub's remote sessions; Disconnect closes one (any case).
	Sessions   func() []Session
	Disconnect func(name string) bool
	// CAFingerprint is the hub CA's pin; "" when the agent listener is off (then
	// servers.add is refused: no token could be used).
	CAFingerprint string
	// ServerURL is the connect URL agents dial, e.g. wss://hub.example:7443/agent/connect
	// ("" when it cannot be told; the command then shows a placeholder).
	ServerURL string
	// Sync runs the sync of a connected server now (plan 0031 D6 item 4): the same entry
	// the hub runs on connect, bounded by the same ten minutes. It returns ErrNotFound for an
	// unknown name, ErrSyncOffline when the server has no live session and ErrSyncRunning when
	// a sync of it is running. Nil means servers.sync answers that remote servers are off.
	Sync func(ctx context.Context, name string) (SyncResult, error)
	// Resolve closes an alert by its key.
	Resolve func(key string)
	// Forget drops the in-memory state kept for a server (its bundle, status and gate) when it is
	// revoked. Nil: nothing to drop.
	Forget func(name string)
	// LocalIPv6 is this server's own app network (plan 0043, E); nil or a nil answer: none.
	LocalIPv6 func() *agent.IPv6Status
	// Tunnel says what a revoked server's Cloudflare tunnel still does, and raises its alert
	// ("": it had none). Nil: no tunnels.
	Tunnel func(ctx context.Context, name string) string
	// Gate, if set, refuses a check while the process is in an update trial (nothing acts on a
	// server then): it returns the reason.
	Gate func() error
	// Live reports what the last sync of the server's CURRENT session (seq) found; false: that
	// session has no finished or failed sync yet (a status of an older session never counts).
	// Nil: unknown.
	Live func(name string, seq uint64) (Live, bool)
	// HubVersion is this hub's version, for the local row.
	HubVersion string
	// Upgrade upgrades a connected server's agent to the hub's version (plan 0032 D5); nil: remote
	// servers are off. It returns an *UpgradeRefusal for a refusal that is the operator's to read.
	Upgrade func(ctx context.Context, name string) (UpgradeOut, error)
	// Upgrading reports whether a server's agent is upgrading, and until when.
	Upgrading func(name string) (time.Time, bool)
	// Renew renews a connected server's certificate now (plan 0033 D1); nil: remote servers are off.
	// It returns a *RenewRefusal for a condition that does not hold.
	Renew func(ctx context.Context, name, actorKind, actorID string) (RenewOut, error)
	// Renewal reports what the last renewal attempt of a server did (memory only); nil: unknown.
	Renewal func(name string) (RenewalInfo, bool)
	// Records is the DNS side of a revoke (plan 0041): the records that point at the server,
	// which del also deletes, with a sentence about what happened. Nil: no DNS side.
	Records func(ctx context.Context, name string, del bool) (records []string, notice string, err error)
}

// RenewalInfo is the last renewal attempt of a server as the hub remembers it.
type RenewalInfo struct {
	At      time.Time
	Done    bool
	Failed  string
	Skipped string
}

// Errors of Deps.Sync; the action answers each with a 409.
var (
	ErrSyncOffline = errors.New("servers: the server is not connected")
	ErrSyncRunning = errors.New("servers: a check of this server is already running")
)

// SyncResult is what a finished check learned.
type SyncResult struct {
	// Applied is true when the server's routes were applied and confirmed (so removals and
	// starts could run). Reason is why the server needs attention ("" for none).
	Applied bool
	Reason  string
}

// SyncOut is the output of servers.sync.
type SyncOut struct {
	Name    string `json:"name"`
	Synced  bool   `json:"synced" doc:"true only when the check finished, the routes were applied and nothing needs attention"`
	Applied bool   `json:"applied" doc:"the server's routes were applied and confirmed"`
	Reason  string `json:"reason,omitempty" doc:"why the server still needs attention, when it does"`
}

// ServerOut is one server as servers.list shows it.
type ServerOut struct {
	synced         bool   // the connected session has synced (a later failed check does not undo it)
	seq            uint64 // the connected session's id, for the sync status lookup
	Name           string `json:"name"`
	State          string `json:"state" doc:"pending (a token was issued, not used yet), enrolled or revoked"`
	TokenExpiresAt string `json:"token_expires_at,omitempty" doc:"when the unused enrollment token stops working"`
	CertNotAfter   string `json:"cert_not_after,omitempty" doc:"when the server's certificate expires; re-enroll before then"`
	EnrolledAt     string `json:"enrolled_at,omitempty"`
	EnrolledFrom   string `json:"enrolled_from,omitempty" doc:"the address the enrollment came from"`
	Connected      bool   `json:"connected" doc:"connected now with its current certificate"`
	ConnectedSince string `json:"connected_since,omitempty"`
	AgentVersion   string `json:"agent_version,omitempty"`
	CreatedAt      string `json:"created_at"`
	// Kind is local for the first row (this server) and remote for an enrolled one.
	Kind   string `json:"kind" doc:"local (this server) or remote (an enrolled agent)"`
	Status string `json:"status" doc:"connected, syncing, sync_failed, offline, pending, revoked, too_old or instance_changed"`
	// Projects and Services count what is assigned to the server.
	Projects int `json:"projects"`
	Services int `json:"services"`
	// The next fields come from the server's last server_info; the text is the remote agent's.
	HubVersion          string   `json:"hub_version,omitempty" doc:"the ServerDock version of this hub"`
	Caps                []string `json:"caps,omitempty" doc:"what the agent can do, as it reported (text from the remote server)"`
	DockerVersion       string   `json:"docker_version,omitempty" doc:"text from the remote server"`
	ClockOffsetS        *float64 `json:"clock_offset_s,omitempty" doc:"the agent's clock minus the hub's, in seconds, as of the last sync"`
	DockerRootFreeBytes int64    `json:"docker_root_free_bytes,omitempty"`
	Arch                string   `json:"arch,omitempty" doc:"the server's processor, as it reported (text from the remote server)"`
	// Builder is set while the server is a builder (its console said so).
	Builder *agent.BuilderFacts `json:"builder,omitempty" doc:"the limits of this builder server, set on it with serverdock-agent builder on; absent: it is not a builder"`
	// AppIPv6 is the app network's IPv6 (plan 0043, E).
	AppIPv6    *AppIPv6Out `json:"app_ipv6,omitempty" doc:"IPv6 for apps on this server; absent: off, because --app-ipv6 is not on there (or its agent is older, or it was not checked yet)"`
	LastSeenAt string      `json:"last_seen_at,omitempty"`
	Attention  string      `json:"attention,omitempty" doc:"why the server needs attention, when it does"`
	// UpgradingUntil is set while the server's agent is upgrading (status upgrading).
	UpgradingUntil string `json:"upgrading_until,omitempty" doc:"while the agent upgrades itself: until when the hub waits for it"`
	// LastUpgrade is the agent's last self-upgrade, as it reported it (text from the remote server).
	LastUpgrade *LastUpgradeOut `json:"last_upgrade,omitempty"`
	// The certificate (plan 0033): when it was last renewed, how long it has, and what the renewal is
	// doing. "Renewed" is shown only after the new certificate was promoted.
	RenewedAt    string      `json:"renewed_at,omitempty" doc:"when the server's certificate was last renewed (after the hub promoted the new one)"`
	CertDaysLeft *int        `json:"cert_days_left,omitempty" doc:"whole days until the certificate expires, on the hub's clock (negative once it has)"`
	Renewal      *RenewalOut `json:"renewal,omitempty" doc:"what the certificate renewal is doing"`
	// AddressChangedAt is information only: the server last reconnected from a new address then.
	AddressChangedAt string `json:"address_changed_at,omitempty" doc:"when the server last reconnected from a new address (information only; it never pauses a renewal)"`
}

// AppIPv6Out is IPv6 for apps on one server.
type AppIPv6Out struct {
	On      bool   `json:"on" doc:"the app network has outgoing IPv6"`
	Reason  string `json:"reason,omitempty" doc:"when off although asked for: why, as a sentence"`
	Warning string `json:"warning,omitempty" doc:"when on: a check of this start failed; it ends when a later start passes"`
}

// appIPv6 is what an agent reported, as shown; the text of a remote one is cleaned again.
func appIPv6(st *agent.IPv6Status) *AppIPv6Out {
	if st == nil {
		return nil
	}
	o := &AppIPv6Out{On: st.On}
	if text := agent.CleanText(st.Reason, 200); st.On {
		o.Warning = text
	} else {
		o.Reason = text
	}
	return o
}

// RenewalOut is the state of a server's certificate renewal.
type RenewalOut struct {
	State  string `json:"state" doc:"none; pending (a renewal was issued and completes when the server reconnects); paused (a confirmed takeover signal); failed (the last attempt failed); or skipped (not renewed today for the reason given)"`
	At     string `json:"at,omitempty" doc:"when it was issued (pending), or when the signal was seen (paused)"`
	Until  string `json:"until,omitempty" doc:"paused: when the pause ends"`
	Reason string `json:"reason,omitempty" doc:"why it is paused, failed or skipped"`
}

// LastUpgradeOut is the agent's report of its last upgrade.
type LastUpgradeOut struct {
	From   string `json:"from"`
	To     string `json:"to"`
	Phase  string `json:"phase" doc:"trial, done, hub_timeout, rolled_back or kept_below_floor_risk"`
	Reason string `json:"reason,omitempty"`
	At     string `json:"at,omitempty"`
}

// GetOut is the output of servers.get: the list row and more.
type GetOut struct {
	ServerOut
	InstanceID string      `json:"instance_id,omitempty"`
	AppSubnet  string      `json:"app_subnet,omitempty"`
	ProxyState string      `json:"proxy_state,omitempty" doc:"saved, or why the server's routes are not saved on it (text from the remote server)"`
	Apps       []ServerApp `json:"apps" doc:"the services assigned to this server; services.list has their state"`
}

// ServerApp is one service of a server.
type ServerApp struct {
	Service string `json:"service" doc:"<project>/<service>"`
}

// ListOut is the output of servers.list.
type ListOut struct {
	Servers []ServerOut `json:"servers"`
	// Enabled is false when the agent listener is off.
	Enabled bool `json:"enabled" doc:"false when the server runs without --agent-listen: no server can enroll or connect"`
}

// AddIn is the input of servers.add.
type AddIn struct {
	Name           string `json:"name" doc:"the server's name: 1 to 64 letters, digits, '_', '.' or '-'; not \"local\""`
	ExpiresMinutes int    `json:"expires_minutes,omitempty" doc:"how long the token works: 5 to 1440 minutes, 60 by default"`
	Reenroll       bool   `json:"reenroll,omitempty" doc:"issue a token for a server that is already enrolled: whoever uses it replaces that server's certificate"`
}

// Validate implements actions.Validator.
func (in AddIn) Validate() error {
	if !ValidName(in.Name) {
		return ErrBadName
	}
	if in.ExpiresMinutes != 0 && (in.ExpiresMinutes < 5 || in.ExpiresMinutes > 1440) {
		return ErrBadTTL
	}
	return nil
}

// AddOut is the output of servers.add.
type AddOut struct {
	Name          string `json:"name"`
	Token         string `json:"token" doc:"the one-time enrollment token, shown once; it is never stored or shown again"`
	ExpiresAt     string `json:"expires_at"`
	CAFingerprint string `json:"ca_fingerprint"`
	Command       string `json:"command" doc:"what to run on the new server (as the user the agent runs as); it reads the token from a file, never the command line"`
	Reenroll      bool   `json:"reenroll"`
	ServerURL     string `json:"server_url" doc:"the address agents dial, as the hub knows it; the panel puts it in the SSH command"`
}

// NameIn names a server.
type NameIn struct {
	Name string `json:"name"`
}

// Validate implements actions.Validator.
func (in NameIn) Validate() error {
	if !ValidName(in.Name) {
		return ErrBadName
	}
	return nil
}

// GetIn is the input of servers.get.
type GetIn struct {
	Name string `json:"name" doc:"the server's name, or local for this server"`
}

// Validate implements actions.Validator.
func (in GetIn) Validate() error {
	if strings.EqualFold(in.Name, "local") || ValidName(in.Name) {
		return nil
	}
	return ErrBadName
}

// RevokeOut is the output of servers.revoke.
type RevokeOut struct {
	Name         string `json:"name"`
	Disconnected bool   `json:"disconnected" doc:"a live session was closed"`
	Tunnel       string `json:"tunnel_warning,omitempty" doc:"the server had a Cloudflare tunnel, which revoking does not end: what still runs and how to end it"`
	// DNSRecords are ServerDock's records that pointed at the server when it was revoked.
	DNSRecords []string `json:"dns_records,omitempty" doc:"ServerDock's DNS records that pointed at the server: type, name and address"`
	DNSNotice  string   `json:"dns_notice,omitempty" doc:"what happened to them"`
}

// RevokeIn is the input of servers.revoke.
type RevokeIn struct {
	Name      string `json:"name"`
	DeleteDNS bool   `json:"delete_dns,omitempty" doc:"also delete ServerDock's DNS records that point at this server; needs fresh two-factor confirmation"`
	DNSOnly   bool   `json:"dns_only,omitempty" doc:"with delete_dns: delete the records of a server that is revoked already and revoke nothing; when the server of this name is not revoked (enrolled again, say), nothing is done (409 not_revoked)"`
}

// Validate implements actions.Validator.
func (in RevokeIn) Validate() error {
	if in.DNSOnly && !in.DeleteDNS {
		return errors.New("dns_only goes with delete_dns")
	}
	return NameIn{Name: in.Name}.Validate()
}

// RemoveOut is the output of servers.remove.
type RemoveOut struct {
	Name string `json:"name"`
	// LostTunnels were on record as lost; they may still exist at Cloudflare.
	LostTunnels []string `json:"lost_tunnels,omitempty" doc:"tunnels whose secret was lost, removed with the row: name and id. They may still exist at Cloudflare"`
}

// Register adds the servers actions.
func Register(r *actions.Registry, d Deps) {
	registerUpgrade(r, d)
	actions.Register(r, actions.Def[actions.None, ListOut]{
		Name: "servers.list", Summary: "Servers enrolled (or being enrolled) as remote agents, with their certificate expiry and whether they are connected.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (ListOut, error) {
			rows, err := d.Registry.List(ctx)
			if err != nil {
				return ListOut{}, err
			}
			out := ListOut{Servers: make([]ServerOut, 0, len(rows)+1), Enabled: d.CAFingerprint != ""}
			local, err := d.localRow(ctx)
			if err != nil {
				return ListOut{}, err
			}
			out.Servers = append(out.Servers, local)
			for _, s := range rows {
				o := d.row(ctx, s)
				if _, err := d.fillRemote(ctx, s, &o); err != nil {
					return ListOut{}, err
				}
				out.Servers = append(out.Servers, o)
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[GetIn, GetOut]{
		Name: "servers.get", Summary: "One server (or local) with its facts, subnet, proxy state and the services assigned to it.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Target:  func(in GetIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in GetIn) (GetOut, error) { return d.getOut(ctx, in.Name) },
	})
	actions.Register(r, actions.Def[AddIn, AddOut]{
		Name: "servers.add", Summary: "Add a server: issue a one-time enrollment token (shown once) and the command to run on it. With reenroll, issue one for an enrolled server.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in AddIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in AddIn) (AddOut, error) {
			if d.CAFingerprint == "" {
				return AddOut{}, actions.Unavailable("remote servers are off: start ServerDock with --agent-listen and --agent-san first")
			}
			a, err := d.Registry.Add(ctx, in.Name, time.Duration(in.ExpiresMinutes)*time.Minute, in.Reenroll)
			switch {
			case errors.Is(err, ErrEnrolled):
				return AddOut{}, actions.Conflict("%s is enrolled: set reenroll to issue a token that replaces its certificate", in.Name)
			case err != nil:
				return AddOut{}, err
			}
			// A shared-token session under this name loses it now (open item #3).
			if !a.Reenroll && d.Disconnect != nil {
				d.Disconnect(a.Name)
			}
			return AddOut{Name: a.Name, Token: a.Token, ExpiresAt: stamp(a.ExpiresAt), CAFingerprint: d.CAFingerprint,
				Command: EnrollCommand(d.ServerURL, d.CAFingerprint, a.Token, a.Reenroll), Reenroll: a.Reenroll, ServerURL: d.ServerURL}, nil
		},
	})
	actions.Register(r, actions.Def[NameIn, SyncOut]{
		Name: "servers.sync", Summary: "Check a connected server now: read its facts and containers, settle what a lost connection left, and apply its routes. The same check that runs when it connects.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite,
		Target: func(in NameIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in NameIn) (SyncOut, error) {
			if d.Sync == nil {
				return SyncOut{}, actions.Unavailable("remote servers are off: start ServerDock with --agent-listen and --agent-san first")
			}
			row, err := d.Registry.Get(ctx, in.Name)
			if errors.Is(err, ErrNotFound) {
				return SyncOut{}, actions.NotFound("no server named %q", in.Name)
			}
			if err != nil {
				return SyncOut{}, err
			}
			if d.Gate != nil {
				if err := d.Gate(); err != nil {
					return SyncOut{}, actions.Conflict("%v", err)
				}
			}
			res, err := d.Sync(ctx, row.Name)
			switch {
			case err == nil:
				return SyncOut{Name: row.Name, Synced: res.Applied && res.Reason == "", Applied: res.Applied, Reason: res.Reason}, nil
			case errors.Is(err, ErrNotFound):
				return SyncOut{}, actions.NotFound("no server named %q", in.Name)
			case errors.Is(err, ErrSyncOffline):
				return SyncOut{}, actions.Conflict("%s is not connected, so it cannot be checked now", row.Name)
			case errors.Is(err, ErrSyncRunning):
				return SyncOut{}, actions.Conflict("a check of %s is already running", row.Name)
			default:
				// A check that failed is an answer, not a server fault (R-8): the reason is cleaned and bounded.
				return SyncOut{Name: row.Name, Reason: agent.CleanText(err.Error(), 200)}, nil
			}
		},
	})
	actions.Register(r, actions.Def[NameIn, RemoveOut]{
		Name: "servers.remove", Summary: "Remove a revoked server from the list. Refused while a project, a DNS record, a tunnel, preview settings, an open move or the default builder setting points to it. Its keys, containers and volumes stay on that server: nothing is sent there. History keeps the name.",
		Risk: actions.RiskDestructive, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NameIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in NameIn) (RemoveOut, error) {
			got, err := d.Registry.Remove(ctx, in.Name)
			var used *InUseError
			switch {
			case errors.Is(err, ErrNotFound):
				return RemoveOut{}, actions.NotFound("no server named %q", in.Name)
			case errors.Is(err, ErrNotRevoked):
				return RemoveOut{}, actions.Conflict("%s is not revoked: revoke it first", in.Name)
			case errors.As(err, &used):
				return RemoveOut{}, actions.Conflict("%s", used.Error())
			case err != nil:
				return RemoveOut{}, err
			}
			if d.Forget != nil {
				d.Forget(got.Name)
			}
			// Its alerts would stand for a server that is nowhere listed.
			if d.Resolve != nil {
				for _, k := range []string{"server_offline", "server_instance_changed", "server_cert_expiring", "server_session_takeover", "server_old_cert_in_use", "server_certs_unchecked", alerts.KindInternalCAConfirm} {
					d.Resolve(k + ":" + strings.ToLower(got.Name))
				}
				d.Resolve(alerts.TunnelRevokedKey(got.Name))
				d.Resolve(alerts.TunnelDownKey(got.Name))
				d.Resolve(alerts.KindDNSRevokedServer + ":" + got.Name) // the name as stored
				for _, why := range []string{"", ":panel"} {
					d.Resolve(alerts.DNS01Refused(got.Name, why, "").Key)
				}
			}
			return RemoveOut(got), nil
		},
	})
	actions.Register(r, actions.Def[RevokeIn, RevokeOut]{
		Name: "servers.revoke", Summary: "Revoke a server: its certificate and any unused token stop working now, and its session is closed. The answer lists the DNS records that point at it; delete_dns deletes them and needs fresh two-factor confirmation; with dns_only it does only that, for a server revoked before.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true, RemovesAccess: true,
		Target: func(in RevokeIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in RevokeIn) (RevokeOut, error) {
			// Revoking always runs; deleting records is destructive. Refused before anything is
			// done, so that the same call can be made again after confirming.
			now := time.Now
			if d.Now != nil {
				now = d.Now
			}
			if in.DeleteDNS && !c.Actor.MFAFreshUntil().After(now()) {
				return RevokeOut{}, &actions.DeniedError{Reason: "fresh two-factor confirmation required to delete DNS records", Code: "mfa_required"}
			}
			if in.DNSOnly {
				return d.revokedRecords(ctx, in.Name)
			}
			name, err := d.Registry.Revoke(ctx, in.Name)
			if errors.Is(err, ErrNotFound) {
				return RevokeOut{}, actions.NotFound("no server named %q", in.Name)
			}
			if err != nil {
				return RevokeOut{}, err
			}
			out := RevokeOut{Name: name}
			if d.Resolve != nil {
				d.Resolve(alerts.KindInternalCAConfirm + ":" + strings.ToLower(name))
			}
			if d.Disconnect != nil {
				out.Disconnected = d.Disconnect(name)
			}
			if d.Forget != nil {
				d.Forget(name)
			}
			if d.Tunnel != nil {
				out.Tunnel = d.Tunnel(context.WithoutCancel(ctx), name)
			}
			if d.Records != nil {
				// The server is revoked whatever happens to its records.
				if out.DNSRecords, out.DNSNotice, err = d.Records(ctx, name, in.DeleteDNS); err != nil {
					out.DNSNotice = "The server is revoked, but its DNS records could not be handled: " + agent.CleanText(err.Error(), 200)
				}
			}
			return out, nil
		},
	})
}

// revokedRecords deletes the DNS records of a server that is revoked already. It revokes
// nothing: a new server that got the name is refused here and stays as it is.
func (d Deps) revokedRecords(ctx context.Context, asked string) (RevokeOut, error) {
	var out RevokeOut
	var state string
	err := d.Registry.DB.R.QueryRowContext(ctx, `SELECT name, state FROM servers WHERE name = ?`, asked).Scan(&out.Name, &state)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return RevokeOut{}, actions.NotFound("no server named %q", asked)
	case err != nil:
		return RevokeOut{}, err
	case state != StateRevoked:
		return RevokeOut{}, actions.ConflictCode("not_revoked", "%s is not revoked (it was enrolled or added again): nothing was done", out.Name)
	}
	if d.Records != nil {
		if out.DNSRecords, out.DNSNotice, err = d.Records(ctx, out.Name, true); err != nil {
			return RevokeOut{}, err
		}
	}
	return out, nil
}

// row is the stored part of a server's row; Connected only with the current certificate: a
// session on a revoked or replaced one is about to be closed and must not look healthy.
func (d Deps) row(_ context.Context, s Server) ServerOut {
	o := ServerOut{Name: s.Name, State: s.State, TokenExpiresAt: s.TokenExpiresAt, CertNotAfter: s.CertNotAfter,
		EnrolledAt: s.EnrolledAt, EnrolledFrom: s.EnrolledFrom, CreatedAt: s.CreatedAt}
	if d.Sessions != nil {
		for _, l := range d.Sessions() {
			if key(l.Name) == key(s.Name) && s.State == StateEnrolled && s.OwnsSerial(l.Serial) {
				o.Connected, o.ConnectedSince, o.AgentVersion, o.seq, o.synced = true, stamp(l.Since), l.AgentVersion, l.Seq, l.Synced
			}
		}
	}
	return o
}

func key(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// EnrollCommand is the shell text to run on the new server. The token goes into a
// new 0600 file (mktemp) through a here-document, never into argv (so not into ps),
// and the file is removed afterwards. Typed into an interactive shell, the
// here-document is kept in the shell's history like any other input: the token
// works once and expires, and the guide says to clear it if enrollment fails.
func EnrollCommand(serverURL, fingerprint, token string, force bool) string {
	if serverURL == "" {
		serverURL = "wss://HUB_ADDRESS:7443/agent/connect"
	}
	f := ""
	if force {
		f = " --force"
	}
	// mktemp makes a new 0600 file with an unpredictable name: a fixed path in /tmp
	// could be created first by another local user, who would then read the token.
	return "umask 077\n" +
		"T=$(mktemp) && cat > \"$T\" <<'EOF'\n" + token + "\nEOF\n" +
		"serverdock agent enroll --server '" + serverURL + "' --ca-fingerprint '" + fingerprint + "' --enroll-token-file \"$T\"" + f + "\n" +
		"rm -f \"$T\"\n"
}

// RenewRefusal is a renewal that was not started, with the reason for the operator. "Renew now"
// answers it with a 409. NotDue marks the one that is no refusal at all: the certificate is not
// within the renewal threshold.
type RenewRefusal struct {
	Msg    string
	NotDue bool
}

func (e *RenewRefusal) Error() string { return e.Msg }

// RenewOut is the output of servers.renew.
type RenewOut struct {
	Name      string `json:"name"`
	Installed bool   `json:"installed" doc:"a new certificate was installed on the server and its session was closed; it starts using it the next time it connects, normally within seconds. False means nothing was installed"`
}

// UpgradeRefusal is an upgrade of a server's agent that was not started, with the reason for the
// operator. The action answers it with a 409.
type UpgradeRefusal struct{ Msg string }

func (e *UpgradeRefusal) Error() string { return e.Msg }

// UpgradeOut is the output of servers.upgrade_agent.
type UpgradeOut struct {
	Name           string `json:"name"`
	From           string `json:"from" doc:"the agent's version before the upgrade"`
	To             string `json:"to" doc:"the version it was asked to install: this hub's own"`
	UpgradingUntil string `json:"upgrading_until" doc:"until when the server counts as upgrading; it is back sooner, once its new session has been checked"`
	Accepted       bool   `json:"accepted" doc:"true when the agent said it accepted the upgrade; false when the request was sent and no answer came back, so the outcome is not known yet"`
	Note           string `json:"note,omitempty" doc:"set when accepted is false: what is known and what to do"`
}

func registerUpgrade(r *actions.Registry, d Deps) {
	actions.Register(r, actions.Def[NameIn, RenewOut]{
		Name: "servers.renew", Summary: "Renew a connected server's certificate now (it is renewed on its own at 120 days before it expires). The server reconnects with the new certificate within seconds. Not for a stolen key: revoke and re-enroll instead.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in NameIn) string { return in.Name },
		Execute: func(ctx context.Context, c actions.Call, in NameIn) (RenewOut, error) {
			if d.Renew == nil {
				return RenewOut{}, actions.Unavailable("remote servers are off: start ServerDock with --agent-listen and --agent-san first")
			}
			if d.Gate != nil {
				if err := d.Gate(); err != nil {
					return RenewOut{}, actions.Conflict("%v", err)
				}
			}
			row, err := d.Registry.Get(ctx, in.Name)
			if errors.Is(err, ErrNotFound) {
				return RenewOut{}, actions.NotFound("no server named %q", in.Name)
			}
			if err != nil {
				return RenewOut{}, err
			}
			out, err := d.Renew(ctx, row.Name, string(c.Actor.Kind()), c.Actor.ID())
			var ref *RenewRefusal
			if errors.As(err, &ref) {
				return RenewOut{}, actions.Conflict("%s", ref.Msg)
			}
			if err != nil {
				return RenewOut{}, actions.Conflict("the renewal of %s did not finish: %s", row.Name, agent.CleanText(err.Error(), 200))
			}
			return out, nil
		},
	})
	actions.Register(r, actions.Def[NameIn, UpgradeOut]{
		Name: "servers.upgrade_agent", Summary: "Upgrade the agent on a server to this hub's version. Its session drops for a few seconds; on an edge server its sites are unreachable for those seconds.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NameIn) string { return in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in NameIn) (UpgradeOut, error) {
			if d.Upgrade == nil {
				return UpgradeOut{}, actions.Unavailable("remote servers are off: start ServerDock with --agent-listen and --agent-san first")
			}
			if d.Gate != nil {
				if err := d.Gate(); err != nil {
					return UpgradeOut{}, actions.Conflict("%v", err)
				}
			}
			row, err := d.Registry.Get(ctx, in.Name)
			if errors.Is(err, ErrNotFound) {
				return UpgradeOut{}, actions.NotFound("no server named %q", in.Name)
			}
			if err != nil {
				return UpgradeOut{}, err
			}
			out, err := d.Upgrade(ctx, row.Name)
			var ref *UpgradeRefusal
			if errors.As(err, &ref) {
				return UpgradeOut{}, actions.Conflict("%s", ref.Msg)
			}
			return out, err
		},
	})
}
