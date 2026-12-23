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
	"strings"
	"sync"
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
const TunnelWarning = "Anyone who can manage tunnels in this Cloudflare account can reach this server's network: its SSH and panel ports, other machines on the same network, and the cloud provider's metadata address."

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

// lockTunnel serialises what changes one server's tunnel.
func (s *DNS) lockTunnel(server string) (unlock func()) {
	m, _ := s.tunnelLocks.LoadOrStore(strings.ToLower(server), &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *DNS) life() context.Context {
	if s.Life != nil {
		return s.Life
	}
	return context.Background()
}

// EnsureTunnel makes the containers of a server ("": this one) match what the database wants:
// its tunnel, or none. It takes its own lease. Under the restore hold it does nothing: the old
// machine may still run the same tunnel.
func (s *DNS) EnsureTunnel(ctx context.Context, server string) error {
	if s == nil || s.DB == nil || s.Box == nil || s.Servers == nil {
		return nil
	}
	defer s.lockTunnel(server)()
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
	return err
}

// ensureInBackground runs EnsureTunnel on its own context and says how it ended.
func (s *DNS) ensureInBackground(server string) <-chan error {
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(s.life(), ensureTimeout)
		defer cancel()
		err := s.EnsureTunnel(ctx, server)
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
		s.ensureInBackground(server)
	}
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
		err := s.EnsureTunnel(ctx, server)
		rows, rerr := domainstore.Tunnels(ctx, s.DB.R, server)
		if rerr != nil {
			return "", rerr
		}
		if len(rows) == 0 || rows[0].State != domainstore.TunnelOn {
			continue
		}
		st, serr := s.tunnelStatus(ctx, server)
		reason := st.Reason
		switch {
		case err != nil:
			reason = agent.CleanText(err.Error(), 300)
		case serr != nil:
			reason = "the server could not be asked"
		case st.State == agentops.TunnelConnected:
			s.resolve(alerts.TunnelDownKey(server))
			continue
		}
		down++
		s.notice(alerts.TunnelDown(server, strings.TrimSuffix(reason, ".")))
	}
	return fmt.Sprintf("%d tunnel(s) checked, %d not connected", len(names), down), nil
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
}

// TunnelCreateIn is the input of tunnel.create.
type TunnelCreateIn struct {
	Server       string `json:"server,omitempty" doc:"the enrolled server; empty: this server"`
	AccountToken string `json:"account_token" sd:"secret" doc:"a second Cloudflare API token with Account: Cloudflare Tunnel Edit; used once and not stored"`
	Zone         string `json:"zone,omitempty" doc:"only when the stored zones are in several accounts: the zone whose account gets the tunnel"`
}

// Validate implements actions.Validator.
func (in TunnelCreateIn) Validate() error {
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
	Tunnel  TunnelOut `json:"tunnel"`
	Problem string    `json:"problem,omitempty" doc:"the tunnel was created, but this is not done yet; ask tunnel.status"`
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
	actions.Register(r, actions.Def[TunnelRemoveIn, TunnelRemoveOut]{
		Name: "tunnel.remove", Summary: "Stop a server's Cloudflare tunnel and forget it; with the account token it is deleted at Cloudflare too. Refused while domains use it. Needs fresh two-factor confirmation; API tokens are always denied.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true,
		Target: func(in TunnelRemoveIn) string { return in.Server },
		Execute: func(ctx context.Context, _ actions.Call, in TunnelRemoveIn) (TunnelRemoveOut, error) {
			return d.tunnelRemove(ctx, in)
		},
	})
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
	out := TunnelOut{Domains: []string{}, Warning: TunnelWarning}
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
	if err := d.makeTunnel(ctx, s, server, in); err != nil {
		return out, err
	}
	// From here the tunnel exists: what does not work yet is said, not turned into a failure.
	clean := context.WithoutCancel(ctx)
	if err := d.refreshServerRoutes(clean, server); err != nil {
		out.Problem = "the proxy does not listen for the tunnel yet: " + agent.CleanText(err.Error(), 200)
	}
	select {
	case err := <-s.ensureInBackground(server):
		if err != nil {
			out.Problem = agent.CleanText(err.Error(), 300)
		}
	case <-time.After(ensureWait):
		out.Problem = "cloudflared is still being started"
	}
	out.Tunnel, err = d.tunnelShow(clean, server)
	return out, err
}

