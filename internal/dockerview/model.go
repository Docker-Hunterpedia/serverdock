// Package dockerview is the control plane's side of the Docker page (plan 0022): it
// classifies what Docker holds on this server (ServerDock's or not), joins "used by", keeps
// the classified answer for 45 seconds, and (steps 3 and 4) previews and runs the prune of
// foreign objects. Nothing here runs unless a page asks.
package dockerview

import (
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// Classes of "Managed by" (D6).
const (
	ClassServerDock   = "serverdock"    // this install's, with its service when it has one
	ClassBuilder      = "builder"       // BuildKit, its cache volume and image
	ClassOrphan       = "orphan"        // this install's labels, a service that has no row
	ClassOtherInstall = "other_install" // another install, or labels that could not be kept
	ClassDocker       = "docker"        // Docker's own networks
	ClassForeign      = "foreign"       // everything else
)

// ServiceLink names a service a ServerDock object belongs to; the SPA links to
// /services/<project>/<service>.
type ServiceLink struct {
	Project string `json:"project"`
	Service string `json:"service"`
}

// ManagedOut is who an object belongs to.
type ManagedOut struct {
	Class string        `json:"class" enum:"serverdock,builder,orphan,other_install,docker,foreign"`
	Links []ServiceLink `json:"links,omitempty" doc:"the services of a ServerDock object (at most 3)"`
	More  int           `json:"more,omitempty" doc:"services beyond the links"`
	// Project is set for a project network.
	Project string `json:"project,omitempty"`
}

// UsersOut says which containers use an object ("used by"). Known false means the page
// cannot say (the container list was cut): never "not used".
type UsersOut struct {
	Known bool     `json:"known"`
	Names []string `json:"names"`
	More  int      `json:"more,omitempty"`
}

// PortOut is a published port.
type PortOut struct {
	IP      string `json:"ip,omitempty"`
	Public  int    `json:"public"`
	Private int    `json:"private"`
	Type    string `json:"type"`
}

// ContainerOut is one container.
type ContainerOut struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Image     string     `json:"image"`
	State     string     `json:"state"`
	Status    string     `json:"status"`
	Created   time.Time  `json:"created"`
	Ports     []PortOut  `json:"ports"`
	PortsMore int        `json:"ports_more,omitempty"`
	Compose   string     `json:"compose_project,omitempty"`
	ComposeSv string     `json:"compose_service,omitempty"`
	Managed   ManagedOut `json:"managed"`
}

// ImageOut is one image.
type ImageOut struct {
	ID         string     `json:"id"`
	Tags       []string   `json:"tags"`
	TagsMore   int        `json:"tags_more,omitempty"`
	Size       int64      `json:"size"`
	SharedSize *int64     `json:"shared_size,omitempty" doc:"bytes shared with other images; absent when Docker does not say"`
	Created    time.Time  `json:"created"`
	UsedBy     UsersOut   `json:"used_by"`
	Managed    ManagedOut `json:"managed"`
}

// VolumeOut is one volume.
type VolumeOut struct {
	Name       string     `json:"name"`
	Driver     string     `json:"driver"`
	Anonymous  bool       `json:"anonymous,omitempty"`
	UsedBy     UsersOut   `json:"used_by"`
	Managed    ManagedOut `json:"managed"`
	NotOffered string     `json:"not_offered,omitempty" doc:"why prune never offers this volume (another driver, or no creation time)"`
}

// NetworkOut is one network.
type NetworkOut struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Driver   string     `json:"driver"`
	Scope    string     `json:"scope,omitempty"`
	Internal bool       `json:"internal,omitempty"`
	UsedBy   UsersOut   `json:"used_by"`
	Managed  ManagedOut `json:"managed"`
}

// ListInfo is what each list says about itself.
type ListInfo struct {
	Total     int  `json:"total" doc:"how many Docker listed"`
	Truncated bool `json:"truncated,omitempty" doc:"the page keeps the newest only"`
	Failed    bool `json:"failed,omitempty" doc:"this list could not be read: unknown, never empty"`
}

// CleanupCounts are the clean-up bar's numbers, worked out by the rules the previews use.
// A nil count is unknown until the preview is opened.
type CleanupCounts struct {
	Containers *int `json:"containers,omitempty"`
	Images     *int `json:"images,omitempty"`
	Volumes    *int `json:"volumes,omitempty"`
	Networks   *int `json:"networks,omitempty"`
}

// InventoryOut is the output of docker.inventory.
type InventoryOut struct {
	SampledAt      time.Time      `json:"sampled_at"`
	Server         string         `json:"server,omitempty" doc:"the enrolled server read; absent: this server"`
	Mode           string         `json:"mode,omitempty" enum:"own,view,clean" doc:"what that server's root lets the panel see and remove (agent --docker-page)"`
	Containers     []ContainerOut `json:"containers"`
	Images         []ImageOut     `json:"images"`
	Volumes        []VolumeOut    `json:"volumes"`
	Networks       []NetworkOut   `json:"networks"`
	ContainersInfo ListInfo       `json:"containers_info"`
	ImagesInfo     ListInfo       `json:"images_info"`
	VolumesInfo    ListInfo       `json:"volumes_info"`
	NetworksInfo   ListInfo       `json:"networks_info"`
	Cleanup        CleanupCounts  `json:"cleanup"`
}

// InventoryIn is the input of docker.inventory.
type InventoryIn struct {
	Fresh  bool   `json:"fresh,omitempty" doc:"skip the cached answer when it is older than 10 seconds"`
	Server string `json:"server,omitempty" doc:"an enrolled server; absent: this server"`
}

// Validate implements actions.Validator.
func (in InventoryIn) Validate() error { return deploy.ValidServerName(in.Server) }

// SizesIn is the input of docker.volume_sizes.
type SizesIn struct {
	Server string `json:"server,omitempty" doc:"an enrolled server; absent: this server"`
}

// Validate implements actions.Validator.
func (in SizesIn) Validate() error { return deploy.ValidServerName(in.Server) }
