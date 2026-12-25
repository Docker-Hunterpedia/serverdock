package dockerview

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Facts are what the control plane's own database says (D6): the install id, the
// services and projects by id, the images ServerDock pulled, and which services use each.
type Facts struct {
	Install  string
	Services map[int64]ServiceLink
	Projects map[int64]string
	Managed  map[string]string  // managed_images: image id -> ref
	ImageSvc map[string][]int64 // image id -> service ids (the deploys_image index)
	// An adoption keeps the old containers and their volumes until it is returned or closed
	// (plan 0044, D5). By full container id and by volume name.
	Adopting, AdoptingVolumes map[string]bool
}

const adoptingSQL = ` JOIN adoptions a ON a.id = x.adoption_id WHERE a.state NOT IN ('returned', 'closed')`

// loadAdopting reads what adoptions keep. A read that fails is an error: nothing is judged
// without it.
func loadAdopting(ctx context.Context, db *store.Store, query string) (map[string]bool, error) {
	rows, err := db.R.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out[s] = true
	}
	return out, rows.Err()
}

func adoptingContainers(ctx context.Context, db *store.Store) (map[string]bool, error) {
	return loadAdopting(ctx, db, `SELECT x.container_id FROM adoption_containers x`+adoptingSQL)
}

func adoptingVolumes(ctx context.Context, db *store.Store) (map[string]bool, error) {
	return loadAdopting(ctx, db, `SELECT x.source FROM adoption_mounts x`+adoptingSQL+` AND x.kind = 'volume'`)
}

// maxLinks is how many services one image names.
const maxLinks = 3

// loadFacts reads the database. managed is deploy.ManagedImages, the one query of that table,
// and for an enrolled server the images its deploys ran (deployedOn). Only that server's
// apps are read.
func loadFacts(ctx context.Context, db *store.Store, install string, managed func(context.Context) (map[string]string, error), server string) (Facts, error) {
	f := Facts{Install: install, Services: map[int64]ServiceLink{}, Projects: map[int64]string{}, ImageSvc: map[string][]int64{}}
	var err error
	if f.Managed, err = managed(ctx); err != nil {
		return f, err
	}
	rows, err := db.R.QueryContext(ctx, `SELECT s.id, p.id, p.name, s.name FROM services s JOIN projects p ON p.id = s.project_id
		WHERE COALESCE(p.server_name, '') = ?1 COLLATE NOCASE OR ?1 = ''`, server)
	if err != nil {
		return f, err
	}
	for rows.Next() {
		var sid, pid int64
		var pn, sn string
		if rows.Scan(&sid, &pid, &pn, &sn) == nil {
			f.Services[sid] = ServiceLink{Project: pn, Service: sn}
			f.Projects[pid] = pn
		}
	}
	if err := rows.Close(); err != nil {
		return f, err
	}
	rows, err = db.R.QueryContext(ctx, `SELECT image_id, service_id FROM deploys WHERE image_id IS NOT NULL
		AND (COALESCE(server_name, '') = ?1 COLLATE NOCASE OR ?1 = '') GROUP BY image_id, service_id`, server)
	if err != nil {
		return f, err
	}
	for rows.Next() {
		var img string
		var sid int64
		if rows.Scan(&img, &sid) == nil {
			if _, ok := f.Managed[img]; ok {
				f.ImageSvc[img] = append(f.ImageSvc[img], sid)
			}
		}
	}
	if err := rows.Close(); err != nil {
		return f, err
	}
	if f.Adopting, err = adoptingContainers(ctx, db); err != nil {
		return f, err
	}
	f.AdoptingVolumes, err = adoptingVolumes(ctx, db)
	return f, err
}

// deployedOn is the images that deploys on an enrolled server ran: ServerDock's there, like
// the ones managed_images names on this server.
func deployedOn(ctx context.Context, db *store.Store, server string) (map[string]string, error) {
	rows, err := db.R.QueryContext(ctx, `SELECT DISTINCT image_id FROM deploys WHERE image_id IS NOT NULL AND server_name = ? COLLATE NOCASE`, server)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = ""
	}
	return out, rows.Err()
}

// with adds what an enrolled server's agent says it brought (absent for this server).
func (f Facts) with(inv agentops.InventoryResult) Facts {
	for _, id := range inv.OwnImages {
		if _, ok := f.Managed[id]; !ok {
			f.Managed[id] = ""
		}
	}
	return f
}

