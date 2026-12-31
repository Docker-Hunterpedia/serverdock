package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
)

// The actions of plan 0053. Reading is for members; every change is an administrator's, in
// a browser session: it widens or closes what code can reach.

const (
	// testsPerMinute bounds the connection tests of one person.
	testsPerMinute = 10
	// applyAfterSave bounds bringing containers to a change that was just saved.
	applyAfterSave = 2 * time.Minute
	// codeConfirmReach asks the page to show Names and send them back as confirm.
	codeConfirmReach = "confirm_reach"
)

// NetworkDeps are what the network actions need.
type NetworkDeps struct {
	Nets *Nets
	// Box opens the saved variables, to see which services use the database.
	Box *secretbox.Box
	Log *slog.Logger
	Now func() time.Time
}

type netActions struct {
	NetworkDeps
	// save lets one change at a time read, check and write.
	save  sync.Mutex
	mu    sync.Mutex
	tests map[string][]time.Time // by person, within the last minute
}

// ---- inputs and outputs ----

// ProjectNetworksIn is the input of projects.networks.
type ProjectNetworksIn struct {
	Project string `json:"project" doc:"the project's name"`
}

// Validate implements actions.Validator.
func (in ProjectNetworksIn) Validate() error { return policy.ValidateName(in.Project) }

// NetMember is a service, by the names of its project and itself.
type NetMember struct {
	Project string `json:"project"`
	Service string `json:"service"`
}

func (m NetMember) validate() error {
	return errors.Join(policy.ValidateName(m.Project), policy.ValidateName(m.Service))
}

// NetworkView is one own or shared network.
type NetworkView struct {
	ID      int64       `json:"id"`
	Name    string      `json:"name"`
	Shared  bool        `json:"shared"`
	Members []NetMember `json:"members"`
	// Foreign are containers ServerDock did not make that are on it.
	Foreign []string `json:"foreign"`
}

// NetworkServiceView is one service of the project.
type NetworkServiceView struct {
	// Doubt: why "these two are apart" is not certain for a pair with this service.
	Doubt string `json:"doubt,omitempty" doc:"why a separation of this service is not certain, in words"`
	Name  string `json:"name"`
	// Kind is app, database, pooler or static.
	Kind string `json:"kind"`
	Port int    `json:"port,omitempty"`
	// NoInternet is the setting; Internet says what is true now: "yes", "no",
	// "not_applied", "unknown" or "through" (a network named in Through has a way out).
	NoInternet bool   `json:"no_internet"`
	Internet   string `json:"internet"`
	Through    string `json:"through,omitempty"`
	// Pending says that a saved change has not reached the containers.
	Pending bool `json:"pending"`
	// Public are the ways in from outside; while there is one, "no internet" is refused.
	Public   []string `json:"public"`
	Database string   `json:"database,omitempty" doc:"of a connection pooler: the database whose networks it follows"`
	Warnings []string `json:"warnings"`
}

// ProjectNetworksOut is the output of projects.networks.
type ProjectNetworksOut struct {
	Project string `json:"project"`
	Server  string `json:"server" doc:"the server's name, empty for this one"`
	// Unsupported says why the controls are off ("" they are on).
	Unsupported string `json:"unsupported,omitempty"`
	Preview     bool   `json:"preview"`
	// Doubt says why no pair of this server can be promised to be apart ("" none).
	Doubt string `json:"doubt,omitempty" doc:"why separation cannot be promised on this server, in words"`
	// Held says why what is pending here is not applied by itself, and what to do.
	Held      string               `json:"held,omitempty" doc:"why pending networks of this server are not applied by themselves, and what to do"`
	Preset    string               `json:"preset,omitempty" doc:"open or database when the saved networks are exactly that preset"`
	Services  []NetworkServiceView `json:"services"`
	Networks  []NetworkView        `json:"networks" doc:"the project's own networks, and every shared network of its server"`
	Elsewhere []NetMember          `json:"elsewhere" doc:"the services of the server's other projects that can join a shared network"`
}

// NetworkNew is a network to make, with its first members.
type NetworkNew struct {
	Name     string   `json:"name"`
	Services []string `json:"services,omitempty" doc:"services of the project"`
}

// NetworkChange adds a service to a network, or takes it out.
type NetworkChange struct {
	Network int64  `json:"network"`
	Project string `json:"project,omitempty" doc:"of the service; empty: the project"`
	Service string `json:"service"`
}

// InternetChange turns a service's way to the internet on or off.
type InternetChange struct {
	Service string `json:"service"`
	On      bool   `json:"on"`
}

// NetworksSaveIn is the input of networks.save: changes, not the whole picture, so that two
// people do not overwrite each other. With no change it applies what is pending again.
type NetworksSaveIn struct {
	Project  string           `json:"project"`
	Create   []NetworkNew     `json:"create,omitempty"`
	Join     []NetworkChange  `json:"join,omitempty"`
	Leave    []NetworkChange  `json:"leave,omitempty"`
	Internet []InternetChange `json:"internet,omitempty"`
	Confirm  []string         `json:"confirm,omitempty" doc:"what the refusal confirm_reach listed, sent back unchanged"`
}

// Validate implements actions.Validator.
func (in NetworksSaveIn) Validate() error {
	if err := policy.ValidateName(in.Project); err != nil {
		return err
	}
	if len(in.Create) > maxOwnNetworks || len(in.Join) > 100 || len(in.Leave) > 100 || len(in.Internet) > 100 || len(in.Confirm) > 2000 {
		return errors.New("too many changes at once")
	}
	for _, c := range in.Create {
		if err := policy.ValidateName(c.Name); err != nil {
			return fmt.Errorf("the network's name: %w", err)
		}
		for _, s := range c.Services {
			if err := policy.ValidateName(s); err != nil {
				return err
			}
		}
	}
	for _, c := range slices.Concat(in.Join, in.Leave) {
		if c.Network <= 0 || policy.ValidateName(c.Service) != nil || (c.Project != "" && policy.ValidateName(c.Project) != nil) {
			return errors.New("a change needs a network and a service")
		}
	}
	for _, c := range in.Internet {
		if err := policy.ValidateName(c.Service); err != nil {
			return err
		}
	}
	return nil
}

// NetworksDeleteIn is the input of networks.delete.
type NetworksDeleteIn struct {
	Project string   `json:"project"`
	Network int64    `json:"network"`
	Confirm []string `json:"confirm,omitempty"`
}

// Validate implements actions.Validator.
func (in NetworksDeleteIn) Validate() error {
	if in.Network <= 0 || len(in.Confirm) > 2000 {
		return errors.New("a network is needed")
	}
	return policy.ValidateName(in.Project)
}

// NetworksPresetIn is the input of networks.preset.
type NetworksPresetIn struct {
	Project string   `json:"project"`
	Preset  string   `json:"preset" enum:"open,database"`
	Confirm []string `json:"confirm,omitempty"`
}

// Validate implements actions.Validator.
func (in NetworksPresetIn) Validate() error {
	if (in.Preset != "open" && in.Preset != "database") || len(in.Confirm) > 2000 {
		return errors.New("the preset is open or database")
	}
	return policy.ValidateName(in.Project)
}

// ServiceNetworksSetIn is the input of services.networks_set: the networks one service is
// in, and its way to the internet.
type ServiceNetworksSetIn struct {
	Service  string   `json:"service" doc:"<project>/<service>"`
	Networks []int64  `json:"networks"`
	Internet bool     `json:"internet"`
	Confirm  []string `json:"confirm,omitempty"`
}

