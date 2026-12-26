package dockerapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0022 D4 and D5: four streaming list calls for the Docker page. Each list is read
// one element at a time into a minimal struct. The structs have NO field for what must
// never be read (environment, command, labels outside the allowlist, volume options and
// mountpoints, bind sources, image config): "never read", not "redacted afterwards".

// The row caps of one list. Docker returns containers and images newest first, so a cut
// keeps the newest.
const (
	// InvMaxContainers is 500, not the plan's 1,000: at maximum-length text one container is
	// about 4.3 KB, so 1,000 of them are 4.2 MiB alone (measured, SD_MEASURE), over the 4 MiB
	// result cap. Plan 0022 D4 says to lower the caps then; the page shows the real total.
	InvMaxContainers = 500
	// Images and volumes are 500 as well: the cached classified answer at the caps was
	// 2.44 MiB with 1,000 of each, over the 2 MiB target (plan 0022 D4 lowers them first).
	InvMaxImages   = 500
	InvMaxVolumes  = 500
	InvMaxNetworks = 250

	// Display caps per object.
	InvMaxTags    = 4
	InvMaxPorts   = 8
	InvMaxJoin    = 8 // volume names and networks of one container
	invMaxBody    = 16 << 20
	invNameText   = 128
	invImageText  = 256
	invStatusText = 64
	invComposeVal = 128
)

// InvalidHostPrefix is the registry host of images ServerDock builds (build.ImageHost).
const InvalidHostPrefix = "serverdock.invalid/"

// SDFacts is what the control plane needs to classify an object. The labels are used
// inside the control plane and never sent to the browser.
type SDFacts struct {
	Any     bool              `json:"any,omitempty" doc:"the object carries a key in the serverdock.* namespace, in any case, computed before anything is dropped"`
	Dropped bool              `json:"dropped,omitempty" doc:"a serverdock.* label was not kept (too many, too long, or not clean text)"`
	Labels  map[string]string `json:"labels,omitempty"`
}

func sdFacts(in map[string]string) SDFacts {
	var f SDFacts
	for k := range in {
		if policy.IsReservedLabelKey(k) {
			f.Any = true
			break
		}
	}
	if !f.Any {
		return f
	}
	f.Labels, f.Dropped = ourLabels(in)
	// A key that is in the namespace only by case folding is not kept by ourLabels: the
	// object must not look like ours.
	n := 0
	for k := range in {
		if policy.IsReservedLabelKey(k) {
			n++
		}
	}
	if n != len(f.Labels) {
		f.Dropped = true
	}
	if len(f.Labels) == 0 {
		f.Labels = nil
	}
	return f
}

// ComposeInfo is the allowlist of container labels the page shows.
type ComposeInfo struct {
	Project string `json:"project,omitempty"`
	Service string `json:"service,omitempty"`
	OneOff  bool   `json:"one_off,omitempty"`
}

// InvPort is a published port.
type InvPort struct {
	IP      string `json:"ip,omitempty"`
	Private int    `json:"private"`
	Public  int    `json:"public"`
	Type    string `json:"type"`
}

// InvNet is a network a container is attached to.
type InvNet struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// InvContainer is one container of the list.
type InvContainer struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Image        string      `json:"image"`
	ImageID      string      `json:"image_id"`
	State        string      `json:"state"`
	Status       string      `json:"status"`
	Created      int64       `json:"created"`
	SizeRw       int64       `json:"size_rw"`
	Ports        []InvPort   `json:"ports"`
	PortsMore    int         `json:"ports_more,omitempty"`
	Compose      ComposeInfo `json:"compose"`
	SD           SDFacts     `json:"sd"`
	Volumes      []string    `json:"volumes"`
	VolumesMore  int         `json:"volumes_more,omitempty"`
	Networks     []InvNet    `json:"networks"`
	NetworksMore int         `json:"networks_more,omitempty"`
}

