package agentops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D: adopt_read, what a container that ServerDock did not make is made of. The
// containers were set up by somebody else, so every text in an answer is cleaned, the values of
// variables never leave this file, and a setting with no place in ServerDock is named as
// refused, one that Docker adds in a later version included.

// Bounds of one adopt_read.
const (
	AdoptMaxRead    = 20 // one Compose stack (compose.MaxServices)
	adoptMaxMounts  = 20
	adoptMaxEnv     = 2 * policy.MaxEnvVars // the image's own come on top
	adoptMaxNames   = 40                    // names of one list: labels, peers, sharers
	adoptMaxOthers  = 64                    // ids of one mount's readers
	adoptMaxArgs    = policy.MaxCommandArgs
	adoptNameLen    = 128
	adoptPathLen    = 1024
	adoptMaxSecrets = 4  // a shorter value cannot be told from ordinary text
	adoptMaxHidden  = 64 // hidden parts of one container: each is answered by itself
	// adoptFileWait bounds one look at the host's file system: a dead network disk must not
	// hold the op.
	adoptFileWait = 3 * time.Second
	// AdoptMaxFile is the largest single mounted file that becomes a secret config file.
	AdoptMaxFile = policy.MaxFileBytes
)

// AdoptRef names one container: its full id and when Docker made it (Unix seconds).
type AdoptRef struct {
	ID      string `json:"id"`
	Created int64  `json:"created"`
}

// AdoptReadArgs is the input of adopt_read.
type AdoptReadArgs struct {
	Containers []AdoptRef `json:"containers"`
	// Values also returns the variables' values and the commands as they are (AdoptRaw).
	// Only adopt.plan and adopt.start ask: the plan keeps the values in memory, the start
	// seals them at once.
	Values bool `json:"values,omitempty"`
}

// AdoptValue is one variable with its value.
type AdoptValue struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// AdoptRaw is what a container has that may hold secrets: never log it, never put it in an
// error, a job, an audit row or an unsealed column.
type AdoptRaw struct {
	Env        []AdoptValue `json:"env,omitempty"` // not the image's own
	Entrypoint []string     `json:"entrypoint,omitempty"`
	Command    []string     `json:"command,omitempty"`
	Health     []string     `json:"health,omitempty"` // Docker's test, "CMD" or "CMD-SHELL" first
	// Files are the single mounted files.
	Files []AdoptRawFile `json:"files,omitempty"`
}

// AdoptRawFile is one single mounted file. Data is absent when it was not read, because it is
// too large for one, or for the service's files together; Unreadable when it could not be.
type AdoptRawFile struct {
	Target     string `json:"target"`
	Data       []byte `json:"data,omitempty"`
	Unreadable bool   `json:"unreadable,omitempty"`
	// Refused is why a deploy would not put a config file at this path.
	Refused string `json:"refused,omitempty"`
}

// String keeps a value out of anything that prints the struct.
func (*AdoptRaw) String() string { return "[values]" }

// AdoptFinding is a setting and what is wrong with it. It never holds a value.
type AdoptFinding struct {
	Field  string `json:"field"`
	Reason string `json:"reason"`
}

// AdoptDrop is a protection or a setting the new container would not have, by name only.
type AdoptDrop struct {
	Key   string   `json:"key"`
	Names []string `json:"names,omitempty"`
}

// AdoptEnv is one variable, by name. Its value stays with the agent.
type AdoptEnv struct {
	Name string `json:"name"`
	// FromImage: name and value are the image's own, so the variable is left out.
	FromImage bool   `json:"from_image,omitempty"`
	Short     bool   `json:"short,omitempty"` // under policy.MinSecretLen: it cannot be a secret
	Problem   string `json:"problem,omitempty"`
}

// AdoptPort is one published port.
type AdoptPort struct {
	Container int    `json:"container"`
	Protocol  string `json:"protocol"`
	HostIP    string `json:"host_ip,omitempty"`
	Host      int    `json:"host,omitempty"`
}

// Kinds of a mount.
const (
	AdoptVolume = "volume"
	AdoptFolder = "folder"
	AdoptFile   = "file"
)

// AdoptMount is one mount. Source is the volume's name or the resolved host path.
type AdoptMount struct {
	Target     string   `json:"target"`
	Kind       string   `json:"kind"`
	Source     string   `json:"source"`
	ReadOnly   bool     `json:"read_only,omitempty"`
	Anonymous  bool     `json:"anonymous,omitempty"`
	FileBytes  int64    `json:"file_bytes,omitempty"`
	FileMode   int      `json:"file_mode,omitempty"`   // a single file's permission bits
	SharedWith []string `json:"shared_with,omitempty"` // refused: they change the data, or hold the same
	// ReadBy are containers outside the request that read a folder above this one.
	ReadBy []string `json:"read_by,omitempty"`
	// Unchecked are containers with a folder that cannot be resolved: it may be this data.
	Unchecked []string `json:"unchecked,omitempty"`
	// Others are the ids of the containers in ReadBy and Unchecked: a person ticks them by
	// name, and the adoption later allows those and no new one. OthersMore: there are more.
	Others     []string `json:"others,omitempty"`
	OthersMore bool     `json:"others_more,omitempty"`
	Refused    string   `json:"refused,omitempty"`
}

// AdoptOther is a container outside the request.
type AdoptOther struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AdoptNetwork is a network of the person's own that the container is on.
type AdoptNetwork struct {
	Name     string `json:"name"`
	Internal bool   `json:"internal,omitempty"`
}

// AdoptHealth is a health check that is not the image's own.
type AdoptHealth struct {
	Disabled        bool     `json:"disabled,omitempty"`
	Command         []string `json:"command,omitempty"` // masked
	Shell           string   `json:"shell,omitempty"`   // masked
	IntervalNS      int64    `json:"interval_ns,omitempty"`
	TimeoutNS       int64    `json:"timeout_ns,omitempty"`
	StartPeriodNS   int64    `json:"start_period_ns,omitempty"`
	StartIntervalNS int64    `json:"start_interval_ns,omitempty"`
	Retries         int      `json:"retries,omitempty"`
}

// AdoptHidden is one part of an argument that is hidden and that no variable stands for:
// what looks like a secret, or another form of a variable's value.
type AdoptHidden struct {
	Field string `json:"field"`          // entrypoint, command or healthcheck
	Arg   int    `json:"arg"`            // from 0
	Part  int    `json:"part"`           // from 0, within the argument
	Name  string `json:"name,omitempty"` // what stands in front of it
}

