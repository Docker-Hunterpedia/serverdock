package deploy

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/alerts"
	"github.com/Docker-Hunterpedia/serverdock/internal/cloudflare"
	"github.com/Docker-Hunterpedia/serverdock/internal/domainstore"
	"github.com/Docker-Hunterpedia/serverdock/internal/housekeeping"
	"github.com/Docker-Hunterpedia/serverdock/internal/servers"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// The hub's side of the Cloudflare tunnel (plan 0041, track 41-E). The database says what is
// wanted on each server; EnsureTunnel sends that to the server, which makes its container match
// (internal/tunnel). No loop: it runs at start, after a server's sync, on the actions and in the
// daily run.

// TunnelWarning is shown above the button that creates a tunnel. It is not to be shortened.
const TunnelWarning = "Anyone who can manage tunnels in this Cloudflare account can reach this server's network: its SSH and panel ports and everything else that listens on it, other machines on the same network, and the cloud provider's metadata address. The Cloudflare account can also read and answer the traffic of the sites that go through the tunnel."

// TunnelRemoveWarning is shown before a tunnel is removed with the account token.
const TunnelRemoveWarning = "Deleting the tunnel at Cloudflare also ends its connections and deletes everything attached to it there, private network routes that a person added to this tunnel included."

const (
	// ensureTimeout bounds one EnsureTunnel: a pull and a wait for the new container.
	ensureTimeout = 11 * time.Minute
	// ensureWait is how long a request waits for it before it answers "still starting".
	ensureWait = 30 * time.Second
)

// tunnelResolver is *Resolver.
type tunnelResolver interface {
	For(ctx context.Context, srv Server, caps ...string) (*Lease, error)
}

func tunnelServerOf(name string) Server {
	if name == "" {
		return LocalServer()
	}
	return RemoteServer(name)
}

// errTunnelBusy is the answer to a caller who would wait for another change of the same tunnel.
func errTunnelBusy() error {
	return actions.Conflict("this server's tunnel is still being changed: try again in a minute")
}

// lockTunnel serialises what changes one server's tunnel. It waits as long as ctx lives.
func (s *DNS) lockTunnel(ctx context.Context, server string) (unlock func(), err error) {
	m, _ := s.tunnelLocks.LoadOrStore(strings.ToLower(server), make(chan struct{}, 1))
	ch := m.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	default:
	}
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-ctx.Done():
		return nil, errTunnelBusy()
	}
}

// lockForRequest is lockTunnel for a request: it waits at most ensureWait.
func (s *DNS) lockForRequest(ctx context.Context, server string) (func(), error) {
	wctx, cancel := context.WithTimeout(ctx, ensureWait)
	defer cancel()
	return s.lockTunnel(wctx, server)
}

func (s *DNS) life() context.Context {
	if s.Life != nil {
		return s.Life
	}
	return context.Background()
}

// EnsureTunnel makes the containers of a server ("": this one) match what the database wants:
// its tunnel, or none. It takes its own lease. Under the restore hold it does nothing: the old
// machine may still run the same tunnel. When a server took down a tunnel that was being removed,
// its row goes.
func (s *DNS) EnsureTunnel(ctx context.Context, server string) error {
	return s.applyTunnel(ctx, server, true)
}

// applyTunnel is EnsureTunnel; finish false leaves the rows of a removal to tunnel.remove.
func (s *DNS) applyTunnel(ctx context.Context, server string, finish bool) error {
	if s == nil || s.DB == nil || s.Box == nil || s.Servers == nil {
		return nil
	}
	unlock, err := s.lockTunnel(ctx, server)
	if err != nil {
		return err
	}
	defer unlock()
	held, err := s.Held(ctx)
	if err != nil || held {
		return err
	}
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return err
	}
	var wanted *agentops.TunnelWanted
	for _, t := range rows {
		if t.State != domainstore.TunnelOn {
			continue
		}
		secret, err := s.Box.Open(domainstore.TunnelSecretAAD(t.ID), t.Secret)
		if err != nil {
			return errors.New("the tunnel's secret cannot be opened: remove the tunnel and create it again")
		}
		wanted = &agentops.TunnelWanted{TunnelID: t.CFTunnelID, Account: t.AccountID, Secret: string(secret)}
		break
	}
	// A server that never had a tunnel is asked too, for a container without a row; an old
	// agent, or one without a proxy, cannot have one.
	lease, err := s.Servers.For(ctx, tunnelServerOf(server), agent.CapTunnel)
	if err == nil {
		defer lease.Release()
		err = lease.Ops.TunnelApply(ctx, wanted)
	}
	if err != nil && len(rows) == 0 {
		if s.Log != nil {
			s.Log.Debug("no tunnel check on this server", "server", server, "err", err.Error())
		}
		return nil
	}
	if err != nil || !finish || wanted != nil {
		return err
	}
	// The containers are gone, so a removal that waited for this is done.
	store := &domainstore.Store{DB: s.DB, Now: s.now}
	for _, t := range rows {
		if t.State == domainstore.TunnelRemoving {
			if err := store.DeleteTunnel(context.WithoutCancel(ctx), t.ID); err != nil {
				return err
			}
			s.resolve(alerts.TunnelDownKey(server))
		}
	}
	return nil
}

