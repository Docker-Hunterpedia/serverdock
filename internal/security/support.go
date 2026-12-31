package security

import (
	"cmp"
	"context"
	"errors"
	"os"
	"slices"
	"sort"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/eol"
	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// Thing is one thing that runs here and until when it is supported.
type Thing struct {
	Kind    string `json:"kind" enum:"system,docker,database,app"`
	Name    string `json:"name"`
	Project string `json:"project,omitempty"`
	Product string `json:"product,omitempty"`
	Version string `json:"version,omitempty"`
	State   string `json:"state" enum:"supported,ending,ended,unknown"`
	// Date is the end of support; Regular the end of regular support when long-term
	// support follows (Debian); Extended the end of paid support (Ubuntu Pro).
	Date     string `json:"date,omitempty"`
	Regular  string `json:"regular,omitempty"`
	Extended string `json:"extended,omitempty"`
	Reason   string `json:"reason,omitempty"` // why it is unknown
	key      string // the alert's key
	cycle    string // the line of releases the version belongs to
}

const (
	maxImages = 200
	imageWait = 10 * time.Second
)

// The product each engine and runtime is at endoflife.date, and the words shown for it.
var (
	engineProducts = map[string]struct{ product, label string }{
		"postgres": {"postgresql", "PostgreSQL"}, "mysql": {"mysql", "MySQL"}, "mariadb": {"mariadb", "MariaDB"}, "redis": {"redis", "Redis"},
		"mongodb": {"mongodb", "MongoDB"}, "clickhouse": {"clickhouse", "ClickHouse"},
	}
	runtimes = []struct{ key, product, label string }{
		{"nodejs", "nodejs", "Node.js"}, {"python", "python", "Python"}, {"php", "php", "PHP"}, {"ruby", "ruby", "Ruby"}, {"go", "go", "Go"},
	}
)

func (d *Deps) judge(dates eol.Dates, t Thing) Thing {
	t.State = eol.Unknown
	if t.Version == "" {
		if t.Reason == "" {
			t.Reason = "The version is not known."
		}
		return t
	}
	r, ok := dates.Find(t.Product, t.Version)
	if !ok {
		t.Reason = "There are no dates for this version."
		return t
	}
	t.State, t.Date, t.Regular, t.Extended, t.cycle = r.State(d.now()), r.End, r.Regular, r.Extended, r.Name
	return t
}

// hostThings are the system, Docker and the databases of this server.
func (d *Deps) hostThings(ctx context.Context, dates eol.Dates) ([]Thing, error) {
	sys := d.system()
	system := Thing{Kind: "system", Name: sys.name, Version: sys.number, key: "system"}
	if sys.distro == "ubuntu" || sys.distro == "debian" {
		system.Product = sys.distro
	}
	out := []Thing{d.judge(dates, system)}
	docker := Thing{Kind: "docker", Name: "Docker Engine", Product: "docker-engine", key: "docker"}
	if d.Docker != nil {
		if v, ok := d.Docker(ctx); ok {
			docker.Version = cut(v, 32)
		}
	}
	docker = d.judge(dates, docker)
	// Ubuntu and Debian maintain their own docker.io after Docker's date.
	if (docker.State == eol.Ended || docker.State == eol.Ending) && d.installed("docker.io") {
		docker.State, docker.Date = eol.Unknown, ""
		docker.Reason = "Your distribution maintains its own docker.io package: Docker's dates are not its dates."
	}
	out = append(out, docker)
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, p.name, d.engine, ifnull(d.engine_version, '') FROM databases d
		JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE p.server_name IS NULL ORDER BY p.name, s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var engine string
		t := Thing{Kind: "database"}
		if err := rows.Scan(&t.Name, &t.Project, &engine, &t.Version); err != nil {
			return nil, err
		}
		p := engineProducts[engine]
		t.Product = p.product
		t = d.judge(dates, t)
		t.Product = p.label
		// One alert for all databases of one product and line of releases.
		t.key = "database:" + p.product + ":" + cmp.Or(t.cycle, t.Version)
		out = append(out, t)
	}
	return out, rows.Err()
}

// installed reports whether dpkg has the package.
func (d *Deps) installed(name string) bool {
	f, err := os.Open(d.Paths.Status)
	if err != nil {
		return false
	}
	defer f.Close()
	l, err := vuln.ReadStatus(f)
	return err == nil && slices.ContainsFunc(l, func(p vuln.Package) bool { return p.Name == name })
}

// things adds the apps: what each image says it runs, from the official image's own
// settings. Read when the page asks, at most 200 images, never guessed from a name.
func (d *Deps) things(ctx context.Context, dates eol.Dates) ([]Thing, error) {
	out, err := d.hostThings(ctx, dates)
	if err != nil {
		return nil, err
	}
	out[1].Product = ""
	if d.Image == nil {
		return out, nil
	}
	type app struct{ name, project, image string }
	rows, err := d.DB.R.QueryContext(ctx, `SELECT s.name, p.name, ifnull(d.image_id, '') FROM services s JOIN projects p ON p.id = s.project_id
		JOIN deploys d ON d.id = s.active_deploy_id LEFT JOIN databases db ON db.service_id = s.id
		WHERE p.server_name IS NULL AND db.service_id IS NULL ORDER BY p.name, s.name LIMIT ?`, maxImages)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var apps []app
	for rows.Next() {
		var a app
		if err := rows.Scan(&a.name, &a.project, &a.image); err != nil {
			return nil, err
		}
		apps = append(apps, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_ = rows.Close()
	// One limit for all of them: a Docker that hangs must not hold the page for minutes.
	wait, cancel := context.WithTimeout(ctx, cmp.Or(d.ImageWait, imageWait))
	defer cancel()
	seen := map[string]map[string]string{}
	silent := false
	for _, a := range apps {
		engines, ok := seen[a.image]
		if !ok && a.image != "" && !silent {
			engines, err = d.Image(wait, a.image)
			switch {
			case err == nil, errors.Is(err, dockerapi.ErrNotFound):
				seen[a.image] = engines
			default:
				engines, silent = nil, true
			}
			ok = !silent
		}
		if !ok && a.image != "" {
			out = append(out, Thing{Kind: "app", Name: a.name, Project: a.project, State: eol.Unknown, Reason: "Docker did not answer."})
			continue
		}
		found := false
		for _, rt := range runtimes {
			v, has := engines[rt.key]
			if !has {
				continue
			}
			found = true
			t := d.judge(dates, Thing{Kind: "app", Name: a.name, Project: a.project, Product: rt.product, Version: cut(v, 32)})
			t.Product = rt.label
			out = append(out, t)
		}
		if !found {
			out = append(out, Thing{Kind: "app", Name: a.name, Project: a.project, State: eol.Unknown, Reason: "The image does not say."})
		}
	}
	rank := map[string]int{eol.Ended: 0, eol.Ending: 1, eol.Supported: 2, eol.Unknown: 3}
	rest := out[2:]
	sort.SliceStable(rest, func(i, j int) bool { return rank[rest[i].State] < rank[rest[j].State] })
	return out, nil
}