// AdoptContainer is what adopt_read says about one container. Command, Entrypoint and the
// health check are set only where they differ from the image's, with every value of a variable
// replaced by the variable's name.
type AdoptContainer struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Created    string `json:"created"`
	StartedAt  string `json:"started_at"`
	Running    bool   `json:"running"`
	ImageID    string `json:"image_id"`
	Image      string `json:"image"`
	RestartMax int    `json:"restart_max,omitempty"`
	Restart    string `json:"restart"`

	ComposeProject string   `json:"compose_project,omitempty"`
	ComposeService string   `json:"compose_service,omitempty"`
	ComposeOneOff  bool     `json:"compose_one_off,omitempty"`
	DependsOn      []string `json:"depends_on,omitempty"`

	Entrypoint []string      `json:"entrypoint,omitempty"`
	Command    []string      `json:"command,omitempty"`
	Health     *AdoptHealth  `json:"health,omitempty"`
	Hidden     []AdoptHidden `json:"hidden,omitempty"`
	User       string        `json:"user,omitempty"`
	WorkingDir string        `json:"working_dir,omitempty"`
	Init       bool          `json:"init,omitempty"`
	TTY        bool          `json:"tty,omitempty"`
	StdinOpen  bool          `json:"stdin_open,omitempty"`
	NoNewPrivs bool          `json:"no_new_privileges,omitempty"`
	StopGraceS int           `json:"stop_grace_s"` // -1: not set
	MemoryB    int64         `json:"memory_b,omitempty"`
	NanoCPUs   int64         `json:"nano_cpus,omitempty"`
	ShmB       int64         `json:"shm_b,omitempty"`

	Env      []AdoptEnv     `json:"env,omitempty"`
	Ports    []AdoptPort    `json:"ports,omitempty"`
	Mounts   []AdoptMount   `json:"mounts,omitempty"`
	Networks []AdoptNetwork `json:"networks,omitempty"`
	// Peers are containers outside the request that share one of these networks.
	Peers []string `json:"peers,omitempty"`
	// Newcomers are running containers outside the request that carry this one's Compose
	// project and service: `docker compose up` makes them.
	Newcomers []AdoptOther `json:"newcomers,omitempty"`

	Refused []AdoptFinding `json:"refused,omitempty"`
	Drops   []AdoptDrop    `json:"drops,omitempty"`
	// Changed counts files and folders changed outside the mounts; -1: not read.
	Changed     int  `json:"changed"`
	ChangedMore bool `json:"changed_more,omitempty"`
	// Gone: the container is not there, or is another one by now. One that is there and only
	// cannot be judged (its image was removed, say) is not gone: Docker still starts it.
	Gone bool `json:"gone,omitempty"`
	// Raw is set only when the values were asked for.
	Raw *AdoptRaw `json:"raw,omitempty"`
}

// AdoptReadResult is the adopt_read result, in the order of the request.
type AdoptReadResult struct {
	Containers []AdoptContainer `json:"containers"`
	// SocketBy are containers outside the request that have the Docker socket: they can
	// start, stop or replace any container, the old ones included.
	SocketBy []string `json:"socket_by,omitempty"`
}

// AdoptDeps is what adopt_read needs. Folder resolves a host path and refuses one that may
// not be adopted (policy.BindRules.Outside).
type AdoptDeps struct {
	Docker *dockerapi.Client
	Folder func(string) (string, error)
	// Instance marks the helper of old_look (plan 0056).
	Instance string
	moving   bool // old_values (plan 0056): what Swarm writes is accepted
}

// AdoptHandlers is the adoption's op, for this server's own agent only.
func AdoptHandlers(d AdoptDeps) map[string]agent.Handler {
	return map[string]agent.Handler{agent.OpAdoptRead: (&adopter{d}).read}
}

type adopter struct{ AdoptDeps }

func (a *adopter) fail(err error) error {
	switch {
	case errors.Is(err, dockerapi.ErrTooMany):
		return opErr(agent.CodeConflict, "this server has over %d containers: what is shared between them cannot be checked", dockerapi.AdoptMaxContainers)
	case errors.Is(err, context.Canceled):
		return opErr(agent.CodeCancelled, "cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		return opErr(agent.CodeTimeout, "timed out")
	}
	// Docker's own words may repeat what a container's author wrote.
	return opErr(agent.CodeDocker, msgDockerFailed)
}

func (a *adopter) read(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var in AdoptReadArgs
	if err := decode(raw, &in); err != nil {
		return nil, err
	}
	if len(in.Containers) < 1 || len(in.Containers) > AdoptMaxRead {
		return nil, opErr(agent.CodeInvalid, "1 to %d containers", AdoptMaxRead)
	}
	chosen := map[string]bool{}
	for _, r := range in.Containers {
		if !isHex(r.ID, 64) || r.Created <= 0 || chosen[r.ID] {
			return nil, opErr(agent.CodeInvalid, "each container needs its full id and creation time, once")
		}
		chosen[r.ID] = true
	}
	def, err := a.Docker.AdoptDefaults(ctx)
	if err != nil {
		return nil, a.fail(err)
	}
	peers, err := a.Docker.AdoptPeers(ctx)
	if err != nil {
		return nil, a.fail(err)
	}
	sh, err := a.sources(ctx, peers)
	if err != nil {
		return nil, a.fail(err)
	}
	res := AdoptReadResult{Containers: []AdoptContainer{}, SocketBy: names(socketBy(peers, chosen))}
	for _, r := range in.Containers {
		c, err := a.one(ctx, r, def, sh, chosen, in.Values)
		if err != nil {
			return nil, a.fail(err)
		}
		res.Containers = append(res.Containers, c)
	}
	spec, _ := agent.SpecFor(agent.OpAdoptRead)
	if fits(res, spec) != nil {
		return nil, opErr(agent.CodeConflict, "these containers have too many settings to read at once: choose fewer")
	}
	return res, nil
}

func gone(r AdoptRef, why string) AdoptContainer {
	return AdoptContainer{ID: r.ID, Changed: -1, StopGraceS: -1, Refused: []AdoptFinding{{Field: "container", Reason: why}}}
}

// unjudged is a container that is there and is not judged: what the way back needs of it, to
// start it, is said all the same.
func unjudged(r AdoptRef, in inspected, why string) AdoptContainer {
	c := gone(r, why)
	c.Name, c.Running = cleanName(in.Name), in.State.Status == "running"
	c.Created, _ = dockerapi.NormTime(in.Created)
	c.StartedAt, _ = dockerapi.NormTime(in.State.StartedAt)
	if v := in.Config["StopTimeout"]; v != nil {
		if n := num(v); n >= 0 && n <= 300 {
			c.StopGraceS = int(n)
		}
	}
	return c
}

func (a *adopter) one(ctx context.Context, r AdoptRef, def dockerapi.AdoptDefaults, sh shares, chosen map[string]bool, values bool) (AdoptContainer, error) {
	const changedSince = "it is gone, or was made again since the list was read"
	body, err := a.Docker.AdoptInspect(ctx, r.ID)
	if errors.Is(err, dockerapi.ErrNotFound) {
		c := gone(r, changedSince)
		c.Gone = true
		return c, nil
	} else if err != nil {
		return AdoptContainer{}, err
	}
	in, err := parseInspect(body)
	if err != nil || in.ID != r.ID {
		return AdoptContainer{}, errors.New("adopt: bad inspect answer")
	}
	if t, ok := dockerapi.NormTime(in.Created); !ok || !madeAt(t, r.Created) {
		c := gone(r, changedSince)
		c.Gone = true
		return c, nil
	}
	for k := range in.labels() {
		if policy.IsReservedLabelKey(k) {
			c := unjudged(r, in, "it belongs to ServerDock (a serverdock.* label)")
			return c, nil
		}
	}
	imgBody, err := a.Docker.AdoptImage(ctx, in.Image)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return unjudged(r, in, "its image is not on this server any more"), nil
	} else if err != nil {
		return AdoptContainer{}, err
	}
	img, err := parseImage(imgBody)
	if err != nil {
		return AdoptContainer{}, errors.New("adopt: bad image answer")
	}
	c := judgeWith(in, img, def, a.moving)
	if values {
		c.Raw = rawOf(in, c)
	}
	if err := a.mounts(ctx, &c, in, sh, chosen); err != nil {
		return AdoptContainer{}, err
	}
	if err := a.networks(ctx, &c, in, sh, chosen); err != nil {
		return AdoptContainer{}, err
	}
	if c.Raw != nil {
		c.Raw.Files = a.rawFiles(ctx, c, str(in.Config["User"]))
	}
	c.Newcomers = newcomers(sh.peers, c, chosen)
	paths, more, err := a.Docker.AdoptChanges(ctx, r.ID)
	if err != nil {
		c.Changed = -1
	} else {
		c.Changed, c.ChangedMore = countChanged(paths, in.Mounts), more
	}
	return c, nil
}

