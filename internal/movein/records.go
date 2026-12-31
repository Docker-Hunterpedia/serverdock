package movein

// What the old panel's database says (D6). The agent reads named columns only, never a
// variable's value and never a file mount's content. Records holds schedules' commands and
// password hashes: it is never logged, and only its plain fields reach a browser. Login and
// database user names are among the plain fields.

// The sentences with which a read of the records fails. Only these are passed on: any other
// text of a failed read is replaced.
const (
	RecordsFailed         = "the records of the old panel could not be read"
	RecordsTooLarge       = "the old panel's records are too large to read"
	RecordsNoDatabase     = "Dokploy's database is not running on this server"
	RecordsTwoDatabases   = "more than one container answers as Dokploy's database, so none of them was read"
	RecordsUnknownVersion = "this Dokploy version is not known to ServerDock, so nothing of its records was read"
)

// Records is one read of the database.
type Records struct {
	// Migration is the newest migration the database holds.
	Migration int64 `json:"migration"`
	// Cleanup says whether the old panel's nightly clean-up is on: yes, no or not known.
	Cleanup   Fact             `json:"cleanup,omitempty"`
	Apps      []RecordApp      `json:"apps,omitempty"`
	Domains   []RecordDomain   `json:"domains,omitempty"`
	Mounts    []RecordMount    `json:"mounts,omitempty"`
	Redirects []RecordRedirect `json:"redirects,omitempty"`
	Ports     []RecordPort     `json:"ports,omitempty"`
	Logins    []RecordLogin    `json:"logins,omitempty"`
	Schedules []RecordSchedule `json:"schedules,omitempty"`
	Backups   []RecordBackup   `json:"backups,omitempty"`
	// Destinations and Registries are names only: they are set up again.
	Destinations []string `json:"destinations,omitempty"`
	Registries   []string `json:"registries,omitempty"`
}

// String keeps the records out of logs and errors.
func (Records) String() string { return "[records]" }

// GoString is String, for %#v.
func (Records) GoString() string { return "[records]" }

// RecordApp is one app, Compose project or database of the old panel.
type RecordApp struct {
	AppName     string `json:"app_name" doc:"the name its Docker things carry"`
	Kind        string `json:"kind" doc:"application, compose or database"`
	Engine      string `json:"engine,omitempty"`
	Name        string `json:"name"`
	Project     string `json:"project,omitempty"`
	Environment string `json:"environment,omitempty"`
	Source      string `json:"source,omitempty" doc:"the old panel's word: github, git, docker, drop, raw"`
	BuildType   string `json:"build_type,omitempty"`
	Repository  string `json:"repository,omitempty" doc:"without a login"`
	Branch      string `json:"branch,omitempty"`
	Dockerfile  string `json:"dockerfile,omitempty"`
	AutoDeploy  bool   `json:"auto_deploy,omitempty"`
	Image       string `json:"image,omitempty"`
	NeedsLogin  bool   `json:"needs_login,omitempty"`
	Database    string `json:"database,omitempty"`
	User        string `json:"user,omitempty"`
}

// RecordDomain is one host name as the database has it.
type RecordDomain struct {
	AppName     string `json:"app_name"`
	Service     string `json:"service,omitempty" doc:"the Compose service"`
	Host        string `json:"host"`
	Path        string `json:"path,omitempty"`
	Port        int    `json:"port,omitempty"`
	HTTPS       bool   `json:"https,omitempty"`
	Certificate string `json:"certificate,omitempty"`
	StripPath   bool   `json:"strip_path,omitempty"`
	// What can stand for a lock.
	ForwardAuth bool `json:"forward_auth,omitempty"`
	Middlewares bool `json:"middlewares,omitempty"`
	EntryPoint  bool `json:"entry_point,omitempty" doc:"an entry point of its own"`
	Off         bool `json:"off,omitempty"`
}

// RecordMount is a mount without its content.
type RecordMount struct {
	AppName string `json:"app_name"`
	Type    string `json:"type"`
	Volume  string `json:"volume,omitempty"`
	Folder  string `json:"folder,omitempty"`
	Target  string `json:"target"`
}

// RecordRedirect is a redirect rule of an app.
type RecordRedirect struct {
	AppName     string `json:"app_name"`
	Regex       string `json:"regex"`
	Replacement string `json:"replacement"`
	Permanent   bool   `json:"permanent,omitempty"`
}

// RecordPort is a published port of an app.
type RecordPort struct {
	AppName   string `json:"app_name"`
	Published int    `json:"published"`
	Target    int    `json:"target"`
	Protocol  string `json:"protocol"`
}

// RecordLogin is a login of an app: ServerDock's own hash of its password, made by the agent.
type RecordLogin struct {
	AppName string `json:"app_name"`
	User    string `json:"user"`
	Hash    string `json:"hash,omitempty"`
}

// RecordSchedule is a scheduled command. The command may hold a secret.
type RecordSchedule struct {
	AppName string `json:"app_name,omitempty"`
	Name    string `json:"name"`
	Cron    string `json:"cron"`
	Kind    string `json:"kind"`
	Enabled bool   `json:"enabled"`
	Command string `json:"command,omitempty"`
}

// RecordBackup is a database backup to set up again.
type RecordBackup struct {
	AppName  string `json:"app_name,omitempty"`
	Engine   string `json:"engine"`
	Schedule string `json:"schedule"`
	Enabled  bool   `json:"enabled"`
}

// Attach puts the records beside the report: what each app of the report has in the
// database, and the host rules of the database with the apps they lead to.
func Attach(r Report, rec Records) (byApp map[string]Record, hosts []Host, of map[string]RecordApp) {
	byApp, of = map[string]Record{}, map[string]RecordApp{}
	hosts = []Host{}
	known := map[string]RecordApp{}
	for _, a := range rec.Apps {
		known[a.AppName] = a
	}
	id := func(appName, service string) string {
		for _, a := range r.Apps {
			switch {
			case service == "" && a.Name == appName,
				service != "" && a.Name == appName+"_"+service,
				service != "" && a.Stack == appName && a.Labels["com.docker.compose.service"] == service:
				return a.ID
			}
		}
		return ""
	}
	for _, a := range r.Apps {
		x, ok := known[a.Name]
		if !ok {
			x, ok = known[a.Stack]
		}
		if !ok {
			continue
		}
		of[a.ID] = x
		// A Compose service is judged by what Docker says of its own image.
		if x.Kind != "compose" {
			byApp[a.ID] = recordOf(x)
		}
	}
	locked := map[string]bool{}
	for _, l := range rec.Logins {
		locked[l.AppName] = true
	}
	for _, d := range rec.Domains {
		h := Host{Name: d.Host, Path: d.Path, App: id(d.AppName, d.Service), Source: SourceRecords, OtherLock: d.EntryPoint || d.Off}
		if locked[d.AppName] {
			h.Locks = append(h.Locks, LockBasicAuth)
		}
		if d.ForwardAuth {
			h.Locks = append(h.Locks, LockForwardAuth)
		}
		if d.Middlewares {
			h.Locks = append(h.Locks, LockOther)
		}
		if d.StripPath {
			h.Locks = append(h.Locks, LockStripPrefix)
		}
		hosts = append(hosts, h)
	}
	return byApp, hosts, of
}

func recordOf(a RecordApp) Record {
	out := Record{Source: "other", BuildType: a.BuildType, NeedsLogin: a.NeedsLogin}
	switch a.Source {
	case "docker":
		out.Source = "image"
	case "github", "gitlab", "bitbucket", "gitea", "git":
		out.Source = "git"
	}
	if a.Kind == "database" {
		out.Source = "image"
	}
	return out
}