// Validate implements actions.Validator.
func (in ServiceNetworksSetIn) Validate() error {
	if len(in.Networks) > 2*maxServiceNets || len(in.Confirm) > 2000 {
		return errors.New("too many networks")
	}
	return in.member().validate()
}

func (in ServiceNetworksSetIn) member() NetMember {
	project, service, _ := strings.Cut(in.Service, "/")
	return NetMember{project, service}
}

// SharedCreateIn is the input of networks.shared_create.
type SharedCreateIn struct {
	Server  string      `json:"server,omitempty" doc:"empty for this server"`
	Name    string      `json:"name"`
	Members []NetMember `json:"members,omitempty"`
	Confirm []string    `json:"confirm,omitempty"`
}

// Validate implements actions.Validator.
func (in SharedCreateIn) Validate() error {
	if err := policy.ValidateName(in.Name); err != nil {
		return fmt.Errorf("the network's name: %w", err)
	}
	if len(in.Members) > 100 || len(in.Confirm) > 2000 || len(in.Server) > 64 {
		return errors.New("too many services")
	}
	for _, m := range in.Members {
		if err := m.validate(); err != nil {
			return err
		}
	}
	return nil
}

// SharedDeleteIn is the input of networks.shared_delete.
type SharedDeleteIn struct {
	Server  string   `json:"server,omitempty"`
	Network int64    `json:"network"`
	Confirm []string `json:"confirm,omitempty"`
}

// Validate implements actions.Validator.
func (in SharedDeleteIn) Validate() error {
	if in.Network <= 0 || len(in.Confirm) > 2000 || len(in.Server) > 64 {
		return errors.New("a network is needed")
	}
	return nil
}

// NetPending is a service whose change has not been applied, and why.
type NetPending struct {
	Project string `json:"project"`
	Service string `json:"service"`
	Message string `json:"message"`
}

// NetworksChangeOut is the output of every change: saved, and what is not applied yet.
type NetworksChangeOut struct {
	Pending []NetPending `json:"pending"`
}

// NetworkTestIn is the input of networks.test: two services, never a name or a port of the
// caller's own.
type NetworkTestIn struct {
	From NetMember `json:"from"`
	To   NetMember `json:"to"`
}

// Validate implements actions.Validator.
func (in NetworkTestIn) Validate() error {
	if in.From == in.To {
		return errors.New("choose two different services")
	}
	return errors.Join(in.From.validate(), in.To.validate())
}