// ensureInBackground runs ensure on its own context and says how it ended.
func (s *DNS) ensureInBackground(server string, finish bool) <-chan error {
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(s.life(), ensureTimeout)
		defer cancel()
		err := s.applyTunnel(ctx, server, finish)
		if err != nil && s.Log != nil {
			s.Log.Warn("a Cloudflare tunnel is not as wanted", "server", server, "err", agent.CleanText(err.Error(), 300))
		}
		done <- err
	}()
	return done
}

// ensureTunnel makes a server's tunnel match what is wanted, after its sync. It does not block
// the sync and takes its own lease.
func (ss *ServerSync) ensureTunnel(_ context.Context, server string, _ *Lease) {
	if s := ss.cfg.DNS; s != nil && s.Servers != nil {
		s.ensureInBackground(server, true)
	}
}

// offline reports that a server cannot be asked now; its own alert says so.
func offline(err error) bool {
	return errors.Is(err, ErrServerOffline) || errors.Is(err, ErrServerUpgrading) || Transient(err)
}

// tunnelStatus asks a server how its tunnel is, now.
func (s *DNS) tunnelStatus(ctx context.Context, server string) (agentops.TunnelStatusResult, error) {
	lease, err := s.Servers.For(ctx, tunnelServerOf(server), agent.CapTunnel)
	if err != nil {
		return agentops.TunnelStatusResult{}, err
	}
	defer lease.Release()
	res, err := lease.Ops.TunnelStatus(ctx)
	res.Reason, res.Version = agent.CleanText(res.Reason, 300), agent.CleanText(res.Version, 32)
	return res, err
}

// TunnelsTask is the daily ensure of every tunnel. It looks once whether each is connected: no
// poller sees a lost connection sooner.
func (h *Housekeeping) TunnelsTask(ctx context.Context) (string, error) {
	s := h.DNS
	if s == nil || s.DB == nil || s.Servers == nil {
		return "", housekeeping.ErrSkipped
	}
	names, err := domainstore.TunnelServers(ctx, s.DB.R)
	if err != nil {
		return "", err
	}
	if held, err := s.Held(ctx); err != nil || held || len(names) == 0 {
		if err == nil {
			err = housekeeping.ErrSkipped
		}
		return "", err
	}
	down := 0
	for _, server := range names {
		if text := s.revokedTunnel(ctx, server); text != "" {
			down++
			continue
		}
		err := s.EnsureTunnel(ctx, server)
		if err != nil && s.Log != nil {
			s.Log.Warn("a Cloudflare tunnel is not as wanted", "server", server, "err", agent.CleanText(err.Error(), 300))
		}
		rows, rerr := domainstore.Tunnels(ctx, s.DB.R, server)
		if rerr != nil {
			return "", rerr
		}
		if len(rows) == 0 || rows[0].State != domainstore.TunnelOn || offline(err) {
			continue
		}
		// What counts is whether it is connected: a new image that cannot be pulled leaves the
		// old container serving.
		st, serr := s.tunnelStatus(ctx, server)
		if serr == nil && st.State == agentops.TunnelConnected {
			s.resolve(alerts.TunnelDownKey(server))
			continue
		}
		if offline(serr) {
			continue
		}
		reason := st.Reason
		switch {
		case err != nil:
			reason = agent.CleanText(err.Error(), 300)
		case serr != nil:
			reason = "the server could not be asked"
		}
		down++
		s.notice(alerts.TunnelDown(server, strings.TrimSuffix(reason, ".")))
	}
	return fmt.Sprintf("%d tunnel(s) checked, %d not connected", len(names), down), nil
}

