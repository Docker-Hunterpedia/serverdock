package agentops

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/movein"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// old_look (plan 0056 D5): what another panel runs, from Docker and from its proxy's own
// files. It changes nothing of the other panel. The values of variables, labels outside a
// fixed list, user names, hashes and the certificate file never leave this function: the
// result is movein.Report, which has no field for them.

// Bounds of a look.
const (
	lookMaxApps   = 500
	lookMaxNames  = 200
	lookMaxStream = 16 << 20
	lookReadBound = 20 * time.Second
)

const (
	kindDokploy = "dokploy"
	kindCoolify = "coolify"
	kindDocker  = "docker"
)

// panelParts are the old panel's own containers and services: they are not apps.
var panelParts = map[string][]string{
	kindDokploy: {"dokploy", "dokploy-postgres", "dokploy-redis", "dokploy-traefik"},
	kindCoolify: {"coolify", "coolify-db", "coolify-redis", "coolify-proxy", "coolify-realtime", "coolify-sentinel", "coolify-helper"},
}

// shownLabels are the labels that are shown: by prefix, or by their whole name.
var shownLabels = []string{"dokploy.", "coolify.", "com.docker.compose.project", "com.docker.compose.service"}

// lookApp is an app with what only the agent sees.
type lookApp struct {
	movein.App
	values  []string // the variables' values: secrets
	compose string   // the Compose service's name
}

type lookState struct {
	a      *adopter
	kind   string
	nets   map[string]string // network id to name
	images map[string]lookImage
	digest bool // an image's digest says it came from a registry (not so with containerd's store)
}

type lookImage struct {
	found      bool
	registries bool
	size       int64
}

func (a *adopter) oldLook(ctx context.Context, _ json.RawMessage, _ *agent.Out) (any, error) {
	out, err := a.look(ctx)
	if err != nil {
		return nil, a.fail(err)
	}
	spec, _ := agent.SpecFor(agent.OpOldLook)
	if fits(out, spec) != nil {
		return nil, opErr(agent.CodeConflict, "this server has too much to look at in one go")
	}
	return out, nil
}

func (a *adopter) look(ctx context.Context) (movein.Report, error) {
	rep := movein.Report{Kind: kindDocker, Apps: []movein.App{}, Hosts: []movein.Host{}, Readers: movein.ReadersUnknown}
	state, nodes, err := a.Docker.SwarmState(ctx)
	if err != nil {
		return rep, err
	}
	rep.Swarm, rep.Nodes = agent.CleanText(state, 32), nodes
	services, err := a.Docker.ServiceList(ctx)
	if err != nil {
		return rep, err
	}
	peers, err := a.Docker.AdoptPeers(ctx)
	if err != nil {
		return rep, err
	}
	byName := map[string]dockerapi.AdoptPeer{}
	for _, p := range peers {
		byName[oldName(p)] = p
	}
	switch {
	case slices.ContainsFunc(services, func(s dockerapi.SwarmService) bool { return s.Spec.Name == "dokploy" }) || byName["dokploy-traefik"].ID != "":
		rep.Kind = kindDokploy
	case byName["coolify"].ID != "":
		rep.Kind = kindCoolify
	}
	st := &lookState{a: a, kind: rep.Kind, nets: map[string]string{}, images: map[string]lookImage{}}
	store, err := a.Docker.ImageStore(ctx)
	if err != nil {
		return rep, err
	}
	st.digest = !store.Containerd
	networks, err := a.Docker.NetworkListAll(ctx)
	if err != nil {
		return rep, err
	}
	for _, n := range networks.Items {
		st.nets[n.ID] = agent.CleanText(n.Name, 128)
	}

	var apps []lookApp
	var labels []movein.LabelSet
	tasks := map[string]dockerapi.AdoptPeer{} // a running container of each service
	for _, p := range peers {
		if id := p.Labels["com.docker.swarm.service.id"]; id != "" && p.State == "running" {
			tasks[id] = p
		}
	}
	for _, s := range services {
		set := maps.Clone(s.Spec.TaskTemplate.ContainerSpec.Labels)
		if set == nil {
			set = map[string]string{}
		}
		maps.Copy(set, s.Spec.Labels) // Traefik's Swarm provider reads the service's own
		name := agent.CleanText(s.Spec.Name, 128)
		if slices.Contains(panelParts[rep.Kind], name) {
			labels = append(labels, movein.LabelSet{App: panelApp, Labels: traefikLabels(set)})
			st.panelVersion(&rep, name, s.Spec.TaskTemplate.ContainerSpec.Image)
			continue
		}
		if len(apps) >= lookMaxApps {
			rep.Truncated = true
			break
		}
		app, err := st.service(ctx, s, tasks[s.ID])
		if err != nil {
			return rep, err
		}
		apps = append(apps, app)
		labels = append(labels, movein.LabelSet{App: app.ID, Labels: traefikLabels(set)})
	}
	for _, p := range peers {
		name := oldName(p)
		switch {
		case p.Labels["com.docker.swarm.service.id"] != "", p.Labels[LabelManaged] != "",
			strings.EqualFold(p.Labels["com.docker.compose.oneoff"], "true"):
			continue
		case slices.Contains(panelParts[rep.Kind], name):
			labels = append(labels, movein.LabelSet{App: panelApp, Labels: traefikLabels(p.Labels)})
			if name == "coolify" {
				if in, err := st.inspect(ctx, p.ID); err == nil {
					st.panelVersion(&rep, name, str(in.Config["Image"]))
				}
			}
			continue
		}
		if len(apps) >= lookMaxApps {
			rep.Truncated = true
			break
		}
		app, err := st.container(ctx, p)
		if errors.Is(err, dockerapi.ErrNotFound) {
			continue // removed while we looked
		} else if err != nil {
			return rep, err
		}
		apps = append(apps, app)
		labels = append(labels, movein.LabelSet{App: app.ID, Labels: traefikLabels(p.Labels)})
	}
	slices.SortFunc(apps, func(x, y lookApp) int { return strings.Compare(x.Name+x.ID, y.Name+y.ID) })
	uses(apps)

	st.proxy(ctx, &rep, byName, apps, labels)
	for _, x := range apps {
		rep.Apps = append(rep.Apps, x.App)
	}
	return rep, nil
}

