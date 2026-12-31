// Package movein is what ServerDock knows about another panel on the way to moving its apps
// over (plan 0056). It holds no Docker client: the agent fills these types, and the rules on
// them are plain functions.
//
// Nothing here carries the value of a variable or a password. The records of the old panel's
// database hold login and database user names, and their hashes until these are sealed. Text from
// the other panel is untrusted: whoever fills a type cleans it, whoever shows it shows it as
// text. What could not be read is said to be unknown, never guessed.
package movein

// Report is what Docker and the old proxy's own files say (D5).
type Report struct {
	Kind       string `json:"kind" doc:"dokploy, coolify or docker"`
	OldVersion string `json:"old_version,omitempty" doc:"the old panel's image tag; it decides nothing"`
	Swarm      string `json:"swarm,omitempty" doc:"the Swarm state Docker reports"`
	Nodes      int    `json:"nodes,omitempty"`
	Apps       []App  `json:"apps"`
	Hosts      []Host `json:"hosts"`
	// ProxyRead says that the old proxy's files and settings were all read. When it is
	// false a host without a rule is "not known".
	ProxyRead bool `json:"proxy_read"`
	// ProxyPort is the port of this machine on which the old proxy answers HTTPS to everybody;
	// 0: not known. Only the agent fills it, from the proxy's published ports.
	ProxyPort int    `json:"proxy_port,omitempty"`
	Readers   string `json:"readers" doc:"who can read the old proxy's settings: apps, port, users, closed or unknown"`
	Truncated bool   `json:"truncated,omitempty" doc:"a bound was reached: there is more than is shown"`
}

// Who can read the old proxy's settings, with the password hashes in them.
const (
	ReadersApps    = "apps"    // every app of the old panel, through its API
	ReadersPort    = "port"    // anyone who reaches the published API port
	ReadersUsers   = "users"   // every user of this server, from the files
	ReadersClosed  = "closed"  // the settings show that the API is off
	ReadersUnknown = "unknown" // not known
)

// The kinds of an old thing.
const (
	OldService   = "service"   // a Swarm service
	OldContainer = "container" // a container outside Swarm
)

// App is one app of the old panel as Docker shows it.
type App struct {
	Kind    string `json:"kind" doc:"service or container"`
	ID      string `json:"id"`
	Name    string `json:"name"`
	Created string `json:"created" doc:"when Docker made it (RFC 3339); a different time or id is a different app"`
	Image   string `json:"image"`
	Version uint64 `json:"version,omitempty" doc:"a Swarm service's: it changes with every change of the service"`
	// FromRegistry says the image has a digest of a registry: it can be pulled again. An
	// image built on this server has none.
	FromRegistry Fact     `json:"from_registry"`
	Copies       int      `json:"copies"`
	Running      int      `json:"running"`
	Ports        []Port   `json:"ports,omitempty"`
	Mounts       []Mount  `json:"mounts,omitempty"`
	Networks     []string `json:"networks,omitempty"`
	EnvNames     []string `json:"env_names,omitempty" doc:"names only"`
	// Uses are the names of other apps that a variable of this one names as a host. The
	// agent compares; only the names leave it.
	Uses        []string          `json:"uses,omitempty"`
	Labels      map[string]string `json:"labels,omitempty" doc:"labels from a fixed list"`
	OtherLabels int               `json:"other_labels,omitempty"`
	Project     string            `json:"project,omitempty" doc:"empty: not known"`
	Stack       string            `json:"stack,omitempty" doc:"the Compose project or stack"`
	// What ServerDock does not give a container.
	Privileged   bool `json:"privileged,omitempty"`
	Devices      bool `json:"devices,omitempty"`
	CapAdd       bool `json:"cap_add,omitempty"`
	DockerSocket bool `json:"docker_socket,omitempty"`
	HostNetwork  bool `json:"host_network,omitempty"`
	// Swarm settings that have no equal on one server.
	Placement bool `json:"placement,omitempty"`
	// Memory, in bytes: the limit (0: none) and the use measured now (0: not known).
	MemoryLimit int64 `json:"memory_limit,omitempty"`
	MemoryUse   int64 `json:"memory_use,omitempty"`
	ImageBytes  int64 `json:"image_bytes,omitempty"`
}

// Fact is yes, no or not known ("").
type Fact string

// The answers.
const (
	Yes     Fact = "yes"
	No      Fact = "no"
	Unknown Fact = ""
)

// Port is a published port.
type Port struct {
	Published int    `json:"published"`
	Target    int    `json:"target"`
	Proto     string `json:"proto"`
}

// Mount is a volume or a folder of an app.
type Mount struct {
	Type     string `json:"type" doc:"volume or bind"`
	Source   string `json:"source" doc:"the volume's name or the folder"`
	Target   string `json:"target"`
	ReadOnly bool   `json:"read_only,omitempty"`
	Bytes    int64  `json:"bytes" doc:"-1: not known yet"`
}

// Host is one rule for one host name, from one source. The same name can stand several
// times; the rules are put together by name.
type Host struct {
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
	App    string `json:"app,omitempty" doc:"the id of the app it leads to; empty: not known"`
	Source string `json:"source" doc:"labels, files or records"`
	// Locks are the kinds of the middlewares on the router, its chain and its entry point.
	Locks []string `json:"locks,omitempty"`
	// OtherLock is a lock that is no middleware: a matcher other than host and path, a
	// client certificate, or an entry point that is not the public one.
	OtherLock bool `json:"other_lock,omitempty"`
}

// The sources of a rule.
const (
	SourceLabels  = "labels"
	SourceFiles   = "files"
	SourceRecords = "records"
)

// The kinds of a middleware.
const (
	LockBasicAuth   = "basicAuth"
	LockForwardAuth = "forwardAuth"
	LockIPAllowList = "ipAllowList"
	LockRedirect    = "redirectScheme" // to https: no lock
	LockStripPrefix = "stripPrefix"
	LockOther       = "other"
)

// Answer is what the old proxy said to a request for / without a login.
type Answer struct {
	// Answered is false when the handshake failed or no HTTP answer came.
	Answered     bool   `json:"answered"`
	Status       int    `json:"status,omitempty"`
	RedirectHost string `json:"redirect_host,omitempty"`
}

// Record is what the old panel's database says about one app (D6, read in plan step S4).
type Record struct {
	Source     string `json:"source" doc:"image, git or other"`
	BuildType  string `json:"build_type,omitempty" doc:"dockerfile, static or another"`
	NeedsLogin bool   `json:"needs_login,omitempty" doc:"a private image"`
}