// EnsureAllTunnels ensures every tunnel in the background: the hold after a restore has ended.
func (s *DNS) EnsureAllTunnels(ctx context.Context) {
	names, err := domainstore.TunnelServers(ctx, s.DB.R)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("the Cloudflare tunnels were not started", "err", err.Error())
		}
		return
	}
	for _, server := range names {
		s.ensureInBackground(server, true)
	}
}

// RevokedTunnel is called when a server is revoked: it says what still runs there and raises the
// alert that stays until the tunnel is removed. "" when the server had no tunnel.
func (s *DNS) RevokedTunnel(ctx context.Context, server string) string {
	if s == nil || s.DB == nil {
		return ""
	}
	return s.revokedTunnel(ctx, server)
}

// revokedTunnel is RevokedTunnel for a server that is revoked, and "" for any other.
func (s *DNS) revokedTunnel(ctx context.Context, server string) string {
	if server == "" || !serverRevoked(ctx, s.DB, server) {
		return ""
	}
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return ""
	}
	var names []string
	for _, t := range rows {
		if t.State != domainstore.TunnelLost {
			names = append(names, t.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	text := revokedTunnelText(names)
	s.notice(alerts.TunnelRevoked(server, text))
	return text
}

func revokedTunnelText(names []string) string {
	return "The tunnel " + listSome(names) + " is still there: cloudflared on that machine keeps running, and the tunnel still reaches the machine and its network. " +
		"To end it, remove the tunnel here with the account token, or delete it in Cloudflare (Zero Trust > Networks > Tunnels). " + TunnelRemoveWarning
}

func serverRevoked(ctx context.Context, db *store.Store, name string) bool {
	var state string
	err := db.R.QueryRowContext(ctx, `SELECT state FROM servers WHERE name = ?`, name).Scan(&state)
	return err == nil && state == servers.StateRevoked
}

// ---- actions ----

// TunnelStatusIn names a server.
type TunnelStatusIn struct {
	Server string `json:"server,omitempty" doc:"the enrolled server; empty: this server"`
}

// Validate implements actions.Validator.
func (in TunnelStatusIn) Validate() error { return validTunnelServer(in.Server) }

func validTunnelServer(name string) error {
	if name != "" && !servers.ValidName(name) {
		return actions.InvalidInput("that is not a server name")
	}
	return nil
}

// TunnelOut is a server's tunnel.
type TunnelOut struct {
	Server   string   `json:"server" doc:"empty: this server"`
	Exists   bool     `json:"exists"`
	Name     string   `json:"name,omitempty"`
	TunnelID string   `json:"tunnel_id,omitempty"`
	Account  string   `json:"account_id,omitempty"`
	State    string   `json:"state,omitempty" doc:"on, removing, or lost (its secret is gone: remove it and create a new one)"`
	Status   string   `json:"status,omitempty" doc:"connected, starting or not_connected, as the server answered just now"`
	Reason   string   `json:"reason,omitempty"`
	Version  string   `json:"version,omitempty" doc:"the cloudflared version, year.month.patch"`
	Domains  []string `json:"domains" doc:"the names that go through the tunnel"`
	Warning  string   `json:"warning" doc:"show this, unshortened, before a tunnel is created"`
	Removal  string   `json:"remove_warning" doc:"show this before a tunnel is removed with the account token"`
}

// TunnelCreateIn is the input of tunnel.create.
type TunnelCreateIn struct {
	Server       string `json:"server,omitempty" doc:"the enrolled server; empty: this server"`
	AccountToken string `json:"account_token" sd:"secret" doc:"a second Cloudflare API token with Account: Cloudflare Tunnel Edit; used once and not stored"`
	Accept       bool   `json:"accept" doc:"true: you read the warning of tunnel.status and accept it"`
	Zone         string `json:"zone,omitempty" doc:"only when the stored zones are in several accounts: the zone whose account gets the tunnel"`
}

// Validate implements actions.Validator.
func (in TunnelCreateIn) Validate() error {
	if !in.Accept {
		return actions.InvalidInput("set accept to true once you accept this: %s", TunnelWarning)
	}
	if in.Zone != "" {
		if _, err := zoneName(in.Zone); err != nil {
			return err
		}
	}
	if !cloudflare.ValidToken(in.AccountToken) {
		return actions.InvalidInput("%s", cloudflare.ErrBadToken)
	}
	return validTunnelServer(in.Server)
}

// Format keeps the token out of every formatted value.
func (in TunnelCreateIn) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "tunnel_create "+in.Server)
}