// rawOf is the variables and commands of a judged container as they are.
func rawOf(in inspected, c AdoptContainer) *AdoptRaw {
	values := map[string]string{}
	for _, kv := range strList(in.Config["Env"]) {
		if k, v, ok := strings.Cut(kv, "="); ok {
			values[k] = v
		}
	}
	raw := &AdoptRaw{Entrypoint: strList(in.Config["Entrypoint"]), Command: strList(in.Config["Cmd"])}
	for _, e := range c.Env {
		if v, ok := values[e.Name]; ok && !e.FromImage {
			raw.Env = append(raw.Env, AdoptValue{e.Name, v})
		}
	}
	if h, ok := in.Config["Healthcheck"].(map[string]any); ok {
		raw.Health = strList(h["Test"])
	}
	return raw
}

// rawFiles reads the single mounted files, so that the dry run can hold them to the rules of
// config files before anything stops.
func (a *adopter) rawFiles(ctx context.Context, c AdoptContainer, user string) []AdoptRawFile {
	var out []AdoptRawFile
	total := int64(0)
	for _, m := range c.Mounts {
		if m.Kind != AdoptFile || m.Refused != "" {
			continue
		}
		f := AdoptRawFile{Target: m.Target}
		// The rules of files_put, asked of the old container while it can still be changed.
		_, _, err := fileParents(ctx, a.Docker, c.ID, m.Target)
		if err == nil {
			if _, _, err = fileOwner(user, m.Target, policy.KeptFileMode(m.FileMode)); err != nil {
				err = opErr(agent.CodePolicy, "%v. Make the file readable for everybody on this server (chmod a+r), then check again", err)
			}
		}
		if oe := new(*agent.OpError); errors.As(err, oe) {
			f.Refused = (*oe).Msg
			out = append(out, f)
			continue
		} else if err != nil {
			f.Unreadable = true
			out = append(out, f)
			continue
		}
		if total += m.FileBytes; m.FileBytes <= AdoptMaxFile && total <= policy.MaxFilesBytes && len(out) < policy.MaxFiles {
			rctx, cancel := context.WithTimeout(ctx, readStall)
			body, _, err := a.Docker.ArchiveGetStat(rctx, c.ID, m.Target)
			if err == nil {
				f.Data, err = oneFile(body, path.Base(m.Target))
				body.Close()
			}
			cancel()
			f.Unreadable = err != nil
		}
		out = append(out, f)
	}
	return out
}

func newcomers(peers []dockerapi.AdoptPeer, c AdoptContainer, chosen map[string]bool) []AdoptOther {
	var out []AdoptOther
	if c.ComposeProject == "" || c.ComposeService == "" {
		return nil
	}
	for _, p := range peers {
		if chosen[p.ID] || p.State == "exited" || p.State == "created" || p.State == "dead" || len(out) == adoptMaxNames {
			continue
		}
		if agent.CleanText(p.Labels["com.docker.compose.project"], adoptNameLen) == c.ComposeProject &&
			agent.CleanText(p.Labels["com.docker.compose.service"], adoptNameLen) == c.ComposeService {
			out = append(out, AdoptOther{ID: p.ID, Name: peerName(p)})
		}
	}
	return out
}

func socketBy(peers []dockerapi.AdoptPeer, chosen map[string]bool) []string {
	var out []string
	for _, p := range peers {
		has := func(m dockerapi.AdoptMount) bool {
			s := path.Clean(m.Source)
			// The socket itself, or any folder above it.
			return m.Type == "bind" && (path.Base(s) == "docker.sock" || underPath("/run/docker.sock", s) || underPath("/var/run/docker.sock", s))
		}
		if !chosen[p.ID] && slices.ContainsFunc(p.Mounts, has) {
			out = append(out, peerName(p))
		}
	}
	return out
}

// madeAt: the list gives the creation time in whole seconds, inspect in nanoseconds.
func madeAt(t string, unix int64) bool {
	p, err := time.Parse(time.RFC3339Nano, t)
	return err == nil && p.Unix() == unix
}

// countChanged leaves out the mount points, what is under them, and the folders that are only
// listed because something below them is.
func countChanged(paths []string, mounts []inspectMount) int {
	parent := map[string]bool{}
	for _, p := range paths {
		for d := path.Dir(p); d != "/" && d != "."; d = path.Dir(d) {
			parent[d] = true
		}
	}
	n := 0
	for _, p := range paths {
		if parent[p] || slices.ContainsFunc(mounts, func(m inspectMount) bool { return underPath(p, m.Destination) }) {
			continue
		}
		n++
	}
	return n
}

// underPath reports whether p is base or below it.
func underPath(p, base string) bool {
	return p == base || base == "/" || strings.HasPrefix(p, base+"/")
}

func overlaps(a, b string) bool { return underPath(a, b) || underPath(b, a) }

// ---- the inspect answer ----

type inspectMount struct {
	Type, Name, Source, Destination, Driver, Propagation string
	RW                                                   bool
}

type endpoint struct {
	IPAMConfig *struct{ IPv4Address, IPv6Address string }
	Links      []string
	Aliases    []string
	DriverOpts map[string]string
	NetworkID  string
}

type inspected struct {
	ID         string `json:"Id"`
	Name       string
	Created    string
	Image      string
	State      struct{ Status, StartedAt string }
	Config     map[string]any
	HostConfig map[string]any
	Mounts     []inspectMount
	Settings   struct {
		Networks map[string]endpoint
	} `json:"NetworkSettings"`
}

// decodeNumbers keeps numbers as written: a byte count must not pass through a float.
func decodeNumbers(body []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	return d.Decode(v)
}

func parseInspect(body []byte) (inspected, error) {
	var in inspected
	if err := decodeNumbers(body, &in); err != nil || in.Config == nil || in.HostConfig == nil {
		return in, errors.New("adopt: bad inspect answer")
	}
	return in, nil
}

func (in inspected) labels() map[string]string { return strMap(in.Config["Labels"]) }

type imageConfig struct {
	Env, Cmd, Entrypoint, Shell []string
	User, WorkingDir            string
	StopSignal                  string
	Healthcheck                 *healthJSON
	Labels                      map[string]string
}

type healthJSON struct {
	Test                           []string
	Interval, Timeout, StartPeriod int64
	StartInterval                  int64
	Retries                        int
}