// panelApp stands for the old panel's own parts where a rule leads to one.
const panelApp = "the-old-panel"

func oldName(p dockerapi.AdoptPeer) string {
	if len(p.Names) == 0 {
		return ""
	}
	return agent.CleanText(strings.TrimPrefix(p.Names[0], "/"), 128)
}

func (st *lookState) panelVersion(rep *movein.Report, name, image string) {
	if name != "dokploy" && name != "coolify" {
		return
	}
	image, _, _ = strings.Cut(image, "@")
	if i := strings.LastIndexByte(image, ':'); i > strings.LastIndexByte(image, '/') {
		rep.OldVersion = agent.CleanText(image[i+1:], 64)
	}
}

func (st *lookState) inspect(ctx context.Context, id string) (inspected, error) {
	body, err := st.a.Docker.AdoptInspect(ctx, id)
	if err != nil {
		return inspected{}, err
	}
	return parseInspect(body)
}

func (st *lookState) image(ctx context.Context, id string) (lookImage, error) {
	if i, ok := st.images[id]; ok {
		return i, nil
	}
	var out lookImage
	body, err := st.a.Docker.AdoptImage(ctx, id)
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
	case err != nil:
		return out, err
	default:
		var in struct {
			RepoDigests []string
			Size        int64
		}
		if err := json.Unmarshal(body, &in); err != nil {
			return out, errors.New("look: bad image answer")
		}
		out = lookImage{found: true, registries: len(in.RepoDigests) > 0, size: in.Size}
	}
	st.images[id] = out
	return out, nil
}

// fromImage fills what the image says.
func (st *lookState) fromImage(ctx context.Context, app *movein.App, imageID string) error {
	if strings.Contains(app.Image, "@sha256:") {
		app.FromRegistry = movein.Yes
	}
	if imageID == "" {
		return nil
	}
	img, err := st.image(ctx, imageID)
	if err != nil || !img.found {
		return err
	}
	app.ImageBytes = img.size
	switch {
	case app.FromRegistry == movein.Yes, !st.digest:
	case img.registries:
		app.FromRegistry = movein.Yes
	default:
		app.FromRegistry = movein.No
	}
	return nil
}

