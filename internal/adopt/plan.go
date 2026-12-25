package adopt

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/audit"
	"github.com/Docker-Hunterpedia/serverdock/internal/compose"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Ops is what the adoption asks of this server's agent: *agentops.Client.
type Ops interface {
	AdoptStart(ctx context.Context, ref agentops.AdoptRef) error
	VolumeRemove(ctx context.Context, name string, service int64) error
	Inventory(ctx context.Context) (agentops.InventoryResult, error)
	AdoptRead(ctx context.Context, refs []agentops.AdoptRef) (agentops.AdoptReadResult, error)
	// AdoptReadValues is asked by adopt.plan and adopt.start only.
	AdoptReadValues(ctx context.Context, refs []agentops.AdoptRef) (agentops.AdoptReadResult, error)
	VolumeCreateNew(ctx context.Context, name string, service int64) error
	AdoptPolicy(ctx context.Context, a agentops.AdoptPolicyArgs) error
	AdoptStop(ctx context.Context, a agentops.AdoptStopArgs) (agentops.AdoptState, error)
	AdoptCopy(ctx context.Context, a agentops.AdoptCopyArgs) (agentops.AdoptCopyResult, error)
	AdoptFile(ctx context.Context, a agentops.AdoptFileArgs) ([]byte, error)
	VolumeSizes(ctx context.Context) (agentops.VolumeSizesResult, error)
	ImageInspect(ctx context.Context, refOrID string, byID bool) (agentops.ImageInfo, error)
	ImageDistribution(ctx context.Context, ref, auth string) (string, error)
}

// Deps is what the adoption actions need.
type Deps struct {
	// Log gets the one line at a stop of ServerDock during an adoption; nil: nothing.
	Log    *slog.Logger
	DB     *store.Store
	Ops    Ops
	Policy policy.Options
	// Auth is the registry credential for ref, after the registry's addresses were checked
	// (deploy.RegistryResolver.ForPull).
	Auth func(ctx context.Context, ref string) (auth string, allowPrivate bool, err error)
	// Free is the free space on Docker's data directory.
	Free func(ctx context.Context) (uint64, error)

	// What adopt.start and its job need besides. Box seals the values, Jobs queues the job,
	// Notify wakes the scheduler, Refresh judges the job's actor again. Instance is this
	// install's id, Data its DATA folder.
	Box     *secretbox.Box
	Jobs    *jobs.Store
	Notify  func()
	Refresh ActorRefresher
	// Host is the server's totals, which a memory or CPU limit is held against.
	Host interface {
		Facts(ctx context.Context) (dockerapi.HostFacts, error)
	}
	// Audit takes a row for every change of a container that an adoption makes.
	Audit audit.Appender
	// Resolve ends the alert of an adoption that is over (jobs.AdoptionAlertKey).
	Resolve func(key string)
	// Flagged closes the running jobs a go_back cancelled (the scheduler's).
	Flagged  func()
	Instance string
	Data     string
}

// The longest outage a person may allow, in minutes.
const (
	DefaultLimitMin = 30
	MaxLimitMin     = 360
	maxLeave        = dockerapi.InvMaxContainers
	// registryBound is all the time one plan spends asking registries.
	registryBound = 90 * time.Second
	// digestFormat changes when what a container becomes changes, so that an older plan is
	// not taken for the same.
	digestFormat = 2
)

// ServiceName is the name a person gives a service.
type ServiceName struct {
	Container string `json:"container" doc:"the container's id"`
	Name      string `json:"name"`
}

// PlanIn is the input of adopt.plan. It holds ids and names only.
type PlanIn struct {
	Containers []string      `json:"containers" doc:"container ids from docker.inventory; the rest of their Compose project comes along"`
	Leave      []string      `json:"leave,omitempty" doc:"ids of containers to leave alone"`
	Project    string        `json:"project,omitempty" doc:"the name of the new project; default: the Compose project's or the container's"`
	Names      []ServiceName `json:"names,omitempty" doc:"a name for a service, where the container's own is not wanted or not valid"`
	LimitMin   int           `json:"limit_min,omitempty" doc:"the longest the app may be down, 1 to 360 minutes; default 30"`
}