func parseImage(body []byte) (imageConfig, error) {
	var r struct{ Config imageConfig }
	err := json.Unmarshal(body, &r)
	return r.Config, err
}

// isZero is Docker's way of saying a setting was not set: nothing, false, 0, "" or an empty
// list or object. A list or object that holds anything is a setting, empty strings included.
func isZero(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case json.Number:
		return x.String() == "0"
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

func str(v any) string { s, _ := v.(string); return s }

func num(v any) int64 {
	n, _ := v.(json.Number)
	i, err := n.Int64()
	if err != nil && n != "" {
		return -1 << 62 // not a whole number: no rule takes it
	}
	return i
}

func strList(v any) []string {
	l, _ := v.([]any)
	var out []string
	for _, e := range l {
		out = append(out, str(e))
	}
	return out
}

func strMap(v any) map[string]string {
	m, _ := v.(map[string]any)
	out := map[string]string{}
	for k, e := range m {
		out[k] = str(e)
	}
	return out
}

func keys(v any) []string {
	m, _ := v.(map[string]any)
	return slices.Sorted(maps.Keys(m))
}

func cleanName(s string) string { return agent.CleanText(strings.TrimPrefix(s, "/"), adoptNameLen) }

// names cleans a list of names and keeps the first adoptMaxNames.
func names(in []string) []string {
	var out []string
	for _, s := range in {
		if len(out) == adoptMaxNames {
			out = append(out, fmt.Sprintf("and %d more", len(in)-adoptMaxNames))
			break
		}
		out = append(out, agent.CleanText(s, adoptNameLen))
	}
	return out
}

// ---- the judge ----

type judge struct {
	c    *AdoptContainer
	hide masker
	// moving is a move from another panel (plan 0056 D10): Swarm's labels, its overlay
	// network and Isolation "default" are accepted. Adoption never is.
	moving bool
}

func (j judge) refuse(field, format string, a ...any) {
	if len(j.c.Refused) < adoptMaxNames {
		j.c.Refused = append(j.c.Refused, AdoptFinding{Field: agent.CleanText(field, adoptNameLen), Reason: fmt.Sprintf(format, a...)})
	}
}

func (j judge) drop(key string, what []string) {
	j.c.Drops = append(j.c.Drops, AdoptDrop{Key: key, Names: names(what)})
}

// reasons are what is said for a setting that is known and has no place here. A setting that
// is not listed and is not Docker's default is refused too, with unknownSetting.
var reasons = map[string]string{
	"Privileged": "privileged containers can take over the host", "CapAdd": "extra Linux capabilities are not allowed",
	"Devices": "host devices cannot be passed into a container", "DeviceCgroupRules": "device access rules cannot be set",
	"DeviceRequests": "host devices and GPUs cannot be passed into a container", "PidMode": "the host's or another container's processes cannot be shared",
	"UTSMode": "the host's name space cannot be shared", "UsernsMode": "the user namespace cannot be chosen",
	"CgroupParent": "a cgroup parent cannot be chosen", "Cgroup": "a cgroup cannot be joined", "Sysctls": "kernel parameters cannot be set",
	"GroupAdd": "extra groups cannot be given", "ExtraHosts": "extra host names cannot be set", "Links": "links are not supported",
	"VolumesFrom": "another container's volumes cannot be mounted", "Dns": "own DNS servers cannot be set",
	"DnsOptions": "DNS options cannot be set", "DnsSearch": "DNS search domains cannot be set", "Tmpfs": "tmpfs mounts are not supported",
	"Ulimits": "ulimits cannot be set", "AutoRemove": "a container that Docker removes when it stops (--rm) cannot be given back",
	"PublishAllPorts": "publishing every port (-P) is not supported", "OomKillDisable": "the out-of-memory killer cannot be turned off",
	"OomScoreAdj": "the out-of-memory score cannot be changed", "MemoryReservation": "a memory reservation is not supported",
	"CpuShares": "CPU shares are not supported: set a CPU limit", "CpusetCpus": "CPUs cannot be picked", "CpusetMems": "memory nodes cannot be picked",
	"CpuQuota": "a CPU quota is not supported: set a CPU limit", "CpuPeriod": "a CPU period is not supported",
	"BlkioWeight": "disk weights are not supported", "StorageOpt": "storage options are not supported",
	"Isolation": "the isolation technology cannot be chosen", "Domainname": "a domain name of its own is not supported",
	"MacAddress": "a fixed MAC address is not supported", "NetworkDisabled": "a container without any network is not supported",
}

const unknownSetting = "it is set to something other than Docker's default, and ServerDock has no setting for it"

func reasonFor(k string) string {
	if r, ok := reasons[k]; ok {
		return r
	}
	return unknownSetting
}

// judgeContainer holds Config and HostConfig against Docker's defaults and the image's.
// Mounts and networks are judged beside it.
func judgeContainer(in inspected, img imageConfig, def dockerapi.AdoptDefaults) AdoptContainer {
	return judgeWith(in, img, def, false)
}

func judgeWith(in inspected, img imageConfig, def dockerapi.AdoptDefaults, moving bool) AdoptContainer {
	c := AdoptContainer{ID: in.ID, Name: cleanName(in.Name), ImageID: in.Image, Running: in.State.Status == "running", StopGraceS: -1, Changed: -1}
	c.Created, _ = dockerapi.NormTime(in.Created)
	c.StartedAt, _ = dockerapi.NormTime(in.State.StartedAt)
	if st := in.State.Status; st != "running" && st != "exited" && st != "created" {
		c.Refused = append(c.Refused, AdoptFinding{Field: "state", Reason: "it is " + agent.CleanText(st, 32) + ": it must be running or stopped"})
	}
	env, hide, problem := judgeEnv(strList(in.Config["Env"]), img.Env)
	c.Env = env
	j := judge{c: &c, hide: hide, moving: moving}
	if problem != "" {
		j.refuse("Env", "%s", problem)
	}
	j.config(in, img)
	j.host(in, def)
	return c
}

func judgeEnv(env, image []string) (out []AdoptEnv, hide masker, problem string) {
	own := map[string]string{}
	for _, kv := range image {
		k, v, _ := strings.Cut(kv, "=")
		own[k] = v
	}
	values, order := map[string]string{}, []string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue // Docker's way of removing one of the image's
		}
		if _, seen := values[k]; !seen {
			order = append(order, k)
		}
		values[k] = v
	}
	if len(order) > adoptMaxEnv {
		order, problem = order[:adoptMaxEnv], fmt.Sprintf("it has over %d variables", adoptMaxEnv)
	}
	var kept []policy.EnvVar
	for _, k := range order {
		v := values[k]
		base, fromImage := own[k]
		e := AdoptEnv{Name: agent.CleanText(k, adoptNameLen), FromImage: fromImage && base == v}
		if e.Name != k {
			e.Problem = "the name is not ordinary text"
		}
		if !e.FromImage {
			e.Short = len(v) < policy.MinSecretLen
			if policy.ValidateEnvValue(v) != nil {
				e.Problem = "its value cannot be kept: too long, or not text"
			}
			kept = append(kept, policy.EnvVar{Name: k, Value: v})
			hide.add(e.Name, v)
		}
		out = append(out, e)
	}
	// A variable of the image that the container lacks would come back with the new one.
	for _, k := range slices.Sorted(maps.Keys(own)) {
		if _, has := values[k]; !has && len(out) < adoptMaxEnv {
			out = append(out, AdoptEnv{Name: agent.CleanText(k, adoptNameLen), Problem: "the image's variable was removed, which ServerDock cannot do"})
		}
	}
	size := 0
	for _, v := range kept {
		size += len(v.Name) + len(v.Value) + 2
	}
	switch {
	case problem != "":
	case len(kept) > policy.MaxEnvVars:
		problem = fmt.Sprintf("it has over %d variables of its own", policy.MaxEnvVars)
	case size > policy.MaxEnvBytes:
		problem = "its variables are together too large"
	}
	return out, hide, problem
}