// InvImage is one image of the list.
type InvImage struct {
	ID         string   `json:"id"`
	Tags       []string `json:"tags"`
	TagsMore   int      `json:"tags_more,omitempty"`
	TagsSHA    string   `json:"tags_sha256" doc:"SHA-256 of the full tag list, sorted and joined by newline"`
	Digests    int      `json:"digests"`
	Size       int64    `json:"size"`
	SharedSize int64    `json:"shared_size" doc:"-1 when Docker does not say"`
	Created    int64    `json:"created"`
	SD         SDFacts  `json:"sd"`
}

// InvVolume is one volume of the list. Never its options or mountpoint.
type InvVolume struct {
	Name      string  `json:"name"`
	Driver    string  `json:"driver"`
	CreatedAt string  `json:"created_at,omitempty"`
	Scope     string  `json:"scope,omitempty"`
	SD        SDFacts `json:"sd"`
}

// InvNetwork is one network of the list.
type InvNetwork struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Driver   string  `json:"driver"`
	Scope    string  `json:"scope,omitempty"`
	Internal bool    `json:"internal,omitempty"`
	Created  string  `json:"created,omitempty"`
	SD       SDFacts `json:"sd"`
}

// TagsHash is the lowercase hex SHA-256 of a tag list, sorted and joined by newline. The
// untagged image hashes the empty string. Docker's "<none>:<none>" placeholder is not a
// tag. The preview and the removal re-check both call this one function.
func TagsHash(tags []string) string {
	t := make([]string, 0, len(tags))
	for _, x := range tags {
		if x != "<none>:<none>" && x != "" {
			t = append(t, x)
		}
	}
	sort.Strings(t)
	h := sha256.Sum256([]byte(strings.Join(t, "\n")))
	return hex.EncodeToString(h[:])
}