// snapshot is one reading, classified. The inventory, the clean-up counts and the previews
// all go through its rules, so they cannot disagree.
type snapshot struct {
	inv agentops.InventoryResult
	f   Facts

	// usersUnknown: the container list was cut or failed, or a container's lists were cut:
	// no "used by" can be trusted.
	usersUnknown bool
	imageUsers   map[string][]string // image id -> container names
	volumeUsers  map[string][]string
	netUsers     map[string][]string // network id -> container names

	builderImage string // the BuildKit container's image id
}

// netNameKey is the key of the by-name index of netUsers (a name cannot be mistaken for an id).
func netNameKey(name string) string { return "name:" + name }

// netUsersOf: the containers attached to a network, found by its id or its name.
func (s *snapshot) netUsersOf(n dockerapi.InvNetwork) []string {
	var out []string
	seen := map[string]bool{}
	for _, k := range []string{n.ID, netNameKey(n.Name)} {
		for _, c := range s.netUsers[k] {
			if !seen[c] {
				seen[c] = true
				out = append(out, c)
			}
		}
	}
	return out
}

func newSnapshot(inv agentops.InventoryResult, f Facts) *snapshot {
	s := &snapshot{inv: inv, f: f, imageUsers: map[string][]string{}, volumeUsers: map[string][]string{}, netUsers: map[string][]string{}}
	s.usersUnknown = inv.Containers.Truncated || inv.Containers.Failed
	for _, c := range inv.Containers.Items {
		if c.VolumesMore > 0 || c.NetworksMore > 0 {
			s.usersUnknown = true
		}
		// Containers in every state count as users: a stopped container keeps its image,
		// volumes and networks.
		s.imageUsers[c.ImageID] = append(s.imageUsers[c.ImageID], c.Name)
		for _, v := range c.Volumes {
			s.volumeUsers[v] = append(s.volumeUsers[v], c.Name)
		}
		for _, n := range c.Networks {
			// By id, and by name too: a network entry can carry an empty or an odd id.
			if n.ID != "" {
				s.netUsers[n.ID] = append(s.netUsers[n.ID], c.Name)
			}
			s.netUsers[netNameKey(n.Name)] = append(s.netUsers[netNameKey(n.Name)], c.Name)
		}
		if c.SD.Labels[build.LabelBuilder] == f.Install && f.Install != "" {
			s.builderImage = c.ImageID
		}
	}
	return s
}

// sdOwner works out whose an object with these facts is, before any name rule. owned is
// true for this install's; class is "" when the object carries no serverdock.* key at all.
func (s *snapshot) sdClass(sd dockerapi.SDFacts) (class string, labels map[string]string) {
	switch {
	case !sd.Any:
		return "", nil
	case sd.Dropped:
		return ClassOtherInstall, nil
	}
	if b, ok := sd.Labels[build.LabelBuilder]; ok {
		if b == s.f.Install && s.f.Install != "" {
			return ClassBuilder, sd.Labels
		}
		return ClassOtherInstall, nil
	}
	// The Cloudflare tunnel's container and network carry their own label (plan 0041).
	if i, ok := sd.Labels["serverdock.tunnel"]; ok && i == s.f.Install && s.f.Install != "" {
		return ClassServerDock, sd.Labels
	}
	if i, ok := sd.Labels[policy.LabelInstance]; ok && i == s.f.Install && s.f.Install != "" {
		return ClassServerDock, sd.Labels
	}
	return ClassOtherInstall, nil
}

func (s *snapshot) serviceOf(labels map[string]string) (ManagedOut, bool) {
	v, ok := labels[policy.LabelService]
	if !ok {
		return ManagedOut{Class: ClassServerDock}, true
	}
	id, err := strconv.ParseInt(v, 10, 64)
	l, found := s.f.Services[id]
	if err != nil || !found {
		return ManagedOut{Class: ClassOrphan}, false
	}
	return ManagedOut{Class: ClassServerDock, Links: []ServiceLink{l}}, true
}

func (s *snapshot) classContainer(c dockerapi.InvContainer) ManagedOut {
	cl, labels := s.sdClass(c.SD)
	switch cl {
	case "":
		return ManagedOut{Class: ClassForeign}
	case ClassServerDock:
		m, _ := s.serviceOf(labels)
		return m
	}
	return ManagedOut{Class: cl}
}

func (s *snapshot) classVolume(v dockerapi.InvVolume) ManagedOut {
	if build.IsCacheVolume(v.Name, s.f.Install) && v.SD.Labels[build.LabelBuilder] == s.f.Install && s.f.Install != "" {
		return ManagedOut{Class: ClassBuilder}
	}
	cl, labels := s.sdClass(v.SD)
	switch cl {
	case "":
		return ManagedOut{Class: ClassForeign}
	case ClassServerDock:
		m, _ := s.serviceOf(labels)
		return m
	}
	return ManagedOut{Class: cl}
}