func (st *lookState) service(ctx context.Context, s dockerapi.SwarmService, task dockerapi.AdoptPeer) (lookApp, error) {
	spec := s.Spec.TaskTemplate.ContainerSpec
	created, _ := dockerapi.NormTime(s.CreatedAt)
	x := lookApp{App: movein.App{Kind: movein.OldService, ID: s.ID, Name: agent.CleanText(s.Spec.Name, 128), Created: created,
		Image: agent.CleanText(spec.Image, 256), Version: s.Version.Index, MemoryLimit: s.Spec.TaskTemplate.Resources.Limits.MemoryBytes,
		CapAdd: len(spec.CapabilityAdd) > 0, Placement: len(s.Spec.TaskTemplate.Placement.Constraints) > 0 || s.Spec.Mode.Global != nil}}
	if r := s.Spec.Mode.Replicated; r != nil && r.Replicas != nil {
		x.Copies = int(min(*r.Replicas, 1000))
	}
	if t := s.ServiceStatus; t != nil {
		x.Running = int(min(t.RunningTasks, 1000))
		if x.Copies == 0 {
			x.Copies = int(min(t.DesiredTasks, 1000))
		}
	}
	all := map[string]string{}
	maps.Copy(all, spec.Labels)
	maps.Copy(all, s.Spec.Labels)
	x.facts(all, spec.Env)
	for _, m := range spec.Mounts {
		x.mount(m.Type, m.Source, m.Target, m.ReadOnly)
	}
	// An image's own volumes stand only on the container.
	for _, m := range task.Mounts {
		if !slices.ContainsFunc(spec.Mounts, func(o struct {
			Type, Source, Target string
			ReadOnly             bool
		}) bool {
			return o.Target == m.Destination
		}) {
			x.mount(m.Type, cmpFirst(m.Name, m.Source), m.Destination, !m.RW)
		}
	}
	for _, n := range append(slices.Clone(s.Spec.TaskTemplate.Networks), s.Spec.Networks...) {
		x.network(cmpFirst(st.nets[n.Target], n.Target))
	}
	for _, p := range s.Endpoint.Ports {
		x.port(p.PublishedPort, p.TargetPort, p.Protocol)
	}
	x.HostNetwork = slices.Contains(x.Networks, "host")
	imageID := ""
	if task.ID != "" {
		in, err := st.inspect(ctx, task.ID)
		if err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
			return x, err
		}
		imageID = in.Image
	}
	return x, st.fromImage(ctx, &x.App, imageID)
}

func (st *lookState) container(ctx context.Context, p dockerapi.AdoptPeer) (lookApp, error) {
	in, err := st.inspect(ctx, p.ID)
	if err != nil {
		return lookApp{}, err
	}
	created, _ := dockerapi.NormTime(in.Created)
	host := in.HostConfig
	x := lookApp{App: movein.App{Kind: movein.OldContainer, ID: p.ID, Name: oldName(p), Created: created,
		Image: agent.CleanText(str(in.Config["Image"]), 256), Copies: 1, MemoryLimit: max(num(host["Memory"]), 0),
		Privileged: host["Privileged"] == true, Devices: len(list(host["Devices"])) > 0 || len(list(host["DeviceRequests"])) > 0,
		CapAdd: len(list(host["CapAdd"])) > 0, HostNetwork: str(host["NetworkMode"]) == "host"}}
	if p.State == "running" {
		x.Running = 1
	}
	var env []string
	for _, v := range list(in.Config["Env"]) {
		env = append(env, str(v))
	}
	x.facts(p.Labels, env)
	for _, m := range in.Mounts {
		x.mount(m.Type, cmpFirst(m.Name, m.Source), m.Destination, !m.RW)
	}
	for name := range in.Settings.Networks {
		x.network(agent.CleanText(name, 128))
	}
	slices.Sort(x.Networks)
	bindings, _ := host["PortBindings"].(map[string]any)
	for _, key := range slices.Sorted(maps.Keys(bindings)) {
		target, proto := splitPort(key)
		for _, b := range list(bindings[key]) {
			m, _ := b.(map[string]any)
			x.port(atoiPort(str(m["HostPort"])), target, proto)
		}
	}
	return x, st.fromImage(ctx, &x.App, in.Image)
}

func list(v any) []any { l, _ := v.([]any); return l }