func realTags(tags []string) []string {
	out := make([]string, 0, len(tags))
	for _, x := range tags {
		if x != "<none>:<none>" && x != "" {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// NormTime parses an RFC 3339 time and returns it in UTC with nanoseconds, the one
// form of a fingerprint. ok is false for anything else.
func NormTime(s string) (string, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil || t.Year() < 1 {
		return "", false
	}
	return t.UTC().Format(time.RFC3339Nano), true
}

// UnixTime is NormTime's form for a unix-seconds creation time.
func UnixTime(sec int64) string {
	return time.Unix(sec, 0).UTC().Format(time.RFC3339Nano)
}

func limitBody(r io.Reader) io.Reader { return io.LimitReader(r, invMaxBody) }

// streamList opens path and calls fn with a decoder positioned on the body, which is
// capped at invMaxBody.
func (c *Client) streamList(ctx context.Context, path string, fn func(dec *json.Decoder) error) error {
	cctx, cancel := context.WithTimeout(ctx, c.short)
	defer cancel()
	resp, err := c.streamWith(cctx, http.MethodGet, path, nil, nil, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return fn(json.NewDecoder(limitBody(resp.Body)))
}

// InvList is a capped list: the kept rows, how many Docker listed, and whether the cap
// cut it.
type InvList[T any] struct {
	Items     []T  `json:"items"`
	Total     int  `json:"total"`
	Truncated bool `json:"truncated,omitempty"`
	// Failed: the list could not be read (set by the agent op, never by the decoder). The
	// page says "unknown" for it and still shows the other lists.
	Failed bool `json:"failed,omitempty"`
	// keep, when set, is asked of every entry before the cap.
	keep func(*T) bool
}

func add[T any](l *InvList[T], max int, v T) {
	if l.keep != nil && !l.keep(&v) {
		return // not counted: the list is of what keep takes
	}
	l.Total++
	if len(l.Items) >= max {
		l.Truncated = true
		return
	}
	l.Items = append(l.Items, v)
}

type rawContainer struct {
	ID      string `json:"Id"`
	Names   []string
	Image   string
	ImageID string
	State   string
	Status  string
	Created int64
	SizeRw  int64
	Ports   []struct {
		IP          string
		PrivatePort int
		PublicPort  int
		Type        string
	}
	Labels map[string]string
	Mounts []struct {
		Type string
		Name string
	}
	NetworkSettings struct {
		Networks map[string]struct{ NetworkID string }
	}
}

func (r rawContainer) convert() (InvContainer, error) {
	if !isHex64(r.ID) {
		return InvContainer{}, errors.New("a container with a bad id")
	}
	name := ""
	if len(r.Names) > 0 {
		name = strings.TrimPrefix(r.Names[0], "/")
	}
	c := InvContainer{ID: r.ID, Name: agent.CleanText(name, invNameText), Image: agent.CleanText(r.Image, invImageText),
		ImageID: r.ImageID, State: agent.CleanText(r.State, 32), Status: agent.CleanText(r.Status, invStatusText),
		Created: max(r.Created, 0), SizeRw: -1, SD: sdFacts(r.Labels),
		Ports: []InvPort{}, Volumes: []string{}, Networks: []InvNet{}}
	if r.SizeRw > 0 {
		c.SizeRw = r.SizeRw
	}
	c.Compose = ComposeInfo{Project: agent.CleanText(r.Labels["com.docker.compose.project"], invComposeVal),
		Service: agent.CleanText(r.Labels["com.docker.compose.service"], invComposeVal),
		OneOff:  strings.EqualFold(r.Labels["com.docker.compose.oneoff"], "true")}
	for _, p := range r.Ports {
		if p.PublicPort <= 0 {
			continue
		}
		if len(c.Ports) >= InvMaxPorts {
			c.PortsMore++
			continue
		}
		c.Ports = append(c.Ports, InvPort{IP: agent.CleanText(p.IP, 45), Private: max(p.PrivatePort, 0), Public: p.PublicPort, Type: agent.CleanText(p.Type, 8)})
	}
	for _, m := range r.Mounts {
		if m.Type != "volume" || !isName(m.Name, 128) {
			continue
		}
		if len(c.Volumes) >= InvMaxJoin {
			c.VolumesMore++
			continue
		}
		c.Volumes = append(c.Volumes, m.Name)
	}
	names := make([]string, 0, len(r.NetworkSettings.Networks))
	for n := range r.NetworkSettings.Networks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		id := r.NetworkSettings.Networks[n].NetworkID
		if len(c.Networks) >= InvMaxJoin {
			c.NetworksMore++
			continue
		}
		c.Networks = append(c.Networks, InvNet{Name: agent.CleanText(n, invNameText), ID: id})
	}
	return c, nil
}

func decodeContainers(dec *json.Decoder, max int, keep ...func(*InvContainer) bool) (InvList[InvContainer], error) {
	l := InvList[InvContainer]{Items: []InvContainer{}}
	if len(keep) > 0 {
		l.keep = keep[0]
	}
	err := streamArray(dec, func() error {
		var r rawContainer
		if err := dec.Decode(&r); err != nil {
			return err
		}
		c, err := r.convert()
		if err != nil {
			return err
		}
		add(&l, max, c)
		return nil
	})
	if err != nil {
		return InvList[InvContainer]{}, fmt.Errorf("dockerapi: container list: %w", err)
	}
	return l, nil
}

// ContainerListAll lists every container in every state (GET /containers/json?all=1).
func (c *Client) ContainerListAll(ctx context.Context) (InvList[InvContainer], error) {
	return c.ContainerListWhere(ctx, nil)
}

// ContainerListWhere is ContainerListAll of what keep takes (nil: everything), asked before the list is cut.
func (c *Client) ContainerListWhere(ctx context.Context, keep func(*InvContainer) bool) (InvList[InvContainer], error) {
	var out InvList[InvContainer]
	err := c.streamList(ctx, "/containers/json?all=1", func(dec *json.Decoder) (err error) {
		out, err = decodeContainers(dec, InvMaxContainers, keep)
		return err
	})
	return out, err
}

// ContainerListStopped lists the stopped containers with their writable-layer size
// (size=1 on the filtered list, so only the stopped ones are measured). SizeRw is -1
// when Docker did not report it.
func (c *Client) ContainerListStopped(ctx context.Context) (InvList[InvContainer], error) {
	f, _ := json.Marshal(map[string][]string{"status": {"exited", "created", "dead"}})
	var out InvList[InvContainer]
	err := c.streamList(ctx, "/containers/json?all=1&size=1&filters="+url.QueryEscape(string(f)), func(dec *json.Decoder) (err error) {
		out, err = decodeContainers(dec, InvMaxContainers)
		return err
	})
	return out, err
}

// ContainerUser is a container that uses an object.
type ContainerUser struct {
	ID      string
	Name    string
	ImageID string
}

// ContainersUsing lists the containers in every state that match one filter: kind is
// "ancestor" (an image reference or id), "volume" (a name) or "network" (an id). An
// "ancestor" match is only a hint (Docker also matches descendants): the caller compares
// ImageID.
func (c *Client) ContainersUsing(ctx context.Context, kind, value string) ([]ContainerUser, error) {
	switch kind {
	case "ancestor", "volume", "network":
	default:
		return nil, errors.New("dockerapi: bad container filter")
	}
	if value == "" || len(value) > 300 {
		return nil, errors.New("dockerapi: bad container filter value")
	}
	f, _ := json.Marshal(map[string][]string{kind: {value}})
	var out []ContainerUser
	err := c.streamList(ctx, "/containers/json?all=1&filters="+url.QueryEscape(string(f)), func(dec *json.Decoder) error {
		return streamArray(dec, func() error {
			var r struct {
				ID      string `json:"Id"`
				Names   []string
				ImageID string
			}
			if err := dec.Decode(&r); err != nil {
				return err
			}
			if !isHex64(r.ID) {
				return errors.New("a container with a bad id")
			}
			// An image id asks "does a container use exactly this image?": `ancestor` also matches
			// descendants, so the exact id is compared while streaming, with no cap on the answer.
			if kind == "ancestor" && strings.HasPrefix(value, "sha256:") && r.ImageID != value {
				return nil
			}
			n := ""
			if len(r.Names) > 0 {
				n = strings.TrimPrefix(r.Names[0], "/")
			}
			if len(out) < InvMaxContainers {
				out = append(out, ContainerUser{ID: r.ID, Name: agent.CleanText(n, invNameText), ImageID: r.ImageID})
			}
			return nil
		})
	})
	return out, err
}

// ImageListShared lists the images with their shared size (GET /images/json?shared-size=1).
func (c *Client) ImageListShared(ctx context.Context) (InvList[InvImage], error) {
	return c.ImageListWhere(ctx, nil)
}

// ImageListWhere is ImageListShared of what keep takes (nil: everything), asked before the list is cut.
func (c *Client) ImageListWhere(ctx context.Context, keep func(*InvImage) bool) (InvList[InvImage], error) {
	out := InvList[InvImage]{Items: []InvImage{}, keep: keep}
	err := c.streamList(ctx, "/images/json?shared-size=1", func(dec *json.Decoder) error {
		return decodeImages(dec, &out)
	})
	if err != nil {
		return InvList[InvImage]{}, err
	}
	out.keep = nil
	return out, nil
}

func decodeImages(dec *json.Decoder, out *InvList[InvImage]) error {
	err := streamArray(dec, func() error {
		var r struct {
			ID          string `json:"Id"`
			RepoTags    []string
			RepoDigests []string
			Size        int64
			SharedSize  *int64
			Created     int64
			Labels      map[string]string
		}
		if err := dec.Decode(&r); err != nil {
			return err
		}
		if !isImageID(r.ID) {
			return errors.New("an image with a bad id")
		}
		tags := realTags(r.RepoTags)
		im := InvImage{ID: r.ID, Tags: []string{}, TagsSHA: TagsHash(tags), Digests: len(r.RepoDigests),
			Size: max(r.Size, 0), SharedSize: -1, Created: max(r.Created, 0), SD: sdFacts(r.Labels)}
		if r.SharedSize != nil && *r.SharedSize >= 0 {
			im.SharedSize = *r.SharedSize
		}
		// ServerDock's own build tags come first, so a cut tag list never hides one.
		sort.SliceStable(tags, func(i, j int) bool {
			return strings.HasPrefix(tags[i], InvalidHostPrefix) && !strings.HasPrefix(tags[j], InvalidHostPrefix)
		})
		for _, t := range tags {
			if len(im.Tags) >= InvMaxTags {
				im.TagsMore++
				continue
			}
			im.Tags = append(im.Tags, agent.CleanText(t, invImageText))
		}
		add(out, InvMaxImages, im)
		return nil
	})
	if err != nil {
		return fmt.Errorf("dockerapi: image list: %w", err)
	}
	return nil
}

// VolumeListAll lists every volume (GET /volumes). Never Options or Mountpoint.
func (c *Client) VolumeListAll(ctx context.Context) (InvList[InvVolume], error) {
	return c.VolumeListWhere(ctx, nil)
}

// VolumeListWhere is VolumeListAll of what keep takes (nil: everything), asked before the list is cut.
func (c *Client) VolumeListWhere(ctx context.Context, keep func(*InvVolume) bool) (InvList[InvVolume], error) {
	out := InvList[InvVolume]{Items: []InvVolume{}, keep: keep}
	err := c.streamList(ctx, "/volumes", func(dec *json.Decoder) error {
		return decodeVolumes(dec, &out)
	})
	if err != nil {
		return InvList[InvVolume]{}, err
	}
	out.keep = nil
	return out, nil
}

func decodeVolumes(dec *json.Decoder, out *InvList[InvVolume]) error {
	bad := func(err error) error { return fmt.Errorf("dockerapi: volume list: %w", err) }
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return bad(errors.New("not an object"))
	}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return bad(err)
		}
		if key, _ := kt.(string); key != "Volumes" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return bad(err)
			}
			continue
		}
		err = streamArray(dec, func() error {
			var r struct {
				Name      string
				Driver    string
				CreatedAt string
				Scope     string
				Labels    map[string]string
			}
			if err := dec.Decode(&r); err != nil {
				return err
			}
			if !isName(r.Name, 128) {
				return errors.New("a volume with a bad name")
			}
			v := InvVolume{Name: r.Name, Driver: agent.CleanText(r.Driver, 32), Scope: agent.CleanText(r.Scope, 16), SD: sdFacts(r.Labels)}
			if n, ok := NormTime(r.CreatedAt); ok {
				v.CreatedAt = n
			}
			add(out, InvMaxVolumes, v)
			return nil
		})
		if err != nil {
			return bad(err)
		}
	}
	if _, err := dec.Token(); err != nil {
		return bad(err)
	}
	return nil
}