// TunnelCreateOut is its answer: the tunnel, and what is not yet as wanted.
type TunnelCreateOut struct {
	Leftover []string  `json:"leftover" doc:"older tunnels of this server's that ServerDock does not use, still listed in the Cloudflare account"`
	Tunnel   TunnelOut `json:"tunnel"`
	Problem  string    `json:"problem,omitempty" doc:"the tunnel was created, but this is not done yet; ask tunnel.status"`
}

// TunnelRemoveIn is the input of tunnel.remove.
type TunnelRemoveIn struct {
	Server       string `json:"server,omitempty" doc:"the enrolled server; empty: this server"`
	AccountToken string `json:"account_token,omitempty" sd:"secret" doc:"give the account token again to delete the tunnel at Cloudflare too; used once and not stored"`
}

// Validate implements actions.Validator.
func (in TunnelRemoveIn) Validate() error {
	if in.AccountToken != "" && !cloudflare.ValidToken(in.AccountToken) {
		return actions.InvalidInput("%s", cloudflare.ErrBadToken)
	}
	return validTunnelServer(in.Server)
}

// Format keeps the token out of every formatted value.
func (in TunnelRemoveIn) Format(f fmt.State, _ rune) {
	_, _ = io.WriteString(f, "tunnel_remove "+in.Server)
}

// TunnelRemoveOut is its answer.
type TunnelRemoveOut struct {
	Server  string   `json:"server"`
	Left    []string `json:"left" doc:"names of tunnels still listed in the Cloudflare account"`
	Problem string   `json:"problem,omitempty"`
}

// viaAddIn is the way-in part of domains.add (step 41-E4).
type viaAddIn struct{}

func registerTunnelActions(r *actions.Registry, d *svcDeps) {
	actions.Register(r, actions.Def[TunnelStatusIn, TunnelOut]{
		Name: "tunnel.status", Summary: "The Cloudflare tunnel of a server: whether there is one and, asked now, whether it is connected.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Target: func(in TunnelStatusIn) string { return in.Server },
		Execute: func(ctx context.Context, _ actions.Call, in TunnelStatusIn) (TunnelOut, error) {
			return d.tunnelShow(ctx, in.Server)
		},
	})
	actions.Register(r, actions.Def[TunnelCreateIn, TunnelCreateOut]{
		Name: "tunnel.create", Summary: "Create a Cloudflare tunnel for a server and start cloudflared there. The account token is used once and not stored. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in TunnelCreateIn) string { return in.Server },
		Execute: func(ctx context.Context, _ actions.Call, in TunnelCreateIn) (TunnelCreateOut, error) {
			return d.tunnelCreate(ctx, in)
		},
	})
	actions.Register(r, actions.Def[TunnelStatusIn, TunnelRetryOut]{
		Name: "tunnel.retry", Summary: "Try again to start a server's Cloudflare tunnel, or to finish its removal: what the daily run does, now.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin,
		Target: func(in TunnelStatusIn) string { return in.Server },
		Execute: func(ctx context.Context, _ actions.Call, in TunnelStatusIn) (TunnelRetryOut, error) {
			return d.tunnelRetry(ctx, in.Server)
		},
	})
	actions.Register(r, actions.Def[TunnelRemoveIn, TunnelRemoveOut]{
		Name: "tunnel.remove", Summary: "Stop a server's Cloudflare tunnel and forget it; with the account token it is deleted at Cloudflare too, with everything attached to it there (private routes included). It stays as being removed until the server has taken cloudflared down. Refused while domains use it. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in TunnelRemoveIn) string { return in.Server },
		Execute: func(ctx context.Context, _ actions.Call, in TunnelRemoveIn) (TunnelRemoveOut, error) {
			return d.tunnelRemove(ctx, in)
		},
	})
}