// escapeRefs writes an argument so that ServerDock hands it to the program as it is: here
// $(NAME) is a variable, Docker passes it on unchanged.
func escapeRefs(in []string) []string {
	out := make([]string, len(in))
	for i, a := range in {
		out[i] = strings.ReplaceAll(a, "$(", "$$(")
	}
	return out
}

// argv is a command as it may be shown. What the person confirms is all of it: an argument
// that cannot be shown as it is, is refused.
func (j judge) argv(field, kind string, argv []string) []string {
	if err := policy.ValidateCommand(escapeRefs(argv)); err != nil {
		j.refuse(field, "%v", err) // never the argument itself
	}
	return j.shown(field, kind, argv)
}

func (j judge) shown(field, kind string, argv []string) []string {
	out, hidden := j.hide.argv(argv)
	for _, h := range hidden {
		if len(j.c.Hidden) == adoptMaxHidden {
			j.refuse(field, "over %d parts look like secrets: move them to variables first", adoptMaxHidden)
			break
		}
		h.Field = kind
		j.c.Hidden = append(j.c.Hidden, h)
	}
	for i, a := range out {
		if agent.CleanText(a, len(a)+1) != a {
			j.refuse(field, "an argument holds characters that cannot be shown, so it cannot be confirmed")
			out[i] = agent.CleanText(a, len(a)+1)
		}
	}
	return out
}

func (j judge) config(in inspected, img imageConfig) {
	cfg, c := in.Config, j.c
	entry, cmd := strList(cfg["Entrypoint"]), strList(cfg["Cmd"])
	for _, k := range slices.Sorted(maps.Keys(cfg)) {
		v := cfg[k]
		switch k {
		case "Env", "Cmd", "Entrypoint", "Labels": // judged apart
		case "AttachStdin", "AttachStdout", "AttachStderr", "StdinOnce", "ExposedPorts", "Volumes", "ArgsEscaped", "OnBuild":
			// Attaching is over once it runs; ports and volumes are judged where they are bound.
		case "Image":
			c.Image = agent.CleanText(str(v), 256)
		case "Hostname":
			if s := str(v); s != "" && !strings.HasPrefix(in.ID, s) {
				j.drop("hostname", nil)
			}
		case "User":
			if s := str(v); s != img.User {
				if s == "" || policy.ValidateUser(s) != nil {
					j.refuse(k, "the user is not a name or number that ServerDock can set")
				} else {
					c.User = s
				}
			}
		case "WorkingDir":
			if s := str(v); workdir(s) != workdir(img.WorkingDir) {
				if policy.ValidateWorkingDir(s) != nil {
					j.refuse(k, "the working directory is not an absolute, clean path")
				} else {
					c.WorkingDir = s
				}
			}
		case "Healthcheck":
			j.health(v, img.Healthcheck)
		case "Tty":
			c.TTY, _ = v.(bool)
		case "OpenStdin":
			c.StdinOpen, _ = v.(bool)
		case "StopSignal":
			if s := str(v); s != "" && s != img.StopSignal {
				j.refuse(k, "another stop signal than the image's cannot be set")
			}
		case "Shell":
			if s := strList(v); len(s) > 0 && !slices.Equal(s, img.Shell) {
				j.refuse(k, "another shell than the image's cannot be set")
			}
		case "StopTimeout":
			if v != nil {
				if n := num(v); n < 0 || n > 300 {
					j.refuse(k, "the stop timeout must be 0 to 300 seconds")
				} else {
					c.StopGraceS = int(n)
				}
			}
		default:
			if !isZero(v) {
				j.refuse(k, "%s", reasonFor(k))
			}
		}
	}
	// An entrypoint of its own drops the image's command, so the command is then said too.
	switch {
	// Stated too where only the image's command was removed: saying the entrypoint drops it.
	case len(entry) > 0 && (!slices.Equal(entry, img.Entrypoint) || len(cmd) == 0 && len(img.Cmd) > 0):
		c.Entrypoint = j.argv("Entrypoint", "entrypoint", entry)
		if len(cmd) > 0 {
			c.Command = j.argv("Cmd", "command", cmd)
		}
	case len(entry) == 0 && len(img.Entrypoint) > 0:
		j.refuse("Entrypoint", "the image's entrypoint was removed, which ServerDock cannot do")
	case len(cmd) > 0 && !slices.Equal(cmd, img.Cmd):
		c.Command = j.argv("Cmd", "command", cmd)
	case len(cmd) == 0 && len(img.Cmd) > 0 && len(entry) == 0:
		j.refuse("Cmd", "the image's command was removed, which ServerDock cannot do")
	}
	j.labels(in.labels(), img.Labels)
}

func workdir(s string) string {
	if s == "" {
		return "/"
	}
	return s
}

func (j judge) labels(all, image map[string]string) {
	c := j.c
	var own []string
	for _, k := range slices.Sorted(maps.Keys(all)) {
		v := all[k]
		switch {
		case k == "com.docker.compose.project":
			c.ComposeProject = agent.CleanText(v, adoptNameLen)
		case k == "com.docker.compose.service":
			c.ComposeService = agent.CleanText(v, adoptNameLen)
		case k == "com.docker.compose.oneoff":
			c.ComposeOneOff = strings.EqualFold(v, "true")
		case k == "com.docker.compose.depends_on":
			// "db:service_healthy:true,cache:service_started:false"
			for _, d := range strings.Split(v, ",") {
				if s, _, _ := strings.Cut(d, ":"); s != "" && len(c.DependsOn) < AdoptMaxRead {
					c.DependsOn = append(c.DependsOn, agent.CleanText(s, adoptNameLen))
				}
			}
		case strings.HasPrefix(k, "com.docker.compose."):
		case j.moving && strings.HasPrefix(k, "com.docker.swarm."):
		case strings.HasPrefix(k, "com.docker.swarm."), strings.HasPrefix(k, "io.kubernetes."):
			j.refuse("Labels", "Swarm and Kubernetes run this container: adopting it is not supported")
			return
		default:
			if base, ok := image[k]; !ok || base != v {
				own = append(own, k)
			}
		}
	}
	if len(own) > 0 {
		j.drop("labels", own)
	}
}