// Validate implements actions.Validator.
func (in PlanIn) Validate() error {
	if len(in.Containers) < 1 || len(in.Containers) > agentops.AdoptMaxRead {
		return fmt.Errorf("containers: 1 to %d", agentops.AdoptMaxRead)
	}
	if len(in.Leave) > maxLeave || len(in.Names) > agentops.AdoptMaxRead {
		return errors.New("leave, names: too many")
	}
	ids := append(slices.Clone(in.Containers), in.Leave...)
	for _, n := range in.Names {
		ids = append(ids, n.Container)
		if err := policy.ValidateName(n.Name); err != nil {
			return fmt.Errorf("names: %w", err)
		}
	}
	for _, id := range ids {
		if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" {
			return errors.New("a container is named by its full id")
		}
	}
	if in.Project != "" {
		if err := policy.ValidateName(in.Project); err != nil {
			return fmt.Errorf("project: %w", err)
		}
	}
	if in.LimitMin < 0 || in.LimitMin > MaxLimitMin {
		return fmt.Errorf("limit_min: 1 to %d", MaxLimitMin)
	}
	return nil
}

// Finding is a setting and what is said about it. It never holds a variable's value.
type Finding struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// Variable states of a plan.
const (
	VarSecret    = "secret"     // stored as a secret
	VarFromImage = "from_image" // the image sets the same: left out
	VarShort     = "short"      // too short for a secret: the person chooses plain text or leaving it out
)

// PlanVariable is one variable, by name.
type PlanVariable struct {
	Name  string `json:"name"`
	State string `json:"state" enum:"secret,from_image,short"`
}

// PlanPort is one published port. None is public unless the person says so.
type PlanPort struct {
	ContainerPort int    `json:"container_port"`
	Protocol      string `json:"protocol"`
	HostIP        string `json:"host_ip,omitempty"`
	HostPort      int    `json:"host_port,omitempty"`
	// WebAddress: it may become the app's web address. PortsCard: a person may open it there.
	WebAddress bool   `json:"web_address"`
	PortsCard  bool   `json:"ports_card"`
	Warning    string `json:"warning,omitempty"`
}

// PlanMount is one mount: a volume or folder that is copied, or a file.
type PlanMount struct {
	Target    string `json:"target"`
	Kind      string `json:"kind" enum:"volume,folder,file"`
	Source    string `json:"source" doc:"the volume's name or the host path, links followed"`
	NewVolume string `json:"new_volume,omitempty"`
	ReadOnly  bool   `json:"read_only,omitempty"`
	Bytes     *int64 `json:"bytes,omitempty" doc:"absent: not known"`
}

// PlanDrop is something the person ticks: what the new container will not have, or what
// else reads its data. Each is confirmed by itself, named by key and target.
type PlanDrop struct {
	Key    string   `json:"key"`
	Target string   `json:"target,omitempty"`
	Names  []string `json:"names,omitempty"`
	Text   string   `json:"text"`
}

// commandReadable is said at every command: it is stored as written, not sealed.
const commandReadable = "ServerDock keeps a command readable, as for every app: everybody who can read this app sees it, AI clients included. If one of these arguments is a password, move it into a variable."

// PlanCommand is a command of the container that is not the image's. The person says for
// each that it holds no secret, or which argument moves to a variable. Every value of a
// variable is already replaced by its name.
type PlanCommand struct {
	Field string   `json:"field" enum:"entrypoint,command,healthcheck"`
	Args  []string `json:"args" sd:"secret"`
	Shell bool     `json:"shell,omitempty" doc:"args is one shell line"`
	// Hidden are the parts that are not shown and that no variable stands for. Each is moved
	// to a variable.
	Hidden []PlanHidden `json:"hidden,omitempty"`
}

// PlanHidden is one hidden part of a command.
type PlanHidden struct {
	Arg  int    `json:"arg"`  // from 0
	Part int    `json:"part"` // from 0, within the argument
	Name string `json:"name,omitempty"`
}

// PlanService is one container and the service it becomes.
type PlanService struct {
	ContainerID string `json:"container_id"`
	Container   string `json:"container"`
	Name        string `json:"name,omitempty"`
	// NameNeeded: the container's name is not a service name here.
	NameNeeded bool   `json:"name_needed,omitempty"`
	Adopted    bool   `json:"adopted" doc:"false: refused, for the reasons given"`
	Running    bool   `json:"running"`
	Image      string `json:"image,omitempty"`
	Pinned     string `json:"pinned_image,omitempty"`

	Commands   []PlanCommand  `json:"commands,omitempty"`
	User       string         `json:"user,omitempty"`
	WorkingDir string         `json:"working_dir,omitempty"`
	MemoryMB   int            `json:"memory_mb,omitempty"`
	CPUsMilli  int            `json:"cpus_milli,omitempty"`
	Variables  []PlanVariable `json:"variables,omitempty"`
	Ports      []PlanPort     `json:"ports,omitempty"`
	Mounts     []PlanMount    `json:"mounts,omitempty"`

	Refused []Finding  `json:"refused,omitempty"`
	Confirm []PlanDrop `json:"confirm,omitempty"`
	Notes   []Finding  `json:"notes,omitempty"`
	// ChangedFiles counts what changed inside the container outside its mounts, which is not
	// copied; -1: not read.
	ChangedFiles     int  `json:"changed_files"`
	ChangedFilesMore bool `json:"changed_files_more,omitempty"`
}