func cmpFirst(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func splitPort(key string) (int, string) {
	n, proto, _ := strings.Cut(key, "/")
	return atoiPort(n), proto
}

func atoiPort(s string) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' || n > 65535 {
			return 0
		}
		n = n*10 + int(c-'0')
	}
	if n > 65535 {
		return 0
	}
	return n
}

// facts fills the labels of the fixed list and the names of the variables.
func (x *lookApp) facts(labels map[string]string, env []string) {
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if !slices.ContainsFunc(shownLabels, func(s string) bool { return k == s || strings.HasSuffix(s, ".") && strings.HasPrefix(k, s) }) || len(x.Labels) >= lookMaxNames {
			x.OtherLabels++
			continue
		}
		if x.Labels == nil {
			x.Labels = map[string]string{}
		}
		x.Labels[agent.CleanText(k, 128)] = agent.CleanText(labels[k], 256)
	}
	x.Project = agent.CleanText(cmpFirst(labels["dokploy.project"], labels["coolify.projectName"]), 128)
	x.Stack = agent.CleanText(cmpFirst(labels["com.docker.compose.project"], labels["com.docker.stack.namespace"]), 128)
	x.compose = agent.CleanText(labels["com.docker.compose.service"], 128)
	for _, v := range env {
		name, value, ok := strings.Cut(v, "=")
		if !ok {
			continue
		}
		x.values = append(x.values, value)
		if len(x.EnvNames) < lookMaxNames {
			x.EnvNames = append(x.EnvNames, agent.CleanText(name, 128))
		}
	}
}

func (x *lookApp) mount(kind, source, target string, readOnly bool) {
	if kind != "volume" && kind != "bind" || len(x.Mounts) >= lookMaxNames {
		return
	}
	source, target = agent.CleanText(source, 512), agent.CleanText(target, 512)
	x.DockerSocket = x.DockerSocket || kind == "bind" && (source == "/var/run/docker.sock" || source == "/run/docker.sock")
	x.Mounts = append(x.Mounts, movein.Mount{Type: kind, Source: source, Target: target, ReadOnly: readOnly, Bytes: -1})
}

func (x *lookApp) network(name string) {
	if len(x.Networks) < lookMaxNames && !slices.Contains(x.Networks, name) {
		x.Networks = append(x.Networks, name)
	}
}

func (x *lookApp) port(published, target int, proto string) {
	p := movein.Port{Published: published, Target: target, Proto: agent.CleanText(proto, 8)}
	if published > 0 && len(x.Ports) < lookMaxNames && !slices.Contains(x.Ports, p) {
		x.Ports = append(x.Ports, p)
	}
}

// uses names, for each app, the apps a variable of it names as a host: by their name, and
// inside one Compose project by the service's name too.
func uses(apps []lookApp) {
	for i := range apps {
		var names []string
		of := map[string]string{}
		for j, o := range apps {
			if i == j {
				continue
			}
			names, of[o.Name] = append(names, o.Name), o.Name
			if o.compose != "" && o.Stack != "" && o.Stack == apps[i].Stack {
				names, of[o.compose] = append(names, o.compose), o.Name
			}
		}
		var found []string
		for _, n := range movein.Links(apps[i].values, names) {
			if !slices.Contains(found, of[n]) {
				found = append(found, of[n])
			}
		}
		slices.Sort(found)
		apps[i].Uses = found
	}
}

func traefikLabels(all map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range all {
		if strings.HasPrefix(strings.ToLower(k), "traefik.") {
			out[k] = v
		}
	}
	return out
}

// proxyFiles is what was read of the old proxy's folder.
type proxyFiles struct {
	static   []byte
	files    map[string][]byte
	unread   bool
	everyone bool // a file that every user of the server may read
}