func (j judge) health(v any, image *healthJSON) {
	if v == nil {
		return
	}
	var h healthJSON
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &h) != nil {
		j.refuse("Healthcheck", "%s", unknownSetting)
		return
	}
	for _, k := range keys(v) {
		switch k {
		case "Test", "Interval", "Timeout", "StartPeriod", "StartInterval", "Retries":
		default:
			if m, _ := v.(map[string]any); !isZero(m[k]) {
				j.refuse("Healthcheck."+k, "%s", unknownSetting)
			}
		}
	}
	var own healthJSON
	if image != nil {
		own = *image
	}
	if slices.Equal(h.Test, own.Test) && h.Interval == own.Interval && h.Timeout == own.Timeout && h.StartPeriod == own.StartPeriod && h.StartInterval == own.StartInterval && h.Retries == own.Retries {
		return
	}
	out := &AdoptHealth{IntervalNS: h.Interval, TimeoutNS: h.Timeout, StartPeriodNS: h.StartPeriod, StartIntervalNS: h.StartInterval, Retries: h.Retries}
	switch {
	case len(h.Test) == 1 && h.Test[0] == "NONE":
		out.Disabled = true
	case len(h.Test) >= 2 && h.Test[0] == "CMD":
		out.Command = j.argv("Healthcheck", "healthcheck", h.Test[1:])
	case len(h.Test) == 2 && h.Test[0] == "CMD-SHELL":
		if policy.ValidateCommand(escapeRefs(h.Test[1:])) != nil {
			j.refuse("Healthcheck", "its shell line cannot be kept: too long, or with a line break or another control character")
		}
		out.Shell = j.shown("Healthcheck", "healthcheck", h.Test[1:])[0]
	default:
		j.refuse("Healthcheck", "its times are set but not its test")
		return
	}
	j.c.Health = out
}

func (j judge) host(in inspected, def dockerapi.AdoptDefaults) {
	hc, c := in.HostConfig, j.c
	mem := num(hc["Memory"])
	for _, k := range slices.Sorted(maps.Keys(hc)) {
		v := hc[k]
		switch k {
		case "Binds", "Mounts": // judged with the mounts
		case "ContainerIDFile", "ConsoleSize":
			// A file the docker command wrote, and the size of its window: nothing of the container.
		case "RestartPolicy":
			m, _ := v.(map[string]any)
			c.Restart, c.RestartMax = agent.CleanText(str(m["Name"]), 32), int(num(m["MaximumRetryCount"]))
			if c.Restart == "" {
				c.Restart = "no"
			}
		case "NetworkMode":
			if s := str(v); s == "host" || s == "none" || strings.HasPrefix(s, "container:") {
				j.refuse(k, "the host's network, no network and another container's network are not supported")
			}
		case "PortBindings":
			j.ports(v)
		case "Memory":
			if mem < 0 {
				j.refuse(k, "%s", unknownSetting)
			} else {
				c.MemoryB = mem
			}
		case "MemorySwap": // twice the memory is what Docker gives a limit by itself
			if n := num(v); n != 0 && (mem == 0 || n != 2*mem) {
				j.refuse(k, "a swap limit of its own is not supported")
			}
		case "NanoCpus":
			if n := num(v); n < 0 {
				j.refuse(k, "%s", unknownSetting)
			} else {
				c.NanoCPUs = n
			}
		case "ShmSize":
			if n := num(v); n != 0 && n != 64<<20 {
				c.ShmB = n
			}
		case "Init":
			c.Init, _ = v.(bool)
		case "Isolation":
			// Swarm writes "default", which means Docker's default. Only that word.
			if s := str(v); s != "" && !(j.moving && s == "default") {
				j.refuse(k, "%s", reasonFor(k))
			}
		case "IpcMode":
			if s := str(v); s != "" && s != "private" && s != "shareable" {
				j.refuse(k, "the host's or another container's IPC namespace cannot be shared")
			}
		case "CgroupnsMode":
			// private is the default; the host's is only where the server has cgroup v1.
			if s := str(v); s != "" && s != "private" && !(s == "host" && def.CgroupVersion == "1") {
				j.refuse(k, "the host's cgroup namespace cannot be used")
			}
		case "Runtime":
			if s := str(v); s != "" && s != def.DefaultRuntime {
				j.refuse(k, "the container runtime cannot be chosen")
			}
		case "LogConfig":
			m, _ := v.(map[string]any)
			opts := keys(m["Config"])
			if t := str(m["Type"]); t != "" && t != def.LoggingDriver {
				opts = append([]string{"driver"}, opts...)
			}
			if len(opts) > 0 {
				j.drop("log_options", opts)
			}
		case "CapDrop":
			if !isZero(v) {
				j.drop("cap_drop", strList(v))
			}
		case "ReadonlyRootfs":
			if !isZero(v) {
				j.drop("read_only", nil)
			}
		case "SecurityOpt":
			j.security(strList(v))
		case "MaskedPaths", "ReadonlyPaths":
			// Empty means they were switched off (systempaths=unconfined).
			if len(strList(v)) == 0 {
				j.refuse(k, "its protected system paths are switched off, which is not allowed")
			}
		case "MemorySwappiness":
			if v != nil && num(v) != -1 {
				j.refuse(k, "swappiness cannot be set")
			}
		case "PidsLimit":
			if v != nil && num(v) != 0 && num(v) != -1 {
				j.refuse(k, "a process limit is not supported")
			}
		default:
			if !isZero(v) {
				j.refuse(k, "%s", reasonFor(k))
			}
		}
	}
}

func (j judge) security(opts []string) {
	var profiles []string
	for _, o := range opts {
		name, val, _ := strings.Cut(strings.Replace(o, ":", "=", 1), "=")
		switch {
		case name == "no-new-privileges" && (val == "" || val == "true"):
			j.c.NoNewPrivs = true
		case name == "no-new-privileges" && val == "false":
		case val == "unconfined" || name == "systempaths" || (name == "label" && val == "disable"):
			j.refuse("SecurityOpt", "it runs with a protection switched off (unconfined), which is not allowed")
		case name == "apparmor" && val == "docker-default":
		case name == "seccomp" || name == "apparmor" || name == "label":
			if p := map[string]string{"seccomp": "seccomp profile", "apparmor": "AppArmor profile", "label": "SELinux label"}[name]; !slices.Contains(profiles, p) {
				profiles = append(profiles, p)
			}
		default:
			j.refuse("SecurityOpt", "it has a security option ServerDock does not know")
		}
	}
	if len(profiles) > 0 {
		j.drop("security_profile", profiles)
	}
}

func (j judge) ports(v any) {
	m, _ := v.(map[string]any)
	for _, k := range slices.Sorted(maps.Keys(m)) {
		p, proto, _ := strings.Cut(k, "/")
		port, err := strconv.Atoi(p)
		if err != nil || policy.ValidateContainerPort(port) != nil || (proto != "tcp" && proto != "udp") {
			j.refuse("PortBindings", "a published port is not a TCP or UDP port")
			continue
		}
		binds, _ := m[k].([]any)
		for _, b := range binds {
			bm, _ := b.(map[string]any)
			host, herr := strconv.Atoi(str(bm["HostPort"]))
			if str(bm["HostPort"]) == "" {
				host, herr = 0, nil // any free port
			}
			if herr != nil || host < 0 || host > 65535 {
				j.refuse("PortBindings", "a range of host ports is not supported")
				continue
			}
			if len(j.c.Ports) < adoptMaxNames {
				j.c.Ports = append(j.c.Ports, AdoptPort{Container: port, Protocol: proto, HostIP: agent.CleanText(str(bm["HostIp"]), 45), Host: host})
			}
		}
	}
}