// makeTunnel creates the tunnel at Cloudflare and stores it.
func (d *svcDeps) makeTunnel(ctx context.Context, s *DNS, server string, in TunnelCreateIn) error {
	defer s.lockTunnel(server)()
	if err := s.RefuseUnderHold(ctx); err != nil {
		return err
	}
	rows, err := domainstore.Tunnels(ctx, s.DB.R, server)
	if err != nil {
		return err
	}
	for _, t := range rows {
		if t.State != domainstore.TunnelLost {
			return actions.Conflict("this server already has a tunnel: remove it first")
		}
	}
	account, err := tunnelAccount(ctx, s, in.Zone)
	if err != nil {
		return err
	}
	// Ask before anything is made: the agent may be old, without a proxy, or without Docker.
	if _, err := s.tunnelStatus(ctx, server); err != nil {
		var se *ServerError
		if errors.As(err, &se) {
			return gateConflict(err)
		}
		return actions.Conflict("this server cannot run a tunnel: it needs the proxy and Docker")
	}
	secret := make([]byte, 32)
	suffix := make([]byte, 3)
	if _, err := rand.Read(secret); err != nil {
		return err
	}
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	on := "local"
	if server != "" {
		on = server
	}
	name := "serverdock-" + s.Install[:min(8, len(s.Install))] + "-" + on + "-" + hex.EncodeToString(suffix)
	c, err := s.TokenClient(in.AccountToken)
	if err != nil {
		return err
	}
	encoded := base64.StdEncoding.EncodeToString(secret)
	// A caller who gives up does not leave a tunnel nobody knows about.
	clean := context.WithoutCancel(ctx)
	made, err := c.CreateTunnel(clean, account, name, encoded)
	switch {
	case errors.Is(err, cloudflare.ErrRefused):
		return actions.Conflict("Cloudflare refused this token: it needs Account: Cloudflare Tunnel Edit on the account of your zone")
	case err != nil:
		return cfError(err)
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
			return actions.Unavailable("the tunnel was made but could not be stored: delete %s in your Cloudflare account", name)
		}
		return fmt.Errorf("storing the tunnel: %w", err)
	}
	return nil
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
	if err := d.refreshServerRoutes(clean, out.Server); err != nil {
		out.Problem = "the server could not be told yet; it is when it connects again"
	}
	select {
	case err := <-s.ensureInBackground(out.Server):
		if err != nil {
			out.Problem = "cloudflared is not stopped yet; it is when the server connects again: " + agent.CleanText(err.Error(), 200)
		}
	case <-time.After(ensureWait * 2): // a stop takes cloudflared's grace period
		out.Problem = "cloudflared is still being stopped"
	}
	defer s.lockTunnel(out.Server)()
	var c *cloudflare.Client
	if in.AccountToken != "" {
		if c, err = s.TokenClient(in.AccountToken); err != nil {
			return out, err
		}
	}
	for _, t := range rows {
		if c == nil {
			out.Left = append(out.Left, t.Name)
		} else if err := c.DeleteTunnel(clean, t.AccountID, t.CFTunnelID); err != nil && !errors.Is(err, cloudflare.ErrNotFound) {
			// The row stays, so that the removal can be asked for again.
			return out, cfError(err)
		}
		if err := store.DeleteTunnel(clean, t.ID); err != nil {
			return out, err
		}
	}
	s.resolve(alerts.TunnelDownKey(out.Server))
	return out, nil
}

// stopTunnel records that a server's tunnel is being removed, and returns its rows.
func (d *svcDeps) stopTunnel(ctx context.Context, s *DNS, store *domainstore.Store, server string) ([]domainstore.Tunnel, error) {
	defer s.lockTunnel(server)()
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