// proxy reads the old proxy's rules and puts hosts and who can read them into the report.
// What goes wrong leaves the report incomplete: it says nothing of why, for an error could
// quote the file.
func (st *lookState) proxy(ctx context.Context, rep *movein.Report, byName map[string]dockerapi.AdoptPeer, apps []lookApp, labels []movein.LabelSet) {
	p := movein.Proxy{Labels: labels, Unread: true}
	var container inspected
	var name, dir, folder string
	switch st.kind {
	case kindDokploy:
		name, dir, folder = "dokploy-traefik", policy.DokployProxyDir, policy.DokployProxyDir+"/dynamic"
	case kindCoolify:
		name, dir, folder = "coolify-proxy", policy.CoolifyProxyDir, "/traefik/dynamic"
	}
	if id := byName[name].ID; id != "" {
		var err error
		container, err = st.inspect(ctx, id)
		if err != nil {
			slog.Warn("look: the old proxy's container could not be read")
		}
	}
	var everyone bool
	if dir != "" {
		f := st.readFolder(ctx, dir)
		p.Static, p.Files, p.Unread, everyone = f.static, f.files, f.unread, f.everyone
		if st.kind == kindCoolify {
			p.Static = nil
			if container.Config != nil {
				var args []string
				for _, v := range list(container.Config["Cmd"]) {
					args = append(args, str(v))
				}
				p.Static = movein.StaticFromArgs(args)
			}
		}
		// Rules from another folder than the one read are not seen.
		if d := movein.FileFolder(p.Static); d != "" && d != folder {
			p.Unread = true
		}
	}
	var rules movein.Rules
	func() {
		defer func() {
			if recover() != nil { // a hostile file must not end the panel
				rules = movein.Rules{}
			}
		}()
		rules = movein.ReadRules(p)
	}()
	rep.ProxyRead = rules.Complete
	bindings, _ := container.HostConfig["PortBindings"].(map[string]any)
	// An entry point is public by the port inside the container. A proxy that publishes it
	// on one address only (a VPN's, say) is not open to everybody, so nothing is read as open.
	for _, b := range list(bindings["443/tcp"]) {
		m, _ := b.(map[string]any)
		if ip := str(m["HostIp"]); str(m["HostPort"]) == "443" && (ip == "" || ip == "0.0.0.0" || ip == "::") {
			rep.ProxyPort = 443
		}
	}
	// An app that was left out has its rules left out too.
	rep.ProxyRead = rep.ProxyRead && rep.ProxyPort != 0 && !rep.Truncated
	ids := map[string]string{}
	for _, x := range apps {
		if x.compose != "" {
			if _, dup := ids[x.compose]; dup {
				ids[x.compose] = ""
			} else {
				ids[x.compose] = x.ID
			}
		}
	}
	for _, x := range apps {
		ids[x.Name] = x.ID
	}
	for _, h := range rules.Hosts {
		if h.Source == movein.SourceFiles {
			if slices.Contains(panelParts[st.kind], h.App) {
				continue
			}
			h.App = ids[h.App]
		}
		if h.App == panelApp {
			continue
		}
		h.Name, h.Path = agent.CleanText(h.Name, 253), agent.CleanText(h.Path, 200)
		rep.Hosts = append(rep.Hosts, h)
	}
	published := false
	for _, b := range list(bindings["8080/tcp"]) {
		m, _ := b.(map[string]any)
		published = published || !strings.HasPrefix(str(m["HostIp"]), "127.") && str(m["HostIp"]) != "::1"
	}
	switch {
	case rules.APIOpen == movein.Yes && published:
		rep.Readers = movein.ReadersPort
	case rules.APIOpen == movein.Yes:
		rep.Readers = movein.ReadersApps
	case everyone:
		rep.Readers = movein.ReadersUsers
	case rules.APIOpen == movein.No && rules.Complete:
		rep.Readers = movein.ReadersClosed
	}
}

// readFolder reads the folder of the old proxy through a helper that is never started. It
// keeps the YAML of the static file and of the dynamic folder; every other entry's bytes
// pass by and are dropped.
func (st *lookState) readFolder(ctx context.Context, dir string) proxyFiles {
	bad := proxyFiles{unread: true}
	ctx, cancel := context.WithTimeout(ctx, lookReadBound)
	defer cancel()
	id, target, err := st.a.lookHelper(ctx, dir)
	if id != "" {
		defer func() {
			rm, stop := context.WithTimeout(context.WithoutCancel(ctx), copyCleanupBound)
			defer stop()
			if err := st.a.Docker.ContainerRemove(rm, id); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				slog.Warn("look: the helper could not be removed; the next look tries again")
			}
		}()
	}
	if err != nil {
		return bad
	}
	r, err := st.a.Docker.ArchiveGet(ctx, id, target)
	if err != nil {
		return bad
	}
	defer r.Close()
	return readProxyTar(r)
}