// ---- mounts ----

// shares is what every container of the server mounts and is connected to.
type shares struct {
	peers []dockerapi.AdoptPeer
	// sources are the host paths each container mounts, by container; volumes the names.
	sources map[string][]source
	volumes map[string][]string
}

type source struct {
	path             string
	writes, resolved bool
}

// onDisk looks at the file system without waiting for it longer than adoptFileWait. A look
// that hangs stays behind until the disk answers.
func onDisk[T any](ctx context.Context, look func() (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		v, err := look()
		ch <- answer{v, err}
	}()
	ctx, cancel := context.WithTimeout(ctx, adoptFileWait)
	defer cancel()
	select {
	case a := <-ch:
		return a.v, a.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

// resolved is a path with its links followed; ok false: this user cannot, and it is only
// cleaned.
func resolved(ctx context.Context, p string) (string, bool) {
	r, err := onDisk(ctx, func() (string, error) { return filepath.EvalSymlinks(p) })
	if err != nil {
		return path.Clean(p), false
	}
	return r, true
}

func (a *adopter) sources(ctx context.Context, peers []dockerapi.AdoptPeer) (shares, error) {
	sh := shares{peers: peers, sources: map[string][]source{}, volumes: map[string][]string{}}
	devices := map[string]source{} // volume -> the folder it is bound to
	for _, p := range peers {
		for _, m := range p.Mounts {
			switch m.Type {
			case "bind":
				at, ok := resolved(ctx, m.Source)
				sh.sources[p.ID] = append(sh.sources[p.ID], source{at, m.RW, ok})
			case "volume":
				sh.volumes[p.ID] = append(sh.volumes[p.ID], m.Name)
				dev, seen := devices[m.Name]
				if !seen {
					v, err := a.Docker.AdoptVolume(ctx, m.Name)
					if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
						return sh, err
					}
					// A volume bound to a folder (o=bind) is that folder under another name.
					if d := v.Options["device"]; strings.HasPrefix(d, "/") {
						dev.path, dev.resolved = resolved(ctx, d)
					}
					devices[m.Name] = dev
				}
				if dev.path != "" {
					sh.sources[p.ID] = append(sh.sources[p.ID], source{dev.path, m.RW, dev.resolved})
				}
				if m.Source != "" {
					sh.sources[p.ID] = append(sh.sources[p.ID], source{path.Clean(m.Source), m.RW, true})
				}
			}
		}
	}
	return sh, nil
}

// share says who else has the data of one mount. A container that only reads a folder above
// it, and is not adopted itself, does not stand against the adoption: it is said instead.
func (sh shares) share(out *AdoptMount, id, volume, at string, chosen map[string]bool) {
	var with, readBy, unchecked, others []string
	for _, p := range sh.peers {
		if p.ID == id {
			continue
		}
		holds := volume != "" && slices.Contains(sh.volumes[p.ID], volume)
		above, unknown := false, false
		for _, s := range sh.sources[p.ID] {
			switch {
			case underPath(s.path, at): // the same, or a part of it
				holds = true
			case underPath(at, s.path) && (s.writes || chosen[p.ID]):
				holds = true
			case underPath(at, s.path):
				above = true
			}
			unknown = unknown || !s.resolved
		}
		switch {
		case holds:
			with = append(with, peerName(p))
		case above:
			readBy, others = append(readBy, peerName(p)), append(others, p.ID)
		case unknown && !chosen[p.ID]:
			unchecked, others = append(unchecked, peerName(p)), append(others, p.ID)
		}
	}
	out.SharedWith, out.ReadBy, out.Unchecked = names(with), names(readBy), names(unchecked)
	out.Others, out.OthersMore = others[:min(len(others), adoptMaxOthers)], len(others) > adoptMaxOthers
}

func peerName(p dockerapi.AdoptPeer) string {
	if len(p.Names) > 0 {
		return cleanName(p.Names[0])
	}
	return p.ID[:min(len(p.ID), 12)]
}

// mountOptions refuses what a mount was asked for beyond its place and read-only.
func (j judge) mountOptions(in inspected) {
	for _, b := range strList(in.HostConfig["Binds"]) {
		parts := strings.Split(b, ":")
		if len(parts) < 3 {
			continue
		}
		for _, o := range strings.Split(parts[len(parts)-1], ",") {
			switch o {
			case "ro", "rw", "z", "Z", "nocopy", "rprivate", "consistent", "cached", "delegated":
			default:
				j.refuse("Binds", "a mount option (such as mount propagation) is not supported")
			}
		}
	}
	list, _ := in.HostConfig["Mounts"].([]any)
	for _, e := range list {
		m, _ := e.(map[string]any)
		for k, v := range m {
			switch k {
			case "Type", "Source", "Target", "ReadOnly", "Consistency":
			case "BindOptions":
				o, _ := v.(map[string]any)
				for k, v := range o {
					if k != "CreateMountpoint" && !(k == "Propagation" && str(v) == "rprivate") && !isZero(v) {
						j.refuse("Mounts", "a bind option (such as mount propagation) is not supported")
					}
				}
			case "VolumeOptions":
				o, _ := v.(map[string]any)
				for k, v := range o {
					d, _ := v.(map[string]any)
					local := k == "DriverConfig" && (str(d["Name"]) == "" || str(d["Name"]) == "local") && isZero(d["Options"])
					if k != "NoCopy" && k != "Labels" && !local && !isZero(v) {
						j.refuse("Mounts", "a volume option (a subpath, or a driver's) is not supported")
					}
				}
			default:
				if !isZero(v) {
					j.refuse("Mounts", "a mount option is not supported")
				}
			}
		}
	}
}

func (a *adopter) mounts(ctx context.Context, c *AdoptContainer, in inspected, sh shares, chosen map[string]bool) error {
	j := judge{c: c}
	j.mountOptions(in)
	// The host's clock setting is left out, not adopted: ServerDock mounts nothing from /etc.
	var list []inspectMount
	var clock []string
	for _, m := range in.Mounts {
		if m.Type == "bind" && m.Source == m.Destination && (m.Source == "/etc/localtime" || m.Source == "/etc/timezone") {
			clock = append(clock, m.Source)
			continue
		}
		list = append(list, m)
	}
	if len(clock) > 0 {
		slices.Sort(clock)
		j.drop("host_time", clock)
	}
	slices.SortFunc(list, func(x, y inspectMount) int { return strings.Compare(x.Destination, y.Destination) })
	if len(list) > adoptMaxMounts {
		j.refuse("Mounts", "it has over %d mounts", adoptMaxMounts)
		list = list[:adoptMaxMounts]
	}
	var seen []string // the host paths of this container's own mounts
	for _, m := range list {
		out := AdoptMount{Target: agent.CleanText(m.Destination, adoptPathLen), ReadOnly: !m.RW}
		if out.Target != m.Destination || policy.ValidateMountTarget(m.Destination) != nil {
			out.Refused = "ServerDock cannot mount anything at this path"
		}
		if slices.ContainsFunc(clock, func(p string) bool { return p != m.Destination && underPath(p, m.Destination) }) {
			out.Refused = "the server's clock file is mounted inside this mount: remove the mount of the clock file, then check again"
		}
		if m.Propagation != "" && m.Propagation != "rprivate" {
			out.Refused = "mount propagation is not supported"
		}
		source := ""
		switch m.Type {
		case "volume":
			out.Kind, out.Source, out.Anonymous = AdoptVolume, agent.CleanText(m.Name, adoptPathLen), isHex(m.Name, 64)
			v, err := a.Docker.AdoptVolume(ctx, m.Name)
			switch {
			case errors.Is(err, dockerapi.ErrNotFound):
				out.Refused = "the volume is gone"
			case err != nil:
				return err
			case v.Driver != "local" || len(v.Options) > 0:
				out.Refused = "a volume of another driver, or with driver options, can point anywhere"
			case hasReserved(v.Labels):
				out.Refused = "it is a volume of a ServerDock install"
			}
			source = path.Clean(m.Source)
			sh.share(&out, c.ID, m.Name, source, chosen)
		case "bind":
			out.Kind, out.Source = AdoptFolder, agent.CleanText(m.Source, adoptPathLen)
			real, err := onDisk(ctx, func() (string, error) { return a.Folder(m.Source) })
			if err != nil {
				out.Refused = agent.CleanText(err.Error(), 300)
				break
			}
			source = real
			out.Source = agent.CleanText(real, adoptPathLen)
			st, err := onDisk(ctx, func() (os.FileInfo, error) { return os.Stat(real) })
			switch {
			case err != nil:
				out.Refused = "the path cannot be read"
			case st.Mode().IsRegular():
				out.Kind, out.FileBytes, out.FileMode = AdoptFile, st.Size(), int(st.Mode().Perm())
				if st.Size() > AdoptMaxFile {
					out.Refused = fmt.Sprintf("a single mounted file may be at most %d KiB", AdoptMaxFile>>10)
				}
			case !st.IsDir():
				out.Refused = "it is not a folder or an ordinary file (a socket or a device)"
			}
			sh.share(&out, c.ID, "", source, chosen)
		default:
			out.Kind, out.Refused = AdoptVolume, agent.CleanText(m.Type, 16)+" mounts are not supported"
		}
		if source != "" {
			if slices.ContainsFunc(seen, func(s string) bool { return overlaps(s, source) }) && out.Refused == "" {
				out.Refused = "two mounts of this container hold the same data, or one lies inside the other"
			}
			seen = append(seen, source)
		}
		c.Mounts = append(c.Mounts, out)
	}
	return nil
}

func hasReserved(labels map[string]string) bool {
	for k := range labels {
		if policy.IsReservedLabelKey(k) {
			return true
		}
	}
	return false
}

// ---- networks ----

func ownNetwork(name string) bool {
	return name != "bridge" && name != "host" && name != "none"
}

func (a *adopter) networks(ctx context.Context, c *AdoptContainer, in inspected, sh shares, chosen map[string]bool) error {
	j := judge{c: c, moving: a.moving}
	var peers []string
	all := slices.Sorted(maps.Keys(in.Settings.Networks))
	if len(all) > adoptMaxMounts {
		j.refuse("Networks", "it is on over %d networks", adoptMaxMounts)
		all = all[:adoptMaxMounts]
	}
	for _, name := range all {
		ep := in.Settings.Networks[name]
		shown := agent.CleanText(name, adoptNameLen)
		if j.moving && ep.NetworkID != "" && ownNetwork(name) {
			// Swarm gives a task its address and names on an overlay network itself.
			f, err := a.Docker.NetworkInspectAny(ctx, ep.NetworkID)
			if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				return err
			}
			if err == nil && f.Driver == "overlay" && !f.SDAny {
				c.Networks = append(c.Networks, AdoptNetwork{Name: shown, Internal: f.Internal})
				continue
			}
		}
		if ep.IPAMConfig != nil && (ep.IPAMConfig.IPv4Address != "" || ep.IPAMConfig.IPv6Address != "") {
			j.refuse("Networks", "a fixed address on a network is not supported")
		}
		if len(ep.Links) > 0 {
			j.refuse("Networks", "links are not supported")
		}
		if len(ep.DriverOpts) > 0 {
			j.refuse("Networks", "network driver options are not supported")
		}
		if !ownNetwork(name) {
			continue
		}
		for _, al := range ep.Aliases {
			// Docker and Compose add the container's name, its short id and the service's name.
			if al != strings.TrimPrefix(in.Name, "/") && !strings.HasPrefix(in.ID, al) && al != in.labels()["com.docker.compose.service"] {
				j.refuse("Networks", "another name (alias) on a network is not supported: others reach an app by its name")
				break
			}
		}
		n := AdoptNetwork{Name: shown}
		if ep.NetworkID != "" {
			f, err := a.Docker.NetworkInspectAny(ctx, ep.NetworkID)
			switch {
			case errors.Is(err, dockerapi.ErrNotFound):
				j.refuse("Networks", "one of its networks is gone")
			case err != nil:
				return err
			case f.Driver != "bridge":
				j.refuse("Networks", "a network of another driver than bridge is not supported")
			case f.SDAny:
				j.refuse("Networks", "it is on a network of a ServerDock install")
			}
			n.Internal = f.Internal
		}
		c.Networks = append(c.Networks, n)
		for _, p := range sh.peers {
			if _, on := p.Settings.Networks[name]; on && !chosen[p.ID] && !slices.Contains(peers, peerName(p)) {
				peers = append(peers, peerName(p))
			}
		}
	}
	c.Peers = names(peers)
	return nil
}