// TunnelRetryOut is the answer of tunnel.retry.
type TunnelRetryOut struct {
	Tunnel  TunnelOut `json:"tunnel"`
	Problem string    `json:"problem,omitempty" doc:"what still does not work"`
}

func (d *svcDeps) tunnelRetry(ctx context.Context, name string) (TunnelRetryOut, error) {
	var out TunnelRetryOut
	s, err := d.tunnelSide()
	if err != nil {
		return out, err
	}
	server, err := storedServer(ctx, s.DB, name)
	if err != nil {
		return out, err
	}
	if err := s.RefuseUnderHold(ctx); err != nil {
		return out, err
	}
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return out, err
	}
	if len(rows) == 0 {
		return out, actions.NotFound("this server has no tunnel")
	}
	select {
	case err := <-s.ensureInBackground(server, true):
		if err != nil {
			out.Problem = agent.CleanText(err.Error(), 300)
		}
	case <-time.After(ensureWait):
		out.Problem = "cloudflared is still being started"
	case <-ctx.Done():
		return out, errTunnelBusy()
	}
	out.Tunnel, err = d.tunnelShow(context.WithoutCancel(ctx), server)
	return out, err
}

func (d *svcDeps) tunnelSide() (*DNS, error) {
	s, err := d.dnsSide()
	if err == nil && s.Servers == nil {
		err = actions.Unavailable("tunnels are not available on this server")
	}
	return s, err
}

// storedServer is the registry's spelling of an enrolled server's name ("": this server).
func storedServer(ctx context.Context, db *store.Store, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	err := db.R.QueryRowContext(ctx, `SELECT name FROM servers WHERE name = ?`, name).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", actions.NotFound("there is no server of that name")
	}
	return name, err
}