// LeftAlone is a container that is not touched.
type LeftAlone struct {
	Container string `json:"container"`
	Reason    string `json:"reason"`
}

// Downtime is how long the app would be down.
type Downtime struct {
	LimitMin    int    `json:"limit_min"`
	CopyBytes   int64  `json:"copy_bytes" doc:"the data whose size is known"`
	SizeUnknown bool   `json:"size_unknown,omitempty" doc:"there is more data, of unknown size"`
	Text        string `json:"text"`
}

// PlanOut is the output of adopt.plan.
type PlanOut struct {
	Project string `json:"project"`
	Source  string `json:"source" doc:"the Compose project's or the container's name"`
	// Ready: nothing is refused. What the person still has to answer is in each service.
	Ready    bool          `json:"ready"`
	Digest   string        `json:"digest"`
	Services []PlanService `json:"services"`
	Refused  []Finding     `json:"refused,omitempty"`
	Left     []LeftAlone   `json:"left_alone,omitempty"`
	// Unreachable says who will not reach whom any more.
	Unreachable []string `json:"unreachable,omitempty"`
	// Warnings is what stands beside the adoption and could get in its way.
	Warnings   []string `json:"warnings,omitempty"`
	NotCarried []string `json:"not_carried"`
	Downtime   Downtime `json:"downtime"`
	// ByHand brings the old containers back without ServerDock, in this order.
	ByHand []string `json:"by_hand"`
}

// unreached is said with the outage and with what is not carried: an adopted app has no
// published port, public port or domain until a person adds one.
const unreached = "Published ports are not carried over: nobody outside reaches the new app until you add a domain or a public port."

var notCarried = []string{
	unreached,
	"The old containers, volumes, folders, images and networks stay as they are. Nothing is deleted.",
	"Files changed inside a container, outside its volumes and folders, are not copied.",
	"Access control lists, extended attributes and sockets in volumes and folders are not copied.",
	"Programs on this server that write into the old folders, such as cron jobs or rsync and deploy scripts, keep writing there, and the new app never sees it.",
	"Sparse files are copied at their full size, so a copy can need more space than the sizes shown here.",
}

// Register adds the adoption actions that change nothing: adopt.plan and adopt.list.
func Register(r *actions.Registry, d Deps) {
	registerList(r, d)
	actions.Register(r, actions.Def[PlanIn, PlanOut]{
		Name: "adopt.plan", Summary: "What adopting containers that already run on this server would do: what each would become, what is refused and why, what would be left out, sizes and the outage. Variables by name only. Nothing is changed. A signed-in admin only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true, AuditRead: true,
		Target: func(in PlanIn) string {
			if in.Project != "" {
				return in.Project
			}
			if len(in.Containers) > 0 {
				return in.Containers[0][:min(12, len(in.Containers[0]))]
			}
			return ""
		},
		Execute: func(ctx context.Context, _ actions.Call, in PlanIn) (PlanOut, error) {
			return plan(ctx, d, in)
		},
	})
}

// selection is the chosen containers with the rest of their Compose projects, and what is
// left alone.
type selection struct {
	refs   []agentops.AdoptRef
	copies map[string]bool // ids of a Compose service that runs more than once
	left   []LeftAlone
	leftID []string
	names  map[string]string // of the chosen, as the list has them
}