// readProxyTar reads the archive of the proxy's folder: its entries stand under one folder
// of any name.
func readProxyTar(r io.Reader) proxyFiles {
	out := proxyFiles{files: map[string][]byte{}}
	limited := &io.LimitedReader{R: r, N: lookMaxStream + 1}
	t := tar.NewReader(limited)
	kept := 0
	open := map[string]bool{"": true} // folders every user may enter
	for {
		h, err := t.Next()
		if err == io.EOF && limited.N > 0 {
			return out
		}
		if err != nil {
			out.unread = true
			return out
		}
		_, name, _ := strings.Cut(strings.TrimSuffix(h.Name, "/"), "/")
		parent := path.Dir(name)
		if parent == "." {
			parent = ""
		}
		if h.Typeflag == tar.TypeDir {
			open[name] = name == "" || open[parent] && h.Mode&0o001 != 0
			continue
		}
		dynamic := strings.HasPrefix(name, "dynamic/")
		ext := strings.ToLower(path.Ext(name))
		yaml := ext == ".yml" || ext == ".yaml"
		if h.Typeflag == tar.TypeReg && (yaml || path.Base(name) == "acme.json") && h.Mode&0o004 != 0 && open[parent] {
			out.everyone = true
		}
		switch {
		case name != "traefik.yml" && !dynamic:
			continue
		case h.Typeflag != tar.TypeReg || ext == ".toml":
			out.unread = true
			continue
		case !yaml:
			continue
		}
		if len(out.files) >= movein.MaxProxyFiles || h.Size > int64(movein.MaxProxyBytes-kept) {
			out.unread = true
			continue
		}
		b, err := io.ReadAll(io.LimitReader(t, h.Size))
		if err != nil {
			out.unread = true
			return out
		}
		kept += len(b)
		if dynamic {
			out.files[name] = b
		} else {
			out.static = b
		}
	}
}

// lookHelper creates the never-started container through which the folder is read, and
// removes one that an earlier look left.
func (a *adopter) lookHelper(ctx context.Context, dir string) (id, target string, err error) {
	peers, err := a.Docker.AdoptPeers(ctx)
	if err != nil {
		return "", "", err
	}
	for _, p := range peers {
		if p.Labels[policy.LabelMoveLook] != "" && p.Labels[LabelInstance] == a.Instance {
			if err := a.Docker.ContainerRemove(ctx, p.ID); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
				return "", "", err
			}
		}
	}
	img, err := (&handlers{Deps: Deps{Docker: a.Docker}}).helperImage(ctx, "")
	if err != nil {
		return "", "", err
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", err
	}
	nonce := hex.EncodeToString(b[:])
	target = "/sd-look-" + nonce
	spec := dockerapi.CreateSpec{
		Image:  img,
		Cmd:    []string{policy.VolumeHelperCmd},
		Labels: map[string]string{LabelManaged: "1", LabelInstance: a.Instance, policy.LabelMoveLook: "1"},
		HostConfig: dockerapi.HostConfig{
			RestartPolicy: dockerapi.RestartPolicy{Name: "no"},
			LogConfig:     dockerapi.LogConfig{Type: "none", Config: map[string]string{}},
			NetworkMode:   "none", PidsLimit: policy.PidsLimit,
			Mounts:      []dockerapi.Mount{{Type: "bind", Source: dir, Target: target, ReadOnly: true}},
			SecurityOpt: []string{"no-new-privileges:true"}, CapDrop: []string{"ALL"},
		},
		NetworkingConfig: dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointConfig{}},
	}
	exp := policy.MoveLookExpect{Instance: a.Instance, ImageID: img, Source: dir, Target: target}
	id, err = a.Docker.ContainerCreate(ctx, "sd-"+a.Instance[:8]+"-look-"+nonce, spec, func(body []byte) error {
		return policy.CheckMoveLookHelper(body, exp)
	})
	return id, target, err
}

// OldLook is what another panel runs on this server. The agent's text is cleaned there; the
// bounds are held again here.
func (c *Client) OldLook(ctx context.Context) (movein.Report, error) {
	var r movein.Report
	if err := c.call(ctx, agent.OpOldLook, struct{}{}, &r, nil); err != nil {
		return movein.Report{}, err
	}
	if len(r.Apps) > lookMaxApps {
		return movein.Report{}, bad(agent.OpOldLook, "number of apps")
	}
	return r, nil
}