func (d *svcDeps) tunnelShow(ctx context.Context, name string) (TunnelOut, error) {
	out := TunnelOut{Domains: []string{}, Warning: TunnelWarning, Removal: TunnelRemoveWarning}
	// What is stored is shown also where the server cannot be asked.
	var err error
	if out.Server, err = storedServer(ctx, d.DB, name); err != nil {
		return out, err
	}
	rows, err := domainstore.Tunnels(ctx, d.DB.R, out.Server)
	if err != nil {
		return out, err
	}
	names, err := domainstore.TunnelDomains(ctx, d.DB.R, out.Server)
	if err != nil {
		return out, err
	}
	out.Domains = append(out.Domains, names...)
	if len(rows) == 0 {
		return out, nil
	}
	t := rows[0]
	out.Exists, out.Name, out.TunnelID, out.Account, out.State = true, t.Name, t.CFTunnelID, t.AccountID, t.State
	if out.Server != "" && serverRevoked(ctx, d.DB, out.Server) {
		out.Status, out.Reason = agentops.TunnelNotConnected, revokedTunnelText([]string{t.Name})
		return out, nil
	}
	s, err := d.tunnelSide()
	if err != nil || t.State != domainstore.TunnelOn {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	st, err := s.tunnelStatus(ctx, out.Server)
	if err != nil {
		out.Status, out.Reason = agentops.TunnelNotConnected, "the server could not be asked: "+agent.CleanText(err.Error(), 200)
		return out, nil
	}
	out.Status, out.Reason, out.Version = st.State, st.Reason, st.Version
	return out, nil
}

// tunnelAccount is the Cloudflare account the tunnel is made in: that of the stored zones. A
// CNAME to a tunnel works only in a zone of the tunnel's own account.
func tunnelAccount(ctx context.Context, s *DNS, zone string) (string, error) {
	zones, err := domainstore.Zones(ctx, s.DB.R, "")
	if err != nil {
		return "", err
	}
	want := ""
	if zone != "" {
		want, _ = zoneName(zone)
	}
	account := ""
	for _, z := range zones {
		if want != "" && z.Name != want {
			continue
		}
		if account != "" && account != z.AccountID {
			return "", actions.Conflict("your zones are in several Cloudflare accounts: name the zone whose account gets the tunnel")
		}
		account = z.AccountID
	}
	if account == "" {
		return "", actions.Conflict("add the Cloudflare zone first, in Settings > DNS: the tunnel is made in its account")
	}
	return account, nil
}

func (d *svcDeps) tunnelCreate(ctx context.Context, in TunnelCreateIn) (TunnelCreateOut, error) {
	var out TunnelCreateOut
	s, err := d.tunnelSide()
	if err != nil {
		return out, err
	}
	server, err := storedServer(ctx, s.DB, in.Server)
	if err != nil {
		return out, err
	}
	if server == "" {
		if err := d.needProxy(); err != nil {
			return out, err
		}
	}
	leftover, err := d.makeTunnel(ctx, s, server, in)
	if err != nil {
		return out, err
	}
	out.Leftover = append([]string{}, leftover...)
	// From here the tunnel exists: what does not work yet is said, not turned into a failure.
	clean := context.WithoutCancel(ctx)
	if err := d.refreshServerRoutes(clean, server); err != nil {
		out.Problem = "the proxy does not listen for the tunnel yet: " + agent.CleanText(err.Error(), 200)
	}
	select {
	case err := <-s.ensureInBackground(server, true):
		if err != nil {
			out.Problem = agent.CleanText(err.Error(), 300)
		}
	case <-time.After(ensureWait):
		out.Problem = "cloudflared is still being started"
	}
	out.Tunnel, err = d.tunnelShow(clean, server)
	return out, err
}

// leftoverTunnels names the tunnels in the account that carry the name ServerDock gives this
// server's (prefix and six hex digits) and that no row knows: a create whose answer was lost.
// Nothing is deleted, and a listing that fails says nothing.
func leftoverTunnels(ctx context.Context, c *cloudflare.Client, account, prefix string, rows []domainstore.Tunnel) []string {
	all, err := c.ListTunnels(ctx, account, prefix)
	if err != nil {
		return nil
	}
	var out []string
	for _, t := range all {
		if b, err := hex.DecodeString(strings.TrimPrefix(t.Name, prefix)); err != nil || len(b) != 3 {
			continue
		}
		if !slices.ContainsFunc(rows, func(r domainstore.Tunnel) bool { return r.CFTunnelID == t.ID }) {
			out = append(out, t.Name)
		}
	}
	slices.Sort(out)
	return out
}

// makeTunnel creates the tunnel at Cloudflare and stores it.
func (d *svcDeps) makeTunnel(ctx context.Context, s *DNS, server string, in TunnelCreateIn) (leftover []string, err error) {
	unlock, err := s.lockForRequest(ctx, server)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.RefuseUnderHold(ctx); err != nil {
		return nil, err
	}
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return nil, err
	}
	for _, t := range rows {
		if t.State != domainstore.TunnelLost {
			return nil, actions.Conflict("this server already has a tunnel: remove it first")
		}
	}
	account, err := tunnelAccount(ctx, s, in.Zone)
	if err != nil {
		return nil, err
	}
	// Ask before anything is made: the agent may be old, without a proxy, or without Docker.
	if _, err := s.tunnelStatus(ctx, server); err != nil {
		var se *ServerError
		if errors.As(err, &se) {
			return nil, gateConflict(err)
		}
		return nil, actions.Conflict("this server cannot run a tunnel: it needs the proxy and Docker")
	}
	secret := make([]byte, 32)
	suffix := make([]byte, 3)
	if _, err := rand.Read(secret); err != nil {
		return nil, err
	}
	if _, err := rand.Read(suffix); err != nil {
		return nil, err
	}
	on := "local"
	if server != "" {
		on = server
	}
	prefix := "serverdock-" + s.Install[:min(8, len(s.Install))] + "-" + on + "-"
	name := prefix + hex.EncodeToString(suffix)
	c, err := s.TokenClient(in.AccountToken)
	if err != nil {
		return nil, err
	}
	leftover = leftoverTunnels(ctx, c, account, prefix, rows)
	encoded := base64.StdEncoding.EncodeToString(secret)
	// A caller who gives up does not leave a tunnel nobody knows about.
	clean := context.WithoutCancel(ctx)
	made, err := c.CreateTunnel(clean, account, name, encoded)
	switch {
	case errors.Is(err, cloudflare.ErrRefused):
		return nil, actions.Conflict("Cloudflare refused this token: it needs Account: Cloudflare Tunnel Edit on the account of your zone")
	case errors.Is(err, cloudflare.ErrUnreachable), errors.Is(err, cloudflare.ErrBadAnswer):
		return nil, actions.Unavailable("%s; the tunnel %s may have been made: look for it in your Cloudflare account, or create again, which names what is left over", err, name)
	case err != nil:
		return nil, cfError(err)
	}
	row := domainstore.Tunnel{Server: server, AccountID: account, CFTunnelID: made.ID, Name: name}
	err = (agentops.TunnelWanted{TunnelID: made.ID, Account: account, Secret: encoded}).Validate()
	if err == nil {
		err = s.DB.WriteTx(clean, func(tx *sql.Tx) error {
			return domainstore.AddTunnelTx(clean, tx, row, func(aad string) ([]byte, error) { return s.Box.Seal(aad, []byte(encoded)) }, s.now())
		})
	}
	if err != nil {
		if derr := c.DeleteTunnel(clean, account, made.ID); derr != nil {
			return nil, actions.Unavailable("the tunnel was made but could not be stored: delete %s in your Cloudflare account", name)
		}
		return nil, fmt.Errorf("storing the tunnel: %w", err)
	}
	return leftover, nil
}