// dockerOwn are the networks Docker creates itself.
var dockerOwn = map[string]bool{"bridge": true, "host": true, "none": true, "ingress": true, "docker_gwbridge": true}

func (s *snapshot) classNetwork(n dockerapi.InvNetwork) ManagedOut {
	if dockerOwn[n.Name] && !n.SD.Any {
		return ManagedOut{Class: ClassDocker}
	}
	cl, labels := s.sdClass(n.SD)
	switch cl {
	case "":
		return ManagedOut{Class: ClassForeign}
	case ClassServerDock:
		if p, ok := labels[policy.LabelProject]; ok {
			if id, err := strconv.ParseInt(p, 10, 64); err == nil {
				if name, ok := s.f.Projects[id]; ok {
					return ManagedOut{Class: ClassServerDock, Project: name}
				}
			}
			return ManagedOut{Class: ClassServerDock}
		}
		m, _ := s.serviceOf(labels)
		return m
	}
	return ManagedOut{Class: cl}
}

func buildKitTag() string {
	t, _, _ := strings.Cut(build.BuildKitImage, "@")
	return t
}

func (s *snapshot) classImage(im dockerapi.InvImage) ManagedOut {
	if _, ok := s.f.Managed[im.ID]; ok {
		ids := append([]int64(nil), s.f.ImageSvc[im.ID]...)
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		out := ManagedOut{Class: ClassServerDock}
		for _, id := range ids {
			if l, ok := s.f.Services[id]; ok {
				if len(out.Links) < maxLinks {
					out.Links = append(out.Links, l)
				} else {
					out.More++
				}
			}
		}
		return out
	}
	if s.builderImage != "" && im.ID == s.builderImage {
		return ManagedOut{Class: ClassBuilder}
	}
	for _, t := range im.Tags {
		if t == buildKitTag() {
			return ManagedOut{Class: ClassBuilder}
		}
		if strings.HasPrefix(t, build.ImageHost+"/") {
			return ManagedOut{Class: ClassServerDock}
		}
	}
	if im.SD.Any {
		return ManagedOut{Class: ClassOtherInstall}
	}
	return ManagedOut{Class: ClassForeign}
}

// usersOf makes the "used by" line: at most 5 names.
func (s *snapshot) usersOf(m map[string][]string, key string) UsersOut {
	if s.usersUnknown {
		return UsersOut{Known: false, Names: []string{}}
	}
	// Never nil: an unused object must encode as "names": [] (null crashed the Docker pages).
	names := append([]string{}, m[key]...)
	sort.Strings(names)
	u := UsersOut{Known: true, Names: names}
	if len(names) > 5 {
		u.Names, u.More = names[:5], len(names)-5
	}
	return u
}

// ---- the prune rules (D8): one place, used by the counts and by the previews ----

var stoppedStates = map[string]bool{"exited": true, "created": true, "dead": true}

// containerEligible: not ServerDock's, and stopped.
func (s *snapshot) containerEligible(c dockerapi.InvContainer) bool {
	return s.classContainer(c).Class == ClassForeign && stoppedStates[c.State] && !s.f.Adopting[c.ID]
}

// volumeStructural: not ServerDock's, the local driver and a creation time. Whether
// anything mounts it is a separate question.
func (s *snapshot) volumeStructural(v dockerapi.InvVolume) bool {
	return s.classVolume(v).Class == ClassForeign && v.Driver == "local" && v.CreatedAt != "" && !s.f.AdoptingVolumes[v.Name]
}

func volumeNotOffered(v dockerapi.InvVolume) string {
	switch {
	case v.Driver != "local":
		return "driver " + v.Driver
	case v.CreatedAt == "":
		return "no creation time"
	}
	return ""
}

// imageStructural: not ServerDock's. Whether a container uses it is a separate question.
func (s *snapshot) imageStructural(im dockerapi.InvImage) bool {
	return s.classImage(im).Class == ClassForeign
}

// networkStructural: not ServerDock's and not Docker's own.
func (s *snapshot) networkStructural(n dockerapi.InvNetwork) bool {
	return s.classNetwork(n).Class == ClassForeign && n.Scope != "swarm"
}