// NetworkTestOut is what the test found: reached, not_found, refused, timeout or not_tested.
type NetworkTestOut struct {
	Result string `json:"result"`
	Name   string `json:"name,omitempty" doc:"the name that was asked"`
	Port   int    `json:"port,omitempty"`
	Millis int64  `json:"ms"`
	// Through is the network the answer came from: a network's name, or empty for the
	// project network.
	Through string `json:"through,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// DockerNetworksIn is the input of docker.networks.
type DockerNetworksIn struct {
	Server string `json:"server,omitempty"`
}

// Validate implements actions.Validator.
func (in DockerNetworksIn) Validate() error {
	if len(in.Server) > 64 {
		return errors.New("unknown server")
	}
	return nil
}

// DockerNetworkView is one network ServerDock made or records, by its Docker name.
type DockerNetworkView struct {
	DockerName string `json:"docker_name"`
	// Kind is web, web_off, project, own or shared.
	Kind    string      `json:"kind"`
	ID      int64       `json:"id,omitempty"`
	Name    string      `json:"name,omitempty"`
	Project string      `json:"project,omitempty"`
	Subnet  string      `json:"subnet,omitempty"`
	Members []NetMember `json:"members"`
	Pending []string    `json:"pending,omitempty" doc:"members (project/service) whose saved networks are not applied yet"`
}

// DockerNetworksOut is the output of docker.networks.
type DockerNetworksOut struct {
	Unsupported string              `json:"unsupported,omitempty"`
	Doubt       string              `json:"doubt,omitempty" doc:"why separation cannot be promised on this server, in words"`
	Networks    []DockerNetworkView `json:"networks"`
	Services    []NetMember         `json:"services" doc:"what can join a shared network of this server"`
}

// ---- registration ----

// RegisterNetworkActions registers the actions of plan 0053.
func RegisterNetworkActions(reg *actions.Registry, deps NetworkDeps) {
	if deps.Nets == nil {
		panic("deploy: RegisterNetworkActions needs Nets")
	}
	if deps.Log == nil {
		deps.Log = slog.New(slog.DiscardHandler)
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	a := &netActions{NetworkDeps: deps, tests: map[string][]time.Time{}}
	actions.Register(reg, actions.Def[ProjectNetworksIn, ProjectNetworksOut]{
		Name: "projects.networks", Summary: "Which services of a project can reach each other: its networks, the shared ones of its server, and what is not applied yet.",
		Risk: actions.RiskRead, Scope: actions.ScopeRead,
		Target: func(in ProjectNetworksIn) string { return "project:" + in.Project },
		Execute: func(ctx context.Context, c actions.Call, in ProjectNetworksIn) (ProjectNetworksOut, error) {
			return a.read(ctx, c.Actor.Role() == actions.RoleAdmin, in)
		},
	})
	actions.Register(reg, actions.Def[NetworksSaveIn, NetworksChangeOut]{
		Name: "networks.save", Summary: "Add networks, change who is in them, and turn a service's internet on or off; applies at once, without a restart.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetworksSaveIn) string { return "project:" + in.Project },
		Execute: func(ctx context.Context, _ actions.Call, in NetworksSaveIn) (NetworksChangeOut, error) {
			return a.saveProject(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[NetworksDeleteIn, NetworksChangeOut]{
		Name: "networks.delete", Summary: "Take every service out of a project's network and remove it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetworksDeleteIn) string { return fmt.Sprintf("project:%s/network:%d", in.Project, in.Network) },
		Execute: func(ctx context.Context, _ actions.Call, in NetworksDeleteIn) (NetworksChangeOut, error) {
			return a.delete(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[NetworksPresetIn, NetworksChangeOut]{
		Name: "networks.preset", Summary: "Open the project (no network of its own) or protect its database (the data and its users apart from the rest).",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in NetworksPresetIn) string { return "project:" + in.Project + " preset:" + in.Preset },
		Execute: func(ctx context.Context, _ actions.Call, in NetworksPresetIn) (NetworksChangeOut, error) {
			return a.preset(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[ServiceNetworksSetIn, NetworksChangeOut]{
		Name: "services.networks_set", Summary: "Set the networks one service is in, and whether it reaches the internet.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in ServiceNetworksSetIn) string { return in.Service },
		Execute: func(ctx context.Context, _ actions.Call, in ServiceNetworksSetIn) (NetworksChangeOut, error) {
			return a.setService(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[SharedCreateIn, NetworksChangeOut]{
		Name: "networks.shared_create", Summary: "Make a network that projects of one server share.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in SharedCreateIn) string { return "shared-network:" + in.Name },
		Execute: func(ctx context.Context, _ actions.Call, in SharedCreateIn) (NetworksChangeOut, error) {
			return a.sharedCreate(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[SharedDeleteIn, NetworksChangeOut]{
		Name: "networks.shared_delete", Summary: "Take every service out of a shared network and remove it.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, SessionOnly: true,
		Target: func(in SharedDeleteIn) string { return fmt.Sprintf("shared-network:%d", in.Network) },
		Execute: func(ctx context.Context, _ actions.Call, in SharedDeleteIn) (NetworksChangeOut, error) {
			return a.sharedDelete(ctx, in)
		},
	})
	actions.Register(reg, actions.Def[NetworkTestIn, NetworkTestOut]{
		Name: "networks.test", Summary: "Try, from one service, to resolve another's name and open one connection to its port.",
		Risk: actions.RiskMutate, Scope: actions.ScopeWrite, SessionOnly: true,
		Target:  func(in NetworkTestIn) string { return in.From.Project + "/" + in.From.Service },
		Execute: a.test,
	})
	actions.Register(reg, actions.Def[DockerNetworksIn, DockerNetworksOut]{
		Name: "docker.networks", Summary: "The networks ServerDock made on a server: what each is for, its range and who is in it.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin,
		Target: func(in DockerNetworksIn) string { return "server:" + cmpOr(in.Server, "local") },
		Execute: func(ctx context.Context, _ actions.Call, in DockerNetworksIn) (DockerNetworksOut, error) {
			return a.docker(ctx, in)
		},
	})
}

func (a *netActions) fail(err error, what string) error {
	var ue *actions.UserError
	if errors.As(err, &ue) {
		return err
	}
	a.Log.Error("a network action failed", "what", what, "err", agent.CleanText(err.Error(), 300))
	return fmt.Errorf("deploy: networks: %s: %w", what, err)
}

type netProject struct {
	id      int64
	name    string
	server  string
	preview bool
}

func (a *netActions) project(ctx context.Context, name string) (netProject, error) {
	p := netProject{name: name}
	var server sql.NullString
	err := a.Nets.cfg.DB.R.QueryRowContext(ctx, `SELECT p.id, p.name, p.server_name, EXISTS (SELECT 1 FROM previews v WHERE v.project_id = p.id)
		FROM projects p WHERE p.name = ?`, name).Scan(&p.id, &p.name, &server, &p.preview)
	if errors.Is(err, sql.ErrNoRows) {
		return p, actions.NotFound("no project %s", name)
	}
	p.server = server.String
	return p, err
}

// host is the server, or a refusal that says why its networks cannot be changed.
func (a *netActions) host(ctx context.Context, server string) (NetHost, func(), error) {
	h, err := a.Nets.cfg.Host(ctx, server)
	if err != nil {
		return NetHost{}, nil, &actions.UserError{Kind: actions.ErrUnavailable, Msg: fmt.Sprintf("server %s did not answer; nothing was changed", cmpOr(server, "local"))}
	}
	release := func() {
		if h.Release != nil {
			h.Release()
		}
	}
	return h, release, nil
}

// ---- reading ----

func (a *netActions) read(ctx context.Context, admin bool, in ProjectNetworksIn) (ProjectNetworksOut, error) {
	out := ProjectNetworksOut{Project: in.Project, Services: []NetworkServiceView{}, Networks: []NetworkView{}, Elsewhere: []NetMember{}}
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return out, a.fail(err, "read")
	}
	out.Project, out.Server, out.Preview = p.name, p.server, p.preview
	m, err := loadNetModel(ctx, a.Nets.cfg.DB.R, p.server)
	if err != nil {
		return out, a.fail(err, "read")
	}
	// What the server says, asked once. Unknown stays unknown.
	var h NetHost
	h.Release = nil
	connected := false
	if got, err := a.Nets.cfg.Host(ctx, p.server); err == nil {
		h, connected, out.Unsupported = got, got.Unsupported == "", got.Unsupported
		if h.Release != nil {
			defer h.Release()
		}
	} else {
		out.Unsupported = fmt.Sprintf("server %s did not answer", cmpOr(p.server, "local"))
	}
	rctx, cancel := bounded(ctx)
	defer cancel()
	foreign := map[string][]string{}
	strangers := map[int64]string{} // per service of this project: who is on a network without being in it
	if !connected {
		out.Doubt = "The server could not be asked."
	}
	want := map[int64]*netService{}
	for _, id := range m.ids() {
		if s := m.services[id]; s.Project == p.id && s.needs() && !s.Static {
			want[id] = s
		}
	}
	seen := map[int64][]agentops.NetworkOn{}
	unknown := map[int64]bool{}
	taskBehind := map[int64]bool{}
	if connected {
		{
			// Read for every project: the preset is offered to one without networks too.
			keep := []int64{}
			for _, n := range m.networks {
				keep = append(keep, n.ID)
			}
			res, err := h.Ops.NetworkSweep(rctx, agentops.NetworkSweepArgs{Keep: keep, Look: true})
			if err != nil {
				out.Doubt = "The server's networks could not be read."
			} else {
				out.Doubt = filterDoubt(res.Filtering)
				// What is not in a cut list is not known.
				if out.Doubt == "" && len(res.Members) >= agentops.MaxSweepMembers {
					out.Doubt = "This server lists too many containers on its networks to check them all."
				}
				strangers = joinedByHand(h.Instance, p.id, m, res.Members)
				for _, mem := range res.Members {
					if mem.Service == "" {
						foreign[mem.Network] = append(foreign[mem.Network], mem.Container)
					}
				}
			}
		}
		if len(want) > 0 {
			cs, err := containersOf(rctx, h.Ops, want)
			for _, c := range cs {
				res, err := apply(rctx, h.Ops, agentops.NetworkApplyArgs{Phase: agentops.PhaseRead, Container: c.id})
				if err != nil {
					unknown[c.service.ID] = true
					continue
				}
				seen[c.service.ID] = append(seen[c.service.ID], res.On...)
				if c.task && c.service.pending() {
					taskBehind[c.service.ID] = true
				}
			}
			if err != nil {
				for id := range want {
					unknown[id] = true
				}
			}
		}
	}
	for _, id := range m.ids() {
		s := m.services[id]
		if s.Project != p.id {
			if !s.Static && !s.Preview && s.Database == 0 {
				out.Elsewhere = append(out.Elsewhere, NetMember{s.ProjectName, s.Name})
			}
			continue
		}
		v := NetworkServiceView{Name: s.Name, Kind: "app", Port: s.Port, NoInternet: s.NoInternet, Pending: s.pending(), Public: publicWays(s), Warnings: []string{}, Internet: "yes"}
		switch {
		case s.Static:
			v.Kind = "static"
		case s.Database != 0:
			v.Kind = "pooler"
			if d := m.services[s.Database]; d != nil {
				v.Database = d.Name
			}
		case s.IsDatabase:
			v.Kind = "database"
		}
		if taskBehind[id] {
			v.Warnings = append(v.Warnings, "A task of "+s.Name+" may still be running with the networks it started with.")
		}
		for _, on := range seen[id] {
			if !admin && !on.Ours {
				on.Name = agentops.OthersNetwork
			}
			switch {
			case !on.Internal && !on.Ours && v.Through == "":
				v.Through = on.Name
			case !on.Ours:
				w := "Also on " + on.Name + ", which ServerDock did not make."
				if on.Name == agentops.OthersNetwork {
					w = "Also on " + on.Name + "."
				}
				if !slices.Contains(v.Warnings, w) {
					v.Warnings = append(v.Warnings, w)
				}
			}
			if on.IPv6 && on.Ours && !slices.Contains(v.Warnings, ipv6Warning) {
				v.Warnings = append(v.Warnings, ipv6Warning)
			}
			// What can carry a connection the settings do not show.
			switch {
			case !on.Ours && on.Name == agentops.OthersNetwork:
				v.Doubt = s.Name + " is also on " + on.Name
			case !on.Ours:
				v.Doubt = s.Name + " is also on " + on.Name + ", which ServerDock did not make"
			case on.IPv6:
				v.Doubt = s.Name + " has an IPv6 address, which the networks do not separate"
			}
		}
		if !s.pending() && h.Instance != "" {
			if extra := beyond(h.Instance, s, m, seen[id]); extra != "" {
				v.Warnings = append(v.Warnings, "Also on "+extra+", though the settings say otherwise.")
				v.Doubt = s.Name + " is also on " + extra
			}
		}
		if who := strangers[id]; who != "" {
			if w := "Also: " + who + ", though the settings say otherwise."; !slices.Contains(v.Warnings, w) {
				v.Warnings = append(v.Warnings, w)
			}
			v.Doubt = who
		}
		if unknown[id] {
			v.Doubt = "the containers of " + s.Name + " could not be read"
		}
		switch {
		case s.pending():
			v.Internet = "not_applied"
		case v.Through != "":
			v.Internet = "through"
		case s.NoInternet && (unknown[id] || !connected || out.Doubt != ""):
			v.Internet = "unknown"
		case s.NoInternet:
			v.Internet = "no"
			for _, on := range seen[id] {
				if !on.Internal {
					v.Internet = "not_applied"
				}
			}
		}
		out.Services = append(out.Services, v)
	}
	for _, n := range m.networks {
		if n.Project != 0 && n.Project != p.id {
			continue
		}
		v := NetworkView{ID: n.ID, Name: n.Name, Shared: n.Project == 0, Members: []NetMember{}, Foreign: []string{}}
		for _, id := range m.ids() {
			s := m.services[id]
			if s.in(n.ID) {
				v.Members = append(v.Members, NetMember{s.ProjectName, s.Name})
			}
		}
		if h.Instance != "" {
			// Others' containers are named to administrators only, as on the Docker page.
			if admin {
				v.Foreign = append(v.Foreign, foreign[policy.OwnNetworkName(h.Instance, n.ID)]...)
			} else if len(foreign[policy.OwnNetworkName(h.Instance, n.ID)]) > 0 {
				v.Foreign = append(v.Foreign, "a container ServerDock did not make")
			}
		}
		out.Networks = append(out.Networks, v)
	}
	out.Preset = a.presetNow(ctx, p, m)
	// Asked only when something is pending: after a restore it looks at every app of the server.
	if connected && slices.ContainsFunc(out.Services, func(s NetworkServiceView) bool { return s.Pending }) {
		if held, _, err := a.Nets.outsideUp(rctx, h.Ops); err == nil && held {
			out.Held = outsideNetworks
		}
	}
	slices.SortFunc(out.Services, func(x, y NetworkServiceView) int { return strings.Compare(x.Name, y.Name) })
	slices.SortFunc(out.Elsewhere, func(x, y NetMember) int { return strings.Compare(x.Project+"/"+x.Service, y.Project+"/"+y.Service) })
	return out, nil
}

// joinedByHand finds the services the server lists on an own or shared network that the
// settings do not put them in. Such a service reaches what is on it, so nothing is promised
// about it: the answer marks, per service of the project, the stranger itself, or for one of
// another project the services here that are on that network.
func joinedByHand(instance string, project int64, m *netModel, members []agentops.NetworkMember) map[int64]string {
	out := map[int64]string{}
	on := map[int64][]*netService{} // by network
	for _, mem := range members {
		nid, own := policy.ParseOwnNetworkName(instance, mem.Network)
		sid, err := strconv.ParseInt(mem.Service, 10, 64)
		if s := m.services[sid]; own && err == nil && s != nil {
			on[nid] = append(on[nid], s)
		}
	}
	for nid, list := range on {
		name := policy.OwnNetworkName(instance, nid)
		for _, n := range m.networks {
			if n.ID == nid {
				name = n.Name
			}
		}
		for _, s := range list {
			// A change that is not applied yet is said as that.
			if s.in(nid) || s.Project == project && s.pending() {
				continue
			}
			if s.Project == project {
				out[s.ID] = s.Name + " is on the network " + name
				continue
			}
			who := s.ProjectName + "/" + s.Name + " is on the network " + name
			for _, id := range m.ids() {
				if t := m.services[id]; t.Project == project && (t.in(nid) || slices.Contains(list, t)) {
					out[t.ID] = who
				}
			}
		}
	}
	return out
}

const ipv6Warning = "Not separated over IPv6: this container has an IPv6 address."

// filterDoubt is why separation cannot be promised on a server, in words; "" it can.
func filterDoubt(f agentops.Filtering) string {
	switch {
	case f.FilterOff != "":
		return "Networks do not separate anything on this server: " + agent.CleanText(f.FilterOff, 200)
	case f.FilterUnknown != "":
		return "Whether this server keeps networks apart could not be checked: " + agent.CleanText(f.FilterUnknown, 200)
	}
	return ""
}

func (s *netService) in(network int64) bool {
	has := func(n netRow) bool { return n.ID == network }
	return slices.ContainsFunc(s.Own, has) || slices.ContainsFunc(s.Shared, has)
}

// publicWays are the ways into a service from outside the server.
func publicWays(s *netService) []string {
	out := []string{}
	out = append(out, s.Domains...)
	if s.PublicPort != 0 {
		out = append(out, "public port "+strconv.Itoa(s.PublicPort))
	}
	for _, f := range s.Forwards {
		out = append(out, "public port "+f)
	}
	if s.DatabaseOpen {
		out = append(out, "database access from outside")
	}
	return out
}

// ---- changing ----

// draft is a change to the model, before it is written.
type draft struct {
	m *netModel
	// members is what every service is in afterwards, offline whether it has no internet.
	members map[int64][]int64
	offline map[int64]bool
	created []netRow // ids below zero until written
	removed []int64
	// fromProject is the project the change is made from, 0 for a change of the server's.
	fromProject int64
}

func newDraft(m *netModel) *draft {
	d := &draft{m: m, members: map[int64][]int64{}, offline: map[int64]bool{}}
	for id, s := range m.services {
		for _, n := range slices.Concat(s.Own, s.Shared) {
			d.members[id] = append(d.members[id], n.ID)
		}
		d.offline[id] = s.NoInternet
	}
	return d
}

func (d *draft) network(id int64) (netRow, bool) {
	if i := slices.IndexFunc(d.created, func(n netRow) bool { return n.ID == id }); i >= 0 {
		return d.created[i], true
	}
	if slices.Contains(d.removed, id) {
		return netRow{}, false
	}
	return d.m.network(id)
}

func (d *draft) create(name string, project int64) (int64, error) {
	count := 0
	for _, n := range slices.Concat(d.m.networks, d.created) {
		if n.Project != project || slices.Contains(d.removed, n.ID) {
			continue
		}
		if n.Name == name {
			return 0, actions.Conflict("there is already a network called %s", name)
		}
		count++
	}
	switch {
	case project != 0 && count >= maxOwnNetworks:
		return 0, actions.Conflict("a project has at most %d networks of its own", maxOwnNetworks)
	case project == 0 && count >= maxSharedNetworks:
		return 0, actions.Conflict("a server has at most %d shared networks", maxSharedNetworks)
	}
	id := int64(-1 - len(d.created))
	d.created = append(d.created, netRow{ID: id, Name: name, Project: project})
	return id, nil
}

// service is a service of the model that a person may put in networks.
func (d *draft) service(project, name string) (*netService, error) {
	for _, id := range d.m.ids() {
		s := d.m.services[id]
		if s.ProjectName != project || s.Name != name {
			continue
		}
		switch {
		case s.Static:
			return nil, actions.Conflict("%s/%s is a static site: it has no container, so it is in no network", project, name)
		case s.Database != 0:
			return nil, actions.Conflict("%s is a connection pooler: it is always in its database's networks", name)
		}
		return s, nil
	}
	return nil, actions.NotFound("no service %s/%s on this server", project, name)
}

func (d *draft) join(id int64, s *netService) error {
	n, ok := d.network(id)
	if !ok {
		return actions.NotFound("no such network")
	}
	switch {
	case n.Project != 0 && n.Project != s.Project:
		return actions.Conflict("the network %s belongs to another project", n.Name)
	case n.Project == 0 && s.Preview:
		return actions.Conflict("%s is a preview: a preview is never in a shared network", s.ProjectName)
	case n.Project == 0 && !policy.ValidSharedAlias(policy.SharedAlias(s.Name, s.ProjectName)):
		return actions.Conflict("%s/%s would be called %s, which is a cloud metadata name: it cannot join a shared network", s.ProjectName, s.Name, policy.SharedAlias(s.Name, s.ProjectName))
	}
	if !slices.Contains(d.members[s.ID], id) {
		d.members[s.ID] = append(d.members[s.ID], id)
		if len(d.members[s.ID]) > maxServiceNets {
			return actions.Conflict("a service is in at most %d networks", maxServiceNets)
		}
	}
	return nil
}

func (d *draft) leave(id, service int64) {
	d.members[service] = slices.DeleteFunc(d.members[service], func(n int64) bool { return n == id })
}

func (d *draft) remove(id int64) {
	d.removed = append(d.removed, id)
	for s := range d.members {
		d.leave(id, s)
	}
}

func (d *draft) internet(s *netService, on bool) error {
	if !on && !s.NoInternet {
		if ways := publicWays(s); len(ways) > 0 {
			return actions.Conflict("%s cannot be without internet while it is reachable from outside (%s): remove that first", s.Name, strings.Join(ways, ", "))
		}
	}
	d.offline[s.ID] = !on
	return nil
}

// ids of a service's networks: a pooler has its database's.
func (d *draft) of(s *netService, members map[int64][]int64) []int64 {
	if s.Database != 0 {
		return members[s.Database]
	}
	return members[s.ID]
}

// reaches is the reach rule (plan 0053 D5), the same as the page's: two containers reach
// each other only if they share the project network, an own or a shared network. isOwn says
// whether a network id is a project's own.
func reaches(projectA, projectB int64, netsA, netsB []int64, isOwn func(int64) bool) bool {
	onDefault := func(nets []int64) bool { return !slices.ContainsFunc(nets, isOwn) }
	if projectA == projectB && onDefault(netsA) && onDefault(netsB) {
		return true
	}
	return slices.ContainsFunc(netsA, func(n int64) bool { return slices.Contains(netsB, n) })
}

// changes is what a draft does, in words: who starts or stops reaching whom, the way to
// the internet, and what is left, joined or removed. The page shows it and sends it back.
func (d *draft) changes() []string {
	before := map[int64][]int64{}
	for id, s := range d.m.services {
		for _, n := range slices.Concat(s.Own, s.Shared) {
			before[id] = append(before[id], n.ID)
		}
	}
	isOwn := func(id int64) bool {
		if id < 0 {
			return d.created[-1-id].Project != 0
		}
		n, ok := d.m.network(id)
		return ok && n.Project != 0
	}
	name := func(s *netService) string { return s.ProjectName + "/" + s.Name }
	var out []string
	ids := d.m.ids()
	for i, x := range ids {
		a := d.m.services[x]
		if a.Static {
			continue
		}
		if was, is := !a.NoInternet, !d.offline[x]; was != is {
			if is {
				out = append(out, name(a)+" will reach the internet")
			} else {
				out = append(out, name(a)+" will not reach the internet")
			}
		}
		for _, y := range ids[i+1:] {
			b := d.m.services[y]
			if b.Static {
				continue
			}
			was := reaches(a.Project, b.Project, before[cmpID(a.Database, x)], before[cmpID(b.Database, y)], isOwn)
			is := reaches(a.Project, b.Project, d.of(a, d.members), d.of(b, d.members), isOwn)
			switch {
			case is && !was:
				out = append(out, name(a)+" and "+name(b)+" will reach each other")
			case was && !is:
				out = append(out, name(a)+" and "+name(b)+" can no longer reach each other")
			}
		}
		if a.Database != 0 {
			continue
		}
		for _, n := range before[x] {
			if row, _ := d.m.network(n); !slices.Contains(d.members[x], n) {
				out = append(out, name(a)+" leaves "+row.Name)
			}
		}
		for _, n := range d.members[x] {
			if row, ok := d.network(n); ok && row.Project == 0 && !slices.Contains(before[x], n) {
				out = append(out, name(a)+" joins the shared network "+row.Name)
			}
		}
	}
	for _, id := range d.removed {
		if row, ok := d.m.network(id); ok {
			out = append(out, "the network "+row.Name+" is removed")
		}
	}
	// A network that is made is named with who goes in it, when anything else changes.
	for _, row := range d.created {
		if len(out) == 0 {
			break
		}
		members := []string{}
		for _, x := range ids {
			if slices.Contains(d.members[x], row.ID) {
				members = append(members, name(d.m.services[x]))
			}
		}
		if len(members) > 0 {
			out = append(out, "the network "+row.Name+" is made with "+strings.Join(members, ", "))
		}
	}
	slices.Sort(out)
	return out
}

func cmpID(database, self int64) int64 {
	if database != 0 {
		return database
	}
	return self
}

// parts reports whether a line of changes takes reach away.
func parts(line string) bool {
	return strings.HasSuffix(line, " can no longer reach each other") || strings.HasSuffix(line, " will not reach the internet")
}

// commit checks a draft against its confirmation and the server, writes it and applies it.
// The caller holds a.save.
func (a *netActions) commit(ctx context.Context, h NetHost, server string, d *draft, confirm []string) (NetworksChangeOut, error) {
	out := NetworksChangeOut{Pending: []NetPending{}}
	lines := d.changes()
	if h.Unsupported != "" && (len(lines) > 0 || len(d.created) > 0) {
		return out, actions.Conflict("%s", h.Unsupported)
	}
	// Asked once, before anything is saved: does Docker filter, and is there room.
	parting := slices.ContainsFunc(lines, parts)
	offline := false
	for id, s := range d.m.services {
		offline = offline || d.offline[id] && !s.NoInternet
	}
	var seen agentops.NetworkSweepResult
	if parting || offline || len(d.created) > 0 {
		args := agentops.NetworkSweepArgs{Look: true, Room: offline || len(d.created) > 0}
		if args.Room {
			var err error
			if args.Avoid, err = recordedRanges(ctx, a.Nets.cfg.DB, server); err != nil {
				return out, a.fail(err, "pool")
			}
		}
		rctx, cancel := bounded(ctx)
		var err error
		seen, err = h.Ops.NetworkSweep(rctx, args)
		cancel()
		if err != nil {
			return out, &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the server did not answer; nothing was changed"}
		}
	}
	// Nothing new is promised to be apart where Docker does not filter.
	if parting && seen.Filtering.FilterOff != "" {
		return out, actions.Conflict("networks do not separate anything on this server: %s. Nothing was changed", agent.CleanText(seen.Filtering.FilterOff, 200))
	}
	// Every change applies what is pending on the server, which is said when it is another
	// project's, or any project's for a change of the server's.
	for _, id := range d.m.ids() {
		if s := d.m.services[id]; s.pending() && !s.Static && s.Project != d.fromProject {
			lines = append(lines, s.ProjectName+"/"+s.Name+": its saved networks are not applied yet, and this applies them too")
		}
	}
	// Only now is it confirmed: nobody is asked to agree to what will be refused.
	if len(lines) > 0 && !slices.Equal(lines, confirm) {
		return out, &actions.UserError{Kind: actions.ErrConflict, Code: codeConfirmReach, Msg: "confirm what this changes", Names: lines}
	}
	if offline && !seen.OffRoom {
		return out, actions.Conflict("there is no free address range for the network without internet: nothing was changed")
	}
	// A network that has no room in the address pool is refused before anything is saved (D3).
	if len(d.created) > 0 {
		need := len(d.created)
		for _, n := range d.m.networks {
			if n.Subnet == "" && !slices.Contains(d.removed, n.ID) {
				need++
			}
		}
		switch {
		case h.Remote:
			if room := max(0, seen.Room-netReserve); need > room {
				return out, actions.Conflict("that server has address ranges for %d more networks, and this needs %d: nothing was changed", room, need)
			}
		case h.Projects != nil:
			rctx, cancel := bounded(ctx)
			room, err := h.Projects.ownRoom(rctx)
			cancel()
			if err != nil {
				return out, a.fail(err, "pool")
			}
			if need > room {
				return out, actions.Conflict("the address pool %s has room for %d more networks, and this needs %d: nothing was changed. A larger --project-pool makes room", h.Projects.cfg.Pool, room, need)
			}
		}
	}
	// Every refusal comes before the change is stored.
	if err := a.refuse(ctx, h, d); err != nil {
		return out, err
	}
	now := a.Now().UTC().Format(time.RFC3339)
	db := a.Nets.cfg.DB
	changed := map[int64]bool{}
	err := db.WriteTx(ctx, func(tx *sql.Tx) error {
		real := map[int64]int64{}
		for _, n := range d.created {
			res, err := tx.ExecContext(ctx, `INSERT INTO networks(server_name, project_id, name, created_at) VALUES (nullif(?, ''), nullif(?, 0), ?, ?)`, server, n.Project, n.Name, now)
			if err != nil {
				return err
			}
			if real[n.ID], err = res.LastInsertId(); err != nil {
				return err
			}
		}
		for _, id := range d.m.ids() {
			s := d.m.services[id]
			if s.Database != 0 {
				continue
			}
			var before []int64
			for _, n := range slices.Concat(s.Own, s.Shared) {
				before = append(before, n.ID)
			}
			for _, n := range before {
				if !slices.Contains(d.members[id], n) {
					changed[id] = true
					if _, err := tx.ExecContext(ctx, `DELETE FROM network_members WHERE network_id = ? AND service_id = ?`, n, id); err != nil {
						return err
					}
				}
			}
			for _, n := range d.members[id] {
				if !slices.Contains(before, n) {
					changed[id] = true
					if _, err := tx.ExecContext(ctx, `INSERT INTO network_members(network_id, service_id) VALUES (?, ?)`, cmpID(real[n], n), id); err != nil {
						return err
					}
				}
			}
			if d.offline[id] != s.NoInternet {
				changed[id] = true
				if _, err := tx.ExecContext(ctx, `UPDATE services SET no_internet = ? WHERE id = ?`, d.offline[id], id); err != nil {
					return portRefusal(err)
				}
			}
		}
		for _, id := range d.removed {
			if _, err := tx.ExecContext(ctx, `DELETE FROM networks WHERE id = ?`, id); err != nil {
				return err
			}
		}
		// A pooler follows its database.
		for _, id := range d.m.ids() {
			if s := d.m.services[id]; s.Database != 0 && changed[s.Database] {
				changed[id] = true
				if _, err := tx.ExecContext(ctx, `UPDATE services SET network_rev = network_rev + 1 WHERE id = ?`, id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return out, a.fail(err, "save")
	}
	// Saved. Apply to every container, also when the person leaves the page.
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), applyAfterSave)
	defer cancel()
	var ids []int64
	for _, id := range d.m.ids() {
		s := d.m.services[id]
		if changed[id] || (s.pending() && !s.Static) {
			ids = append(ids, id)
		}
	}
	failed := a.Nets.applyOn(actx, server, h, ids)
	a.Nets.repairIfRestored(actx, server)
	for _, id := range ids {
		if err := failed[id]; err != nil {
			s := d.m.services[id]
			out.Pending = append(out.Pending, NetPending{Project: s.ProjectName, Service: s.Name, Message: agent.CleanText(err.Error(), 300)})
		}
	}
	// A removed network goes once nothing is on it; what stays is removed by a later resync.
	for _, id := range d.removed {
		if err := h.Ops.NetworkRemove(actx, policy.OwnNetworkName(h.Instance, id)); err != nil && !agentops.IsCode(err, agent.CodeNotFound) {
			a.Log.Warn("a removed network is still in Docker", "network", id, "err", agent.CleanText(err.Error(), 200))
		}
	}
	return out, nil
}

// refuse checks what only the server knows, for the services that newly join a shared
// network or lose their internet.
func (a *netActions) refuse(ctx context.Context, h NetHost, d *draft) error {
	shared, offline := map[int64]*netService{}, map[int64]*netService{}
	for id, s := range d.m.services {
		for _, n := range d.of(s, d.members) {
			if row, ok := d.network(n); ok && row.Project == 0 && !s.in(n) {
				shared[id] = s
			}
		}
		if d.offline[id] && !s.NoInternet {
			offline[id] = s
		}
	}
	if len(offline) > 0 && h.Engine != "" && !policy.InternalDNSSafe(h.Engine) {
		return actions.Conflict("%s", agentops.MsgDockerTooOld)
	}
	want := map[int64]*netService{}
	for id, s := range shared {
		want[id] = s
	}
	for id, s := range offline {
		want[id] = s
	}
	if len(want) == 0 {
		return nil
	}
	rctx, cancel := bounded(ctx)
	defer cancel()
	cs, err := containersOf(rctx, h.Ops, want)
	if err != nil {
		return &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the server did not answer; nothing was changed"}
	}
	for _, c := range cs {
		res, err := apply(rctx, h.Ops, agentops.NetworkApplyArgs{Phase: agentops.PhaseRead, Container: c.id})
		if err != nil {
			return &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the server did not answer; nothing was changed"}
		}
		if res.KeepsNetRaw && shared[c.service.ID] != nil {
			return actions.Conflict("%s/%s: %s", c.service.ProjectName, c.service.Name, agentops.MsgSharedNeedsNoRaw)
		}
		if offline[c.service.ID] != nil && res.Filtering.Engine != "" && !policy.InternalDNSSafe(res.Filtering.Engine) {
			return actions.Conflict("%s", agentops.MsgDockerTooOld)
		}
	}
	return nil
}

// edit runs one change: read, mutate the draft, commit.
func (a *netActions) edit(ctx context.Context, server string, confirm []string, change func(*draft) error) (NetworksChangeOut, error) {
	a.save.Lock()
	defer a.save.Unlock()
	h, release, err := a.host(ctx, server)
	if err != nil {
		return NetworksChangeOut{}, err
	}
	defer release()
	m, err := loadNetModel(ctx, a.Nets.cfg.DB.R, server)
	if err != nil {
		return NetworksChangeOut{}, a.fail(err, "read")
	}
	d := newDraft(m)
	if err := change(d); err != nil {
		return NetworksChangeOut{}, a.fail(err, "change")
	}
	return a.commit(ctx, h, server, d, confirm)
}

// ownNetwork is a network of the project, or a shared one of its server.
func (d *draft) visible(id, project int64) (netRow, error) {
	n, ok := d.network(id)
	if !ok || (n.Project != 0 && n.Project != project) {
		return netRow{}, actions.NotFound("no such network")
	}
	return n, nil
}

func (a *netActions) saveProject(ctx context.Context, in NetworksSaveIn) (NetworksChangeOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return NetworksChangeOut{}, a.fail(err, "save")
	}
	return a.edit(ctx, p.server, in.Confirm, func(d *draft) error {
		d.fromProject = p.id
		for _, c := range in.Create {
			id, err := d.create(c.Name, p.id)
			if err != nil {
				return err
			}
			for _, name := range c.Services {
				s, err := d.service(p.name, name)
				if err != nil {
					return err
				}
				if err := d.join(id, s); err != nil {
					return err
				}
			}
		}
		for i, c := range slices.Concat(in.Leave, in.Join) {
			if _, err := d.visible(c.Network, p.id); err != nil {
				return err
			}
			s, err := d.service(cmpOr(c.Project, p.name), c.Service)
			if err != nil {
				return err
			}
			if i < len(in.Leave) {
				d.leave(c.Network, s.ID)
			} else if err := d.join(c.Network, s); err != nil {
				return err
			}
		}
		for _, c := range in.Internet {
			s, err := d.service(p.name, c.Service)
			if err != nil {
				return err
			}
			if err := d.internet(s, c.On); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *netActions) setService(ctx context.Context, in ServiceNetworksSetIn) (NetworksChangeOut, error) {
	p, err := a.project(ctx, in.member().Project)
	if err != nil {
		return NetworksChangeOut{}, a.fail(err, "set")
	}
	return a.edit(ctx, p.server, in.Confirm, func(d *draft) error {
		d.fromProject = p.id
		s, err := d.service(p.name, in.member().Service)
		if err != nil {
			return err
		}
		for _, id := range slices.Clone(d.members[s.ID]) {
			if !slices.Contains(in.Networks, id) {
				d.leave(id, s.ID)
			}
		}
		for _, id := range in.Networks {
			if _, err := d.visible(id, p.id); err != nil {
				return err
			}
			if err := d.join(id, s); err != nil {
				return err
			}
		}
		return d.internet(s, in.Internet)
	})
}

func (a *netActions) delete(ctx context.Context, in NetworksDeleteIn) (NetworksChangeOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return NetworksChangeOut{}, a.fail(err, "delete")
	}
	return a.edit(ctx, p.server, in.Confirm, func(d *draft) error {
		d.fromProject = p.id
		n, err := d.visible(in.Network, p.id)
		if err != nil || n.Project != p.id {
			return actions.NotFound("the project has no such network")
		}
		d.remove(in.Network)
		return nil
	})
}

func (a *netActions) preset(ctx context.Context, in NetworksPresetIn) (NetworksChangeOut, error) {
	p, err := a.project(ctx, in.Project)
	if err != nil {
		return NetworksChangeOut{}, a.fail(err, "preset")
	}
	return a.edit(ctx, p.server, in.Confirm, func(d *draft) error {
		d.fromProject = p.id
		for _, n := range d.m.networks {
			if n.Project == p.id {
				d.remove(n.ID)
			}
		}
		if in.Preset == "open" {
			return nil
		}
		return a.protectDatabase(ctx, p, d)
	})
}

// beyond names a network of ServerDock's that a service's container is on and its saved
// settings do not give it: the project network beside an own one, or another own network.
func beyond(instance string, s *netService, m *netModel, on []agentops.NetworkOn) string {
	of := s
	if s.Database != 0 {
		if d := m.services[s.Database]; d != nil {
			of = d
		}
	}
	for _, o := range on {
		if len(of.Own) > 0 && o.Name == policy.ProjectNetworkName(instance, s.Project) {
			return "the project network"
		}
		if id, ok := policy.ParseOwnNetworkName(instance, o.Name); ok && !of.in(id) {
			if n, known := m.network(id); known {
				return "the network " + n.Name
			}
			return "a network that was removed"
		}
	}
	return ""
}

// presetNow is the preset the saved networks are exactly, or "": a network a person named
// "database" says nothing about what is in it.
func (a *netActions) presetNow(ctx context.Context, p netProject, m *netModel) string {
	own := map[string]int64{}
	for _, n := range m.networks {
		if n.Project == p.id {
			own[n.Name] = n.ID
		}
	}
	switch {
	case len(own) == 0:
		return "open"
	case len(own) != 2 || own["database"] == 0 || own["app"] == 0:
		return ""
	}
	d := newDraft(m)
	for _, id := range own {
		d.remove(id)
	}
	if err := a.protectDatabase(ctx, p, d); err != nil {
		return ""
	}
	for _, c := range d.created {
		for id, s := range m.services {
			if s.Project == p.id && !s.Static && s.Database == 0 && s.in(own[c.Name]) != slices.Contains(d.members[id], c.ID) {
				return ""
			}
		}
	}
	return "database"
}

// links are the project's "uses" links, from the variables.
func (a *netActions) links(ctx context.Context, p netProject) ([]ServiceLink, error) {
	if a.Box == nil {
		return nil, &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the saved variables cannot be read, so it is not known which services use the database"}
	}
	e := &envActions{EnvDeps{DB: a.Nets.cfg.DB, Box: a.Box, Log: a.Log}}
	out, err := e.links(ctx, ProjectLinksIn{Project: p.name})
	return out.Links, err
}

// protectDatabase makes two networks: database (the data and the services that use it) and
// app (every service that is not data), so that a web app keeps what it uses besides.
func (a *netActions) protectDatabase(ctx context.Context, p netProject, d *draft) error {
	links, err := a.links(ctx, p)
	if err != nil {
		return err
	}
	data, apps := []*netService{}, []*netService{}
	isData := map[string]bool{}
	for _, id := range d.m.ids() {
		s := d.m.services[id]
		switch {
		case s.Project != p.id || s.Static || s.Database != 0:
		case s.IsDatabase:
			data, isData[s.Name] = append(data, s), true
		default:
			apps = append(apps, s)
		}
	}
	users := []*netService{}
	for _, s := range apps {
		if slices.ContainsFunc(links, func(l ServiceLink) bool { return l.From == s.Name && isData[d.databaseBehind(p.id, l.To)] }) {
			users = append(users, s)
		}
	}
	switch {
	case len(data) == 0:
		return actions.Conflict("the project has no database")
	case len(users) == 0:
		return actions.Conflict("no service's variables point at the database, so there is nothing to keep connected: make a network by hand")
	}
	// In this order every time, so that the confirmation can be compared.
	for _, n := range []struct {
		name    string
		members []*netService
	}{{"database", slices.Concat(data, users)}, {"app", apps}} {
		id, err := d.create(n.name, p.id)
		if err != nil {
			return err
		}
		for _, s := range n.members {
			if err := d.join(id, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// databaseBehind is the database a link to name ends at: a pooler's is its database.
func (d *draft) databaseBehind(project int64, name string) string {
	for _, s := range d.m.services {
		if s.Project == project && s.Name == name && s.Database != 0 {
			if db := d.m.services[s.Database]; db != nil {
				return db.Name
			}
		}
	}
	return name
}

func (a *netActions) sharedCreate(ctx context.Context, in SharedCreateIn) (NetworksChangeOut, error) {
	return a.edit(ctx, in.Server, in.Confirm, func(d *draft) error {
		id, err := d.create(in.Name, 0)
		if err != nil {
			return err
		}
		for _, m := range in.Members {
			s, err := d.service(m.Project, m.Service)
			if err != nil {
				return err
			}
			if err := d.join(id, s); err != nil {
				return err
			}
		}
		return nil
	})
}

func (a *netActions) sharedDelete(ctx context.Context, in SharedDeleteIn) (NetworksChangeOut, error) {
	return a.edit(ctx, in.Server, in.Confirm, func(d *draft) error {
		if n, ok := d.network(in.Network); !ok || n.Project != 0 {
			return actions.NotFound("the server has no such shared network")
		}
		d.remove(in.Network)
		return nil
	})
}

// ---- the connection test ----

func (a *netActions) allowTest(who string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.Now()
	kept := slices.DeleteFunc(a.tests[who], func(t time.Time) bool { return now.Sub(t) >= time.Minute })
	if len(kept) >= testsPerMinute {
		a.tests[who] = kept
		return false
	}
	a.tests[who] = append(kept, now)
	return true
}

func (a *netActions) test(ctx context.Context, c actions.Call, in NetworkTestIn) (NetworkTestOut, error) {
	out := NetworkTestOut{Result: agentops.NotTested}
	p, err := a.project(ctx, in.From.Project)
	if err != nil {
		return out, a.fail(err, "test")
	}
	m, err := loadNetModel(ctx, a.Nets.cfg.DB.R, p.server)
	if err != nil {
		return out, a.fail(err, "test")
	}
	find := func(x NetMember) *netService {
		for _, s := range m.services {
			if s.ProjectName == x.Project && s.Name == x.Service {
				return s
			}
		}
		return nil
	}
	from, to := find(in.From), find(in.To)
	switch {
	case from == nil || to == nil:
		return out, actions.NotFound("both services must be on the same server")
	case from.Static || to.Static:
		out.Detail = "a static site has no container"
		return out, nil
	}
	// The name the source would use: the short one in its own project, the long one for
	// another project's service. Never a text of the caller's.
	out.Name, out.Port = to.Name, to.Port
	if from.Project != to.Project {
		out.Name = policy.SharedAlias(to.Name, to.ProjectName)
	}
	if out.Port == 0 {
		out.Detail = to.Name + " listens on no port"
		return out, nil
	}
	if !a.allowTest(c.Actor.ID()) {
		return out, &actions.UserError{Kind: actions.ErrRateLimited, Msg: fmt.Sprintf("at most %d tests a minute", testsPerMinute)}
	}
	h, release, err := a.host(ctx, p.server)
	if err != nil {
		return out, err
	}
	defer release()
	if h.Unsupported != "" {
		out.Detail = h.Unsupported
		return out, nil
	}
	rctx, cancel := bounded(ctx)
	defer cancel()
	list, err := h.Ops.ContainerList(rctx)
	if err != nil {
		return out, &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the server did not answer"}
	}
	running := func(service int64) string {
		for _, ct := range list.Containers {
			if ct.Labels.Service != strconv.FormatInt(service, 10) || ct.State != "running" || ct.Unowned {
				continue
			}
			if st, err := h.Ops.ContainerInspect(rctx, ct.ID); err == nil && st.Labels[agentops.LabelProcess] == "" {
				return ct.ID
			}
		}
		return ""
	}
	source := running(from.ID)
	switch {
	case source == "":
		out.Detail = from.Name + " is not running"
		return out, nil
	case running(to.ID) == "":
		out.Detail = to.Name + " is not running"
		return out, nil
	}
	res, err := h.Ops.NetProbe(rctx, agentops.ProbeArgs{Source: source, Target: out.Name, Port: out.Port})
	if err != nil {
		return out, &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the test could not run: " + agent.CleanText(err.Error(), 200)}
	}
	out.Result, out.Millis, out.Detail = res.Result, res.Millis, res.Detail
	if id, ok := policy.ParseOwnNetworkName(h.Instance, res.Network); ok {
		if n, ok := m.network(id); ok {
			out.Through = n.Name
		}
	}
	return out, nil
}

// ---- the Docker page ----

func (a *netActions) docker(ctx context.Context, in DockerNetworksIn) (DockerNetworksOut, error) {
	out := DockerNetworksOut{Networks: []DockerNetworkView{}, Services: []NetMember{}}
	h, err := a.Nets.cfg.Host(ctx, in.Server)
	if err != nil {
		return out, &actions.UserError{Kind: actions.ErrUnavailable, Msg: "the server did not answer"}
	}
	if h.Release != nil {
		defer h.Release()
	}
	out.Unsupported = h.Unsupported
	if h.Unsupported == "" {
		keep := []int64{}
		rctx, cancel := bounded(ctx)
		res, err := h.Ops.NetworkSweep(rctx, agentops.NetworkSweepArgs{Keep: keep, Look: true})
		cancel()
		if err != nil {
			out.Doubt = "The server's networks could not be read."
		} else {
			out.Doubt = filterDoubt(res.Filtering)
		}
	}
	m, err := loadNetModel(ctx, a.Nets.cfg.DB.R, in.Server)
	if err != nil {
		return out, a.fail(err, "docker")
	}
	all := []NetMember{}
	for _, id := range m.ids() {
		s := m.services[id]
		if !s.Static && !s.Preview && s.Database == 0 {
			out.Services = append(out.Services, NetMember{s.ProjectName, s.Name})
		}
		if !s.Static && !s.NoInternet {
			all = append(all, NetMember{s.ProjectName, s.Name})
		}
	}
	app := policy.AppNetworkName(h.Instance)
	offline := []NetMember{}
	for _, id := range m.ids() {
		if s := m.services[id]; s.NoInternet {
			offline = append(offline, NetMember{s.ProjectName, s.Name})
		}
	}
	out.Networks = append(out.Networks, DockerNetworkView{DockerName: app, Kind: "web", Members: all},
		DockerNetworkView{DockerName: policy.OffNetworkName(h.Instance), Kind: "web_off", Members: offline})
	rows, err := a.Nets.cfg.DB.R.QueryContext(ctx, `SELECT id, name, ifnull(subnet, '') FROM projects WHERE ifnull(server_name, '') = ? COLLATE NOCASE ORDER BY name`, in.Server)
	if err != nil {
		return out, a.fail(err, "docker")
	}
	defer rows.Close()
	names := map[int64]string{}
	for rows.Next() {
		var id int64
		v := DockerNetworkView{Kind: "project", Members: []NetMember{}}
		if err := rows.Scan(&id, &v.Project, &v.Subnet); err != nil {
			return out, a.fail(err, "docker")
		}
		names[id] = v.Project
		v.DockerName = policy.ProjectNetworkName(h.Instance, id)
		for _, sid := range m.ids() {
			if s := m.services[sid]; s.Project == id && !s.Static && len(s.Own) == 0 {
				v.Members = append(v.Members, NetMember{s.ProjectName, s.Name})
			}
		}
		out.Networks = append(out.Networks, v)
	}
	if err := rows.Err(); err != nil {
		return out, a.fail(err, "docker")
	}
	for _, n := range m.networks {
		v := DockerNetworkView{DockerName: policy.OwnNetworkName(h.Instance, n.ID), Kind: "own", ID: n.ID, Name: n.Name, Subnet: n.Subnet, Project: names[n.Project], Members: []NetMember{}}
		if n.Project == 0 {
			v.Kind = "shared"
		}
		for _, sid := range m.ids() {
			if s := m.services[sid]; s.in(n.ID) {
				v.Members = append(v.Members, NetMember{s.ProjectName, s.Name})
			}
		}
		out.Networks = append(out.Networks, v)
	}
	waiting := map[NetMember]bool{}
	for _, id := range m.ids() {
		if s := m.services[id]; s.pending() {
			waiting[NetMember{s.ProjectName, s.Name}] = true
		}
	}
	for i := range out.Networks {
		for _, mem := range out.Networks[i].Members {
			if waiting[mem] {
				out.Networks[i].Pending = append(out.Networks[i].Pending, mem.Project+"/"+mem.Service)
			}
		}
	}
	return out, nil
}