// NetworkListAll lists every network (GET /networks).
func (c *Client) NetworkListAll(ctx context.Context) (InvList[InvNetwork], error) {
	return c.NetworkListWhere(ctx, nil)
}

// NetworkListWhere is NetworkListAll of what keep takes (nil: everything), asked before the list is cut.
func (c *Client) NetworkListWhere(ctx context.Context, keep func(*InvNetwork) bool) (InvList[InvNetwork], error) {
	out := InvList[InvNetwork]{Items: []InvNetwork{}, keep: keep}
	err := c.streamList(ctx, "/networks", func(dec *json.Decoder) error {
		return decodeNetworks(dec, &out)
	})
	if err != nil {
		return InvList[InvNetwork]{}, err
	}
	out.keep = nil
	return out, nil
}

func decodeNetworks(dec *json.Decoder, out *InvList[InvNetwork]) error {
	err := streamArray(dec, func() error {
		var r struct {
			ID       string `json:"Id"`
			Name     string
			Driver   string
			Scope    string
			Internal bool
			Created  string
			Labels   map[string]string
		}
		if err := dec.Decode(&r); err != nil {
			return err
		}
		if !isHex64(r.ID) {
			return errors.New("a network with a bad id")
		}
		n := InvNetwork{ID: r.ID, Name: agent.CleanText(r.Name, invNameText), Driver: agent.CleanText(r.Driver, 32),
			Scope: agent.CleanText(r.Scope, 16), Internal: r.Internal, SD: sdFacts(r.Labels)}
		if t, ok := NormTime(r.Created); ok {
			n.Created = t
		}
		add(out, InvMaxNetworks, n)
		return nil
	})
	if err != nil {
		return fmt.Errorf("dockerapi: network list: %w", err)
	}
	return nil
}