// refreshServerRoutes applies a server's route list, so that its proxy listens for the tunnel or
// stops to.
func (d *svcDeps) refreshServerRoutes(ctx context.Context, server string) error {
	if server == "" {
		if d.Routes == nil || d.NoProxy {
			return nil
		}
		return d.Routes.Refresh(ctx)
	}
	if d.Servers == nil {
		return nil
	}
	routes, lease, err := d.Servers.DomainRoutes(ctx, server)
	if err != nil {
		return err
	}
	defer lease.Release()
	return routes.Refresh(WithLease(ctx, lease))
}

func (d *svcDeps) tunnelRemove(ctx context.Context, in TunnelRemoveIn) (TunnelRemoveOut, error) {
	out := TunnelRemoveOut{Left: []string{}}
	s, err := d.tunnelSide()
	if err != nil {
		return out, err
	}
	if out.Server, err = storedServer(ctx, s.DB, in.Server); err != nil {
		return out, err
	}
	store := &domainstore.Store{DB: s.DB, Now: s.now}
	rows, err := d.stopTunnel(ctx, s, store, out.Server)
	if err != nil {
		return out, err
	}
	clean := context.WithoutCancel(ctx)
	// A revoked server is never heard again: only Cloudflare can end its tunnel.
	revoked := out.Server != "" && serverRevoked(ctx, s.DB, out.Server)
	if revoked && in.AccountToken == "" {
		out.Problem = s.revokedTunnel(clean, out.Server)
		for _, t := range rows {
			out.Left = append(out.Left, t.Name)
		}
		return out, nil // the rows stay, so that it can be removed with the token
	}
	var c *cloudflare.Client
	if in.AccountToken != "" {
		if c, err = s.TokenClient(in.AccountToken); err != nil {
			return out, err
		}
	}
	gone, why := false, ""
	if !revoked {
		gone, why = d.takeDown(clean, s, out.Server)
	}
	unlock, err := s.lockForRequest(ctx, out.Server)
	if err != nil {
		return out, err
	}
	defer unlock()
	dropped := false
	for _, t := range rows {
		if c == nil {
			out.Left = append(out.Left, t.Name)
		} else if err := c.DeleteTunnel(clean, t.AccountID, t.CFTunnelID); err != nil && !errors.Is(err, cloudflare.ErrNotFound) {
			// The row stays, so that the removal can be asked for again.
			return out, actions.Unavailable("%s; the tunnel %s is still listed in your Cloudflare account: ask again, or delete it there", cfError(err), t.Name)
		}
		// A row stays only where Cloudflare did not delete the tunnel and its container may
		// still run, or where this machine's own container still runs. On an enrolled server a
		// dead tunnel's container goes with the next sync.
		if gone || c != nil && out.Server != "" {
			if err := store.DeleteTunnel(clean, t.ID); err != nil {
				return out, err
			}
			dropped = true
		}
	}
	if dropped {
		// Without its row nothing could ever end this alert, of a name revoked and enrolled
		// again for one.
		s.resolve(alerts.TunnelRevokedKey(out.Server))
	}
	switch {
	case revoked:
		out.Problem = "the tunnel is deleted at Cloudflare and reaches nothing; cloudflared may still run on the revoked machine: remove its container there"
		s.resolve(alerts.TunnelDownKey(out.Server))
	case gone:
		s.resolve(alerts.TunnelDownKey(out.Server))
	case dropped:
		s.resolve(alerts.TunnelDownKey(out.Server))
		out.Problem = why + "; the tunnel is deleted at Cloudflare, so it reaches nothing. cloudflared is removed when the server connects again"
	default:
		reach := "until then the tunnel may still reach that machine and its network"
		if c != nil {
			reach = "it is deleted at Cloudflare, so it reaches nothing"
		}
		out.Problem = why + "; " + reach + ". It stays here as being removed until cloudflared is gone; ServerDock tries again when the server connects and daily"
	}
	var lost []string
	for _, t := range rows {
		if t.State == domainstore.TunnelLost && c == nil {
			lost = append(lost, t.Name)
		}
	}
	if len(lost) > 0 {
		// Nothing here can stop what still runs it: the old machine of a name enrolled again.
		if out.Problem != "" {
			out.Problem += ". "
		}
		out.Problem += "the tunnel " + listSome(lost) + " was lost here (the server was enrolled again, or the panel's admin was reset), and a machine that had it may still run it: delete it in Cloudflare (Zero Trust > Networks > Tunnels)"
	}
	return out, nil
}