// Candidate counts for the clean-up bar. nil means unknown.
func (s *snapshot) counts() CleanupCounts {
	var c CleanupCounts
	if !s.inv.Containers.Failed {
		n := 0
		for _, x := range s.inv.Containers.Items {
			if s.containerEligible(x) {
				n++
			}
		}
		// A cut list may hide more stopped containers: the count is a lower bound, shown as
		// unknown.
		if !s.inv.Containers.Truncated {
			c.Containers = &n
		}
	}
	if s.usersUnknown {
		return c
	}
	if !s.inv.Images.Failed && !s.inv.Images.Truncated {
		n := 0
		for _, x := range s.inv.Images.Items {
			if s.imageStructural(x) && len(s.imageUsers[x.ID]) == 0 {
				n++
			}
		}
		c.Images = &n
	}
	if !s.inv.Volumes.Failed && !s.inv.Volumes.Truncated {
		n := 0
		for _, x := range s.inv.Volumes.Items {
			if s.volumeStructural(x) && len(s.volumeUsers[x.Name]) == 0 {
				n++
			}
		}
		c.Volumes = &n
	}
	if !s.inv.Networks.Failed && !s.inv.Networks.Truncated {
		n := 0
		for _, x := range s.inv.Networks.Items {
			if s.networkStructural(x) && len(s.netUsersOf(x)) == 0 {
				n++
			}
		}
		c.Networks = &n
	}
	return c
}

func isAnonymousVolume(name string) bool {
	if len(name) != 64 {
		return false
	}
	for i := 0; i < 64; i++ {
		if c := name[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// out builds the page's answer.
func (s *snapshot) out(at time.Time) InventoryOut {
	o := InventoryOut{SampledAt: at.UTC(), Cleanup: s.counts(),
		Containers: []ContainerOut{}, Images: []ImageOut{}, Volumes: []VolumeOut{}, Networks: []NetworkOut{},
		ContainersInfo: ListInfo{Total: s.inv.Containers.Total, Truncated: s.inv.Containers.Truncated, Failed: s.inv.Containers.Failed},
		ImagesInfo:     ListInfo{Total: s.inv.Images.Total, Truncated: s.inv.Images.Truncated, Failed: s.inv.Images.Failed},
		VolumesInfo:    ListInfo{Total: s.inv.Volumes.Total, Truncated: s.inv.Volumes.Truncated, Failed: s.inv.Volumes.Failed},
		NetworksInfo:   ListInfo{Total: s.inv.Networks.Total, Truncated: s.inv.Networks.Truncated, Failed: s.inv.Networks.Failed}}
	for _, c := range s.inv.Containers.Items {
		co := ContainerOut{ID: c.ID, Name: c.Name, Image: c.Image, State: c.State, Status: c.Status, Created: time.Unix(c.Created, 0).UTC(),
			Ports: []PortOut{}, PortsMore: c.PortsMore, Compose: c.Compose.Project, ComposeSv: c.Compose.Service, Managed: s.classContainer(c)}
		for _, p := range c.Ports {
			co.Ports = append(co.Ports, PortOut{IP: p.IP, Public: p.Public, Private: p.Private, Type: p.Type})
		}
		o.Containers = append(o.Containers, co)
	}
	for _, im := range s.inv.Images.Items {
		io := ImageOut{ID: im.ID, Tags: im.Tags, TagsMore: im.TagsMore, Size: im.Size, Created: time.Unix(im.Created, 0).UTC(),
			UsedBy: s.usersOf(s.imageUsers, im.ID), Managed: s.classImage(im)}
		if io.Tags == nil {
			io.Tags = []string{}
		}
		if im.SharedSize >= 0 {
			v := im.SharedSize
			io.SharedSize = &v
		}
		o.Images = append(o.Images, io)
	}
	for _, v := range s.inv.Volumes.Items {
		o.Volumes = append(o.Volumes, VolumeOut{Name: v.Name, Driver: v.Driver, Anonymous: isAnonymousVolume(v.Name),
			UsedBy: s.usersOf(s.volumeUsers, v.Name), Managed: s.classVolume(v), NotOffered: s.notOffered(v)})
	}
	for _, n := range s.inv.Networks.Items {
		o.Networks = append(o.Networks, NetworkOut{ID: n.ID, Name: n.Name, Driver: n.Driver, Scope: n.Scope, Internal: n.Internal,
			UsedBy: s.usersOf(map[string][]string{n.ID: s.netUsersOf(n)}, n.ID), Managed: s.classNetwork(n)})
	}
	return o
}

// notOffered is set only for a volume that would otherwise be a candidate.
func (s *snapshot) notOffered(v dockerapi.InvVolume) string {
	if s.classVolume(v).Class != ClassForeign {
		return ""
	}
	if s.f.AdoptingVolumes[v.Name] {
		return "an adoption keeps it"
	}
	return volumeNotOffered(v)
}