func choose(inv agentops.InventoryResult, in PlanIn) (selection, error) {
	var sel selection
	list := inv.Containers
	if list.Failed || list.Truncated {
		return sel, actions.Unavailable("%s", "the containers of this server cannot be listed completely, so nothing can be judged")
	}
	byID := map[string]dockerapi.InvContainer{}
	for _, c := range list.Items {
		byID[c.ID] = c
	}
	for _, id := range append(slices.Clone(in.Containers), in.Leave...) {
		if _, ok := byID[id]; !ok {
			return sel, actions.NotFound("no container %s: read the list again", id[:12])
		}
	}
	projects := map[string]bool{}
	for _, id := range in.Containers {
		if p := byID[id].Compose.Project; p != "" {
			projects[p] = true
		}
	}
	sel.copies, sel.names = map[string]bool{}, map[string]string{}
	var picked []dockerapi.InvContainer
	for _, c := range list.Items {
		asked := slices.Contains(in.Containers, c.ID)
		if !asked && !projects[c.Compose.Project] {
			continue
		}
		why := ""
		switch {
		case slices.Contains(in.Leave, c.ID):
			why = "you chose to leave it alone"
		case c.Compose.OneOff && !asked:
			why = "a one-off run of Compose"
		case !asked && (c.State == "exited" || c.State == "created"):
			why = "it is stopped"
		}
		if why != "" {
			sel.left = append(sel.left, LeftAlone{agent.CleanText(c.Name, 128), why})
			sel.leftID = append(sel.leftID, c.ID)
			continue
		}
		picked = append(picked, c)
		sel.names[c.ID] = agent.CleanText(c.Name, 128)
	}
	// Copies of one service among those that would be adopted: a leftover does not count.
	replicas := map[[2]string]int{}
	for _, c := range picked {
		if c.Compose.Project != "" && !c.Compose.OneOff {
			replicas[[2]string{c.Compose.Project, c.Compose.Service}]++
		}
	}
	for _, c := range picked {
		sel.copies[c.ID] = replicas[[2]string{c.Compose.Project, c.Compose.Service}] > 1
	}
	if len(picked) == 0 {
		return sel, actions.InvalidInput("containers: every chosen container is left alone")
	}
	if len(picked) > agentops.AdoptMaxRead {
		return sel, actions.InvalidInput("containers: at most %d at once, the rest of their Compose projects included: leave some alone", agentops.AdoptMaxRead)
	}
	slices.SortFunc(picked, func(a, b dockerapi.InvContainer) int { return strings.Compare(a.Name, b.Name) })
	for _, c := range picked {
		sel.refs = append(sel.refs, agentops.AdoptRef{ID: c.ID, Created: c.Created})
	}
	slices.SortFunc(sel.left, func(a, b LeftAlone) int { return strings.Compare(a.Container, b.Container) })
	return sel, nil
}

// nameOf is a Docker or Compose name as a ServerDock name, "" when it cannot be one.
func nameOf(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "_", "-")
	if policy.ValidateName(s) != nil {
		return ""
	}
	return s
}

// members gives every container its service's name.
func members(read []agentops.AdoptContainer, in PlanIn) []member {
	asked := map[string]string{}
	for _, n := range in.Names {
		asked[n.Container] = n.Name
	}
	out := make([]member, len(read))
	used := map[string]bool{}
	for i, c := range read {
		out[i].c = c
		own := c.ComposeService
		if own == "" {
			own = c.Name
		}
		name := asked[c.ID]
		if name == "" && policy.ValidateName(own) == nil {
			name = own // others reach it by this name, so it is not changed quietly
		}
		if name != "" && !used[name] {
			out[i].name, out[i].named = name, true
			used[name] = true
		}
	}
	for i := range out {
		if !out[i].named {
			for n := i + 1; ; n++ {
				if name := "unnamed-" + strconv.Itoa(n); !used[name] {
					out[i].name, used[name] = name, true
					break
				}
			}
		}
	}
	return out
}

// judgeImage holds the image to the rules a deploy holds it to, as far as this server can
// tell. pinned is the digest a later deploy would pull.
func judgeImage(ctx context.Context, d Deps, c agentops.AdoptContainer) (pinned string, database bool, refused string) {
	info, err := d.Ops.ImageInspect(ctx, c.ImageID, true)
	if err != nil {
		return "", false, "its image cannot be read"
	}
	database = len(info.Engines) > 0
	if _, err := policy.CheckImage(policy.ImageFacts{LabelKeys: info.ReservedLabelKeys}); err != nil {
		return "", database, err.Error()
	}
	want, _, _ := strings.Cut(c.Image, "@")
	for _, rd := range info.RepoDigests {
		if pinned == "" || policy.SameRepository(rd, want) {
			pinned = rd
		}
		if policy.SameRepository(rd, want) {
			break
		}
	}
	if pinned == "" {
		return "", database, "Built on this server. Deploy it from Git or with `serverdock up`"
	}
	if _, err := policy.ValidateImageRef(pinned, d.Policy); err != nil {
		return "", database, "the image's registry is refused: " + err.Error()
	}
	return pinned, database, ""
}

// askRegistry asks the image's registry for the very content that runs. Docker's containerd
// store gives an image that was built here a digest too, so the digest alone does not say that
// it can be pulled. It is asked only for a container that nothing else refuses: the image's
// name is its author's, and the question carries a saved login.
func askRegistry(ctx context.Context, d Deps, pinned string) string {
	auth, _, err := d.Auth(ctx, pinned)
	if err != nil {
		return "the image's registry is refused: " + agent.CleanText(err.Error(), 300)
	}
	if _, err := d.Ops.ImageDistribution(ctx, pinned, auth); err != nil {
		return "Its registry did not give this image. It was built here (deploy it from Git or with `serverdock up`), needs a saved login, or the registry cannot be reached now"
	}
	return ""
}