// ---- the control plane's side ----

// AdoptRead reads the containers. What comes back is checked again: an agent is trusted less
// than the code that decoded Docker's answer.
func (c *Client) AdoptRead(ctx context.Context, refs []AdoptRef) (AdoptReadResult, error) {
	return c.adoptRead(ctx, AdoptReadArgs{Containers: refs})
}

// AdoptReadValues is AdoptRead with each container's Raw. See AdoptRaw.
func (c *Client) AdoptReadValues(ctx context.Context, refs []AdoptRef) (AdoptReadResult, error) {
	return c.adoptRead(ctx, AdoptReadArgs{Containers: refs, Values: true})
}

func (c *Client) adoptRead(ctx context.Context, args AdoptReadArgs) (AdoptReadResult, error) {
	refs := args.Containers
	var r AdoptReadResult
	if err := c.call(ctx, agent.OpAdoptRead, args, &r, nil); err != nil {
		return AdoptReadResult{}, err
	}
	if len(r.Containers) != len(refs) {
		return AdoptReadResult{}, bad(agent.OpAdoptRead, "number of containers")
	}
	for i := range r.Containers {
		e := &r.Containers[i]
		if e.ID != refs[i].ID || (e.ImageID != "" && !okImageID(e.ImageID)) || len(e.Mounts) > adoptMaxMounts ||
			len(e.Env) > adoptMaxEnv || len(e.Hidden) > adoptMaxHidden || len(e.Ports) > adoptMaxNames || len(e.Refused) > 2*adoptMaxNames {
			return AdoptReadResult{}, bad(agent.OpAdoptRead, "container entry")
		}
		e.Name = agent.CleanText(e.Name, adoptNameLen)
		e.Image = agent.CleanText(e.Image, 256)
	}
	return r, nil
}