// takeDown closes the proxy's socket and stops cloudflared on a server that can be told. gone
// reports that no container is left; why says what is not done.
func (d *svcDeps) takeDown(ctx context.Context, s *DNS, server string) (gone bool, why string) {
	routesErr := d.refreshServerRoutes(ctx, server)
	select {
	case err := <-s.ensureInBackground(server, false):
		if err != nil {
			return false, "cloudflared is not stopped yet: " + agent.CleanText(err.Error(), 200)
		}
	case <-time.After(ensureWait * 2): // a stop takes cloudflared's grace period
		return false, "cloudflared is still being stopped"
	}
	if routesErr != nil && s.Log != nil {
		s.Log.Warn("the proxy was not told to close the tunnel's socket", "server", server, "err", agent.CleanText(routesErr.Error(), 300))
	}
	return true, ""
}

// stopTunnel records that a server's tunnel is being removed, and returns its rows.
func (d *svcDeps) stopTunnel(ctx context.Context, s *DNS, store *domainstore.Store, server string) ([]domainstore.Tunnel, error) {
	unlock, err := s.lockForRequest(ctx, server)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.RefuseUnderHold(ctx); err != nil {
		return nil, err
	}
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, actions.NotFound("this server has no tunnel")
	}
	names, err := domainstore.TunnelDomains(ctx, s.DB.R, server)
	if err != nil {
		return nil, err
	}
	if len(names) > 0 {
		return nil, actions.Conflict("these domains go through the tunnel: %s. Move or remove them first", listSome(names))
	}
	for _, t := range rows {
		if t.State == domainstore.TunnelOn {
			if err := store.SetTunnelState(ctx, t.ID, domainstore.TunnelRemoving); err != nil {
				return nil, err
			}
		}
	}
	return rows, nil
}

// viaPart puts into a server's domain part how each name reaches it, and whether the server has
// a tunnel: the proxy then serves the tunnel's socket. A name being removed with its tunnel
// keeps its way in the database; the socket goes with the tunnel's state.
func (d *domainRoutes) viaPart(ctx context.Context, r *Routes, p *domainPart) error {
	var n int
	if err := r.db.R.QueryRowContext(ctx, `SELECT count(*) FROM tunnels WHERE ifnull(server_name, '') = ? COLLATE NOCASE AND state = 'on'`, r.server).Scan(&n); err != nil {
		return fmt.Errorf("reading the tunnel: %w", err)
	}
	p.tunnel = n > 0
	rows, err := r.db.R.QueryContext(ctx, `SELECT name, via FROM domains WHERE via <> 'direct'`)
	if err != nil {
		return fmt.Errorf("reading the domains' way in: %w", err)
	}
	defer rows.Close()
	via := map[string]string{}
	for rows.Next() {
		var name, v string
		if err := rows.Scan(&name, &v); err != nil {
			return err
		}
		via[name] = v
	}
	for i := range p.specs {
		if !p.specs[i].Block {
			p.specs[i].Via = via[p.specs[i].Host]
		}
	}
	return rows.Err()
}