// held are the containers of the list that an adoption still holds.
func held(ctx context.Context, d Deps, refs []agentops.AdoptRef) (map[string]bool, error) {
	out := map[string]bool{}
	for _, r := range refs {
		var n int
		if err := d.DB.R.QueryRowContext(ctx, `SELECT count(*) FROM adoption_containers c JOIN adoptions a ON a.id = c.adoption_id
			WHERE c.container_id = ? AND a.state NOT IN ('returned', 'closed')`, r.ID).Scan(&n); err != nil {
			return nil, err
		}
		out[r.ID] = n > 0
	}
	return out, nil
}

// judgeProject is what stands against the new project itself.
func judgeProject(ctx context.Context, d Deps, project string, adding int) ([]Finding, error) {
	var out []Finding
	if policy.ValidateName(project) != nil {
		return []Finding{{"project", "give the new project a name"}}, nil
	}
	var exists, open, services int
	if err := d.DB.R.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM projects WHERE name = ?),
		(SELECT count(*) FROM adoptions WHERE project_name = ? AND state NOT IN ('returned', 'closed')),
		(SELECT count(*) FROM services)`, project, project).Scan(&exists, &open, &services); err != nil {
		return nil, err
	}
	if exists+open > 0 {
		out = append(out, Finding{"project", "there is a project of this name already"})
	}
	if services+adding > policy.MaxServices {
		out = append(out, Finding{"services", fmt.Sprintf("an install has at most %d services", policy.MaxServices)})
	}
	return out, nil
}

var dropTexts = map[string]string{
	"cap_drop":         "The new container will not have this protection: capabilities the old one gave up",
	"read_only":        "The new container will not have this protection: a read-only file system",
	"security_profile": "The new container will not have this protection: its own security profiles",
	"hostname":         "The new container will not have the old host name",
	"log_options":      "The new container will not have these log settings",
	"labels":           "The new container will not have these labels",
	"host_time":        "The app will not get this server's clock setting: scheduled work inside it will run at another hour",
}

const (
	readByText    = "These read this folder and will only see the old data. If one of them makes your backups, change it"
	uncheckedText = "It cannot be checked whether these use this data: a folder of theirs cannot be resolved"
)

func planPorts(c agentops.AdoptContainer, database bool) []PlanPort {
	var out []PlanPort
	for _, p := range c.Ports {
		pp := PlanPort{ContainerPort: p.Container, Protocol: p.Protocol, HostIP: p.HostIP, HostPort: p.Host,
			WebAddress: p.Protocol == "tcp", PortsCard: !database}
		if strings.HasPrefix(p.HostIP, "127.") || p.HostIP == "::1" {
			pp.Warning = "Only this server could reach it"
		}
		if !slices.Contains(out, pp) {
			out = append(out, pp)
		}
	}
	return out
}

func plan(ctx context.Context, d Deps, in PlanIn) (PlanOut, error) {
	if in.LimitMin == 0 {
		in.LimitMin = DefaultLimitMin
	}
	inv, err := d.Ops.Inventory(ctx)
	if err != nil {
		return PlanOut{}, actions.Unavailable("%s", "Docker cannot be read")
	}
	sel, err := choose(inv, in)
	if err != nil {
		return PlanOut{}, err
	}
	// With the values and the single files: what D4 will deploy is built and checked here. They
	// stay in this function; the answer is made of the masked fields only.
	read, err := d.Ops.AdoptReadValues(ctx, sel.refs)
	if err != nil {
		var oe *agent.OpError
		if errors.As(err, &oe) {
			return PlanOut{}, actions.Unavailable("%s", oe.Msg)
		}
		return PlanOut{}, actions.Unavailable("%s", "Docker cannot be read")
	}
	inAdoption, err := held(ctx, d, sel.refs)
	if err != nil {
		return PlanOut{}, err
	}
	// A container that could not be judged has no image: it keeps the name the list gave it and
	// stays out of the stack, so nothing is said about settings nobody read.
	for i := range read.Containers {
		if c := &read.Containers[i]; c.ImageID == "" {
			c.Name = sel.names[c.ID]
		}
	}
	ms := members(read.Containers, in)
	out := PlanOut{Project: in.Project, Services: []PlanService{}, Left: sel.left, NotCarried: notCarried, ByHand: []string{}}
	if len(read.SocketBy) > 0 {
		out.Warnings = []string{fmt.Sprintf("%s can control Docker: it could start or replace the old containers while their data is copied. Stop it until the adoption is done.", strings.Join(read.SocketBy, ", "))}
	}
	for _, m := range ms {
		if out.Source == "" {
			out.Source = m.c.ComposeProject
		}
	}
	if out.Source == "" {
		out.Source = ms[0].c.Name
	}
	if out.Project == "" {
		out.Project = nameOf(out.Source)
	}

	var sizes map[string]int64
	services := make([]PlanService, len(ms))
	for i := range ms {
		c := ms[i].c
		s := PlanService{ContainerID: c.ID, Container: c.Name, Running: c.Running, Image: c.Image,
			User: c.User, WorkingDir: c.WorkingDir, ChangedFiles: c.Changed, ChangedFilesMore: c.ChangedMore}
		if ms[i].named {
			s.Name = ms[i].name
		} else {
			s.NameNeeded = true
		}
		for _, f := range c.Refused {
			s.Refused = append(s.Refused, Finding(f))
		}
		refuse := func(field, reason string) { s.Refused = append(s.Refused, Finding{field, reason}) }
		if inAdoption[c.ID] {
			refuse("container", "it is in an adoption that is not finished or given back")
		}
		if sel.copies[c.ID] {
			refuse("container", "its Compose service runs more than one copy")
		}
		database := false
		if c.ImageID != "" {
			var why string
			ms[i].image, database, why = judgeImage(ctx, d, c)
			if why != "" {
				refuse("image", why)
			}
			s.Pinned = ms[i].image
		}
		for _, e := range c.Env {
			v := PlanVariable{Name: e.Name, State: VarSecret}
			switch {
			case e.Problem != "":
				refuse("environment."+e.Name, e.Problem)
			case e.FromImage:
				v.State = VarFromImage
			case e.Short:
				v.State = VarShort
			}
			s.Variables = append(s.Variables, v)
		}
		if len(c.Entrypoint) > 0 {
			s.Commands = append(s.Commands, PlanCommand{Field: "entrypoint", Args: c.Entrypoint})
		}
		if len(c.Command) > 0 {
			s.Commands = append(s.Commands, PlanCommand{Field: "command", Args: c.Command})
		}
		if h := c.Health; h != nil && !h.Disabled {
			pc := PlanCommand{Field: "healthcheck", Args: h.Command}
			if len(h.Command) == 0 {
				pc.Args, pc.Shell = []string{h.Shell}, true
			}
			s.Commands = append(s.Commands, pc)
		}
		for _, pc := range s.Commands {
			s.Notes = append(s.Notes, Finding{pc.Field, commandReadable})
		}
		for _, h := range c.Hidden {
			for k := range s.Commands {
				if s.Commands[k].Field == h.Field {
					s.Commands[k].Hidden = append(s.Commands[k].Hidden, PlanHidden{h.Arg, h.Part, h.Name})
					at := fmt.Sprintf("argument %d, part %d", h.Arg+1, h.Part+1)
					if h.Name != "" {
						at += " (after " + h.Name + ")"
					}
					s.Notes = append(s.Notes, Finding{h.Field, at + " is not shown because it looks like a secret: move it to a variable"})
				}
			}
		}
		s.Ports = planPorts(c, database)
		for _, mt := range c.Mounts {
			if mt.Refused != "" {
				refuse("volumes "+mt.Target, mt.Refused)
			}
			if len(mt.SharedWith) > 0 {
				refuse("volumes "+mt.Target, "other containers use this data too: "+strings.Join(mt.SharedWith, ", "))
			}
			pm := PlanMount{Target: mt.Target, Kind: mt.Kind, Source: mt.Source, ReadOnly: mt.ReadOnly}
			switch mt.Kind {
			case agentops.AdoptFile:
				pm.Bytes = &mt.FileBytes
			case agentops.AdoptVolume:
				if sizes == nil {
					sizes = volumeSizes(ctx, d)
				}
				if n, ok := sizes[mt.Source]; ok {
					pm.Bytes = &n
					if n > agentops.MaxVolumeBytes {
						refuse("volumes "+mt.Target, fmt.Sprintf("the volume holds more than %d GiB, the most that is copied", agentops.MaxVolumeBytes>>30))
					}
				}
			}
			s.Mounts = append(s.Mounts, pm)
			if mt.Kind == agentops.AdoptFile {
				for _, o := range c.Mounts {
					if o.Target != mt.Target && policy.PathWithin(mt.Target, o.Target) {
						refuse("volumes "+mt.Target, fmt.Sprintf("the file %s is mounted inside the mount at %s: put the file into that folder or volume itself, remove the mount of the file, then check again", mt.Target, o.Target))
					}
				}
			}
			if mt.Kind == agentops.AdoptFile && mt.Refused == "" {
				if mt.FileMode&0o111 != 0 {
					s.Confirm = append(s.Confirm, PlanDrop{Key: "file_mode", Target: mt.Target, Text: fmt.Sprintf("The new container gets %s as a file that cannot be run", mt.Target)})
				}
				if !mt.ReadOnly {
					s.Confirm = append(s.Confirm, PlanDrop{Key: "file_writes", Target: mt.Target, Text: fmt.Sprintf("What the app writes into %s is lost at the next deploy", mt.Target)})
				}
			}
			if len(mt.ReadBy) > 0 {
				s.Confirm = append(s.Confirm, PlanDrop{Key: "read_by", Target: mt.Target, Names: mt.ReadBy, Text: readByText})
			}
			if len(mt.Unchecked) > 0 {
				s.Confirm = append(s.Confirm, PlanDrop{Key: "sharing_unchecked", Target: mt.Target, Names: mt.Unchecked, Text: uncheckedText})
			}
		}
		for _, dr := range c.Drops {
			text, ok := dropTexts[dr.Key]
			if !ok {
				refuse(dr.Key, "a setting that cannot be carried over")
				continue
			}
			s.Confirm = append(s.Confirm, PlanDrop{Key: dr.Key, Names: dr.Names, Text: text})
		}
		if !c.Running && c.ImageID != "" {
			s.Notes = append(s.Notes, Finding{"state", "it is stopped now: adopting would start it, and keep it running"})
		}
		was := c.ComposeService // the name others use for it
		if was == "" {
			was = c.Name
		}
		if c.ImageID != "" && s.Name != "" && s.Name != was {
			out.Unreachable = append(out.Unreachable, fmt.Sprintf("Apps of the new project reach %s as %s, no longer as %s.", c.Name, s.Name, agent.CleanText(was, 128)))
		}
		if len(c.Peers) > 0 {
			out.Unreachable = append(out.Unreachable, fmt.Sprintf("%s and %s will no longer reach each other.", c.Name, strings.Join(c.Peers, ", ")))
		}
		services[i] = s
	}

	// The reader's checks, over the whole stack.
	var judged []member
	for _, m := range ms {
		if m.c.ImageID != "" {
			judged = append(judged, m)
		}
	}
	var stack *compose.Stack
	problems, notes := map[string][]Finding{}, map[string][]Finding{}
	if len(judged) > 0 {
		if stack, problems, notes, err = loadStack(orName(out.Project), judged); err != nil {
			return PlanOut{}, err
		}
	}
	out.Refused = problems[""]
	for i := range services {
		services[i].Refused = append(services[i].Refused, problems[ms[i].name]...)
		services[i].Notes = append(services[i].Notes, notes[ms[i].name]...)
	}
	// What a deploy would refuse is refused now, not after the old app has stopped.
	host := hostTotals(ctx, d)
	if stack != nil {
		for _, svc := range stack.Services {
			i := slices.IndexFunc(ms, func(m member) bool { return m.name == svc.Name })
			if i < 0 || len(services[i].Refused) > 0 || ms[i].image == "" {
				continue
			}
			services[i].Refused = append(services[i].Refused, asItIs(ms[i], svc, orName(out.Project), d.Instance, host)...)
		}
	}
	registry, done := context.WithTimeout(ctx, registryBound)
	defer done()
	for i := range services {
		if len(services[i].Refused) == 0 && ms[i].image != "" {
			if why := askRegistry(registry, d, ms[i].image); why != "" {
				services[i].Refused = append(services[i].Refused, Finding{"image", why})
			}
		}
	}
	more, err := judgeProject(ctx, d, out.Project, len(ms))
	if err != nil {
		return PlanOut{}, err
	}
	out.Refused = append(out.Refused, more...)
	order := make([]int, len(ms))
	for i := range order {
		order[i] = i
	}
	if stack != nil {
		at := map[string]int{}
		for i, svc := range stack.Services {
			at[svc.Name] = i
			for j := range ms {
				if ms[j].name != svc.Name {
					continue
				}
				services[j].MemoryMB, services[j].CPUsMilli = svc.MemoryMB, svc.CPUsMilli
				// A check the reader left out is not set, so nothing is asked about it (M3).
				if svc.Healthcheck == nil {
					services[j].Commands = slices.DeleteFunc(services[j].Commands, func(c PlanCommand) bool { return c.Field == "healthcheck" })
					services[j].Notes = slices.DeleteFunc(services[j].Notes, func(f Finding) bool {
						return f.Field == "healthcheck" && (f.Reason == commandReadable || strings.Contains(f.Reason, "looks like a secret"))
					})
				}
				for k := range services[j].Mounts {
					for _, v := range svc.Volumes {
						if v.Target == services[j].Mounts[k].Target {
							services[j].Mounts[k].NewVolume = v.Name
						}
					}
				}
			}
		}
		slices.SortStableFunc(order, func(a, b int) int { return at[ms[a].name] - at[ms[b].name] })
	}

	out.Ready = len(out.Refused) == 0
	down := Downtime{LimitMin: in.LimitMin}
	for _, i := range order {
		s := services[i]
		s.Adopted = len(s.Refused) == 0
		out.Ready = out.Ready && s.Adopted && !s.NameNeeded
		for _, m := range s.Mounts {
			if m.Bytes == nil {
				down.SizeUnknown = true
			} else {
				down.CopyBytes += *m.Bytes
			}
		}
		out.Services = append(out.Services, s)
		if ms[i].c.ImageID != "" {
			out.ByHand = append(out.ByHand, byHand(ms[i].c)...)
		}
	}
	if down.CopyBytes > 0 || down.SizeUnknown {
		free, err := d.Free(ctx)
		atLeast := ""
		if down.SizeUnknown {
			atLeast = "at least "
		}
		switch {
		case err != nil:
			out.Refused, out.Ready = append(out.Refused, Finding{"space", "the free space on Docker's disk cannot be read"}), false
		case uint64(down.CopyBytes)+policy.MinFreeBytes > free:
			out.Refused, out.Ready = append(out.Refused, Finding{"space", fmt.Sprintf("the copy needs %s%s and %s must stay free, but only %s are", atLeast, mib(uint64(down.CopyBytes)), mib(policy.MinFreeBytes), mib(free))}), false
		}
	}
	down.Text = fmt.Sprintf("The app is down from the first stop until the new one runs, at most %d minutes; after that it goes back by itself. Data of known size to copy: at least %s. ", down.LimitMin, mib(uint64(down.CopyBytes))) + unreached
	if down.SizeUnknown {
		down.Text += " There is more data whose size is not known, so how long this takes cannot be said."
	}
	out.Downtime = down
	out.Digest = digest(out.Project, in.LimitMin, sel.leftID, ms)
	return out, nil
}

// orName keeps the reader checking the rest when the project's own name is not one.
func orName(s string) string {
	if policy.ValidateName(s) != nil {
		return "unnamed"
	}
	return s
}

func volumeSizes(ctx context.Context, d Deps) map[string]int64 {
	out := map[string]int64{}
	r, err := d.Ops.VolumeSizes(ctx)
	if err != nil {
		return out // not known, and said so
	}
	for _, v := range r.Volumes {
		if v.SizeKnown {
			out[v.Name] = v.Size
		}
	}
	return out
}

func mib(n uint64) string { return fmt.Sprintf("%d MiB", (n+1<<20-1)>>20) }

// byHand are the commands that give one container back without ServerDock.
func byHand(c agentops.AdoptContainer) []string {
	if !agent.ValidContainerID(c.Name) {
		return nil
	}
	policyArg := c.Restart
	switch {
	case policyArg == "on-failure" && c.RestartMax > 0:
		policyArg += ":" + strconv.Itoa(c.RestartMax)
	case policyArg != "always" && policyArg != "unless-stopped" && policyArg != "on-failure":
		policyArg = "no"
	}
	out := []string{"docker update --restart=" + policyArg + " " + c.Name}
	if c.Running {
		out = append(out, "docker start "+c.Name)
	}
	return out
}

// digest is what adopt.start compares: all the person confirms. The project, the outage
// limit, what is left alone, the services' names, the images they would be pulled by and
// everything read of the containers. It holds no value of a variable.
func digest(project string, limit int, left []string, ms []member) string {
	type one struct {
		Name, Image string
		C           agentops.AdoptContainer
	}
	list := make([]one, len(ms))
	for i, m := range ms {
		m.c.Changed, m.c.ChangedMore = 0, false // files change while an app runs
		m.c.Newcomers = nil
		m.c.Raw = nil // no value is ever part of a digest
		list[i] = one{m.name, m.image, m.c}
	}
	b, _ := json.Marshal(struct {
		Format, Limit int
		Project       string
		Left          []string
		List          []one
	}{digestFormat, limit, project, slices.Sorted(slices.Values(left)), list})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// hostTotals is the server's memory and CPUs, nil when they cannot be read.
func hostTotals(ctx context.Context, d Deps) *dockerapi.HostFacts {
	if d.Host == nil {
		return nil
	}
	f, err := d.Host.Facts(ctx)
	if err != nil {
		return nil
	}
	return &f
}
