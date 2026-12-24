package databases

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// What this server is, as far as MongoDB and ClickHouse care (plan 0042). It is read when
// asked, never in the background.

// Host is this server's processor, kernel and memory.
type Host struct {
	Arch    string // GOARCH
	CPUInfo []byte // /proc/cpuinfo
	Kernel  string // /proc/sys/kernel/osrelease
	TotalMB int64  // MemTotal in MiB; 0: unknown
}

// ThisHost reads the server ServerDock runs on.
func ThisHost() Host {
	h := Host{Arch: runtime.GOARCH}
	fs := checks.OSFS{}
	h.CPUInfo, _ = fs.ReadFile("/proc/cpuinfo", 1<<20)
	if b, err := fs.ReadFile("/proc/sys/kernel/osrelease", 256); err == nil {
		h.Kernel = strings.TrimSpace(string(b))
	}
	if b, err := fs.ReadFile("/proc/meminfo", 64<<10); err == nil {
		if m := checks.ParseMeminfo(b); m.HasMemTotal {
			h.TotalMB = int64(m.MemTotal >> 20)
		}
	}
	return h
}

// The memory rules, in MiB of MemTotal (a "2 GB" server reports about 1,900). sumReserveMB is
// what the limits of all databases and poolers leave for everything else.
const sumReserveMB = 400

type memoryRule struct{ limit, refuse, warn int64 }

var memoryRules = map[string]memoryRule{
	MongoDB:    {limit: 768, refuse: 1400, warn: 1800},
	ClickHouse: {limit: 1024, refuse: 1800, warn: 3600},
}

// MemoryLimitMB is the container limit a new database of the engine gets; 0 is none.
func MemoryLimitMB(engine string) int { return int(memoryRules[engine].limit) }

var displayName = map[string]string{MongoDB: "MongoDB", ClickHouse: "ClickHouse"}

const mongo7Version = "7.0"

// mongo7 is what a server whose kernel MongoDB 8 does not run on gets. It is not one of
// Versions(MongoDB): nothing upgrades it.
var mongo7 = EngineVersion{mongo7Version, "mongo:7.0.50", "/data/db"}

const mongo7Note = "Supported until 31 August 2027. ServerDock cannot upgrade it to 8 yet."

// offer is whether an engine, in the given version ("" for its default), can be made on this
// server: an empty refused, or why not, and what to say beside the form.
func (h Host) offer(engine, version string) (refused string, warnings []string) {
	rule, special := memoryRules[engine]
	if !special {
		return "", nil
	}
	name := displayName[engine]
	missing, known := checks.MissingCPUFeatures(engine, h.Arch, h.CPUInfo)
	switch {
	case !known:
		return name + " needs processor features that cannot be read on this server.", nil
	case len(missing) > 0:
		return fmt.Sprintf("This server's processor lacks what %s needs: %s.", name, strings.Join(missing, ", ")), nil
	case h.TotalMB == 0:
		return "The server's memory cannot be read.", nil
	case h.TotalMB < rule.refuse:
		return fmt.Sprintf("%s needs a server with at least %d MiB of memory; this one has %d MiB.", name, rule.refuse, h.TotalMB), nil
	}
	if engine == MongoDB {
		kernel := checks.MongoDBKernel(h.Kernel)
		switch {
		case version == mongo7Version && kernel != checks.MongoKernelBroken:
			return "MongoDB 7.0 is offered only where MongoDB 8 does not start.", nil
		case version == "" && kernel == checks.MongoKernelBroken:
			return checks.MongoDBKernelText(h.Kernel), nil
		case version == "" && kernel == checks.MongoKernelUnsure:
			warnings = append(warnings, "This kernel's release does not show whether MongoDB 8 starts on it. If it does not, MongoDB exits at start and damages nothing.")
		}
		if version == mongo7Version {
			warnings = append(warnings, mongo7Note)
		}
		if h.TotalMB < rule.warn {
			warnings = append(warnings, "This server has little memory for MongoDB.")
		}
		return "", warnings
	}
	if h.TotalMB < rule.warn {
		warnings = append(warnings, "ClickHouse recommends 32 GB. On this server it works for small data, and slowly.")
	}
	// A restore test needs the limit plus 256 MB, and 256 MB that stay free.
	if h.TotalMB < 3072 {
		warnings = append(warnings, "Restore tests will probably not run here.")
	}
	return "", warnings
}

// limits adds up the memory limits of the databases and poolers of this server, and names
// those without one: they are not guessed.
func (d Deps) limits(ctx context.Context) (sumMB int64, without []string, err error) {
	rows, err := d.DB.R.QueryContext(ctx, `SELECT p.name, s.name, COALESCE(s.memory_mb, 0) FROM services s JOIN projects p ON p.id = s.project_id
		WHERE p.server_name IS NULL AND s.id IN (SELECT service_id FROM databases UNION SELECT service_id FROM db_poolers) ORDER BY p.name, s.name`)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var project, name string
		var mb int64
		if err := rows.Scan(&project, &name, &mb); err != nil {
			return 0, nil, err
		}
		if mb == 0 {
			without = append(without, project+"/"+name)
			continue
		}
		sumMB += mb
	}
	return sumMB, without, rows.Err()
}

// sumCheck applies the rule of the sum to a new database of the engine: a refusal for MongoDB
// and ClickHouse, a warning for the others.
func (d Deps) sumCheck(ctx context.Context, h Host, engine string) (refused, warning string, err error) {
	if h.TotalMB == 0 {
		return "", "", nil
	}
	sum, without, err := d.limits(ctx)
	if err != nil {
		return "", "", err
	}
	limit := memoryRules[engine].limit
	if sum+limit <= h.TotalMB-sumReserveMB {
		return "", "", nil
	}
	text := fmt.Sprintf("The memory limits of the databases would add up to %d MiB, on a server with %d MiB of which %d stay free for everything else.", sum+limit, h.TotalMB, sumReserveMB)
	if len(without) > 0 {
		text += " Not counted, having no limit: " + strings.Join(without, ", ") + "."
	}
	if limit > 0 {
		return text, "", nil
	}
	return "", text, nil
}

// CheckImage refuses a MongoDB 8 older than 8.0.37: the older ones crash on some kernels
// after they have started, and can damage their data (plan 0042).
func CheckImage(engine, image string) error {
	if engine != MongoDB {
		return nil
	}
	tag, found := strings.CutPrefix(strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/"), "mongo:")
	if !found {
		return nil
	}
	tag, _, _ = strings.Cut(tag, "@")
	tag, _, _ = strings.Cut(tag, "-")
	p := strings.Split(tag, ".")
	if len(p) == 3 && p[0] == "8" && p[1] == "0" {
		if n, err := strconv.Atoi(p[2]); err == nil && n < 37 {
			return errors.New("MongoDB 8 must be 8.0.37 or later: older releases can damage their data on some kernels")
		}
	}
	return nil
}

// EngineOffer is an engine whose new databases depend on this server, for the form.
type EngineOffer struct {
	Engine   string   `json:"engine"`
	Version  string   `json:"version,omitempty" doc:"what to send as version to databases.create"`
	Image    string   `json:"image"`
	Licence  string   `json:"licence"`
	MemoryMB int      `json:"memory_mb" doc:"the memory limit a new database gets"`
	Refused  string   `json:"refused,omitempty" doc:"why it cannot be created on this server; empty: it can"`
	Warnings []string `json:"warnings,omitempty"`
}

const (
	mongoLicence      = "SSPL v1. Free for your own apps. Conditions apply only if you offer MongoDB itself to others as a service: https://www.mongodb.com/legal/licensing/server-side-public-license/faq"
	clickhouseLicence = "Apache-2.0"
)

// engines is MongoDB and ClickHouse as this server can have them; MongoDB 7.0 only where 8
// does not start. The rule of the sum is judged by databases.create.
func (d Deps) engines() []EngineOffer {
	h := d.Host()
	add := func(out []EngineOffer, engine, version, image, licence string) []EngineOffer {
		refused, warnings := h.offer(engine, version)
		return append(out, EngineOffer{Engine: engine, Version: version, Image: image, Licence: licence, MemoryMB: MemoryLimitMB(engine), Refused: refused, Warnings: warnings})
	}
	out := add(nil, MongoDB, "", templates[MongoDB].Image, mongoLicence)
	if checks.MongoDBKernel(h.Kernel) == checks.MongoKernelBroken {
		out = add(out, MongoDB, mongo7Version, mongo7.Image, mongoLicence)
	}
	return add(out, ClickHouse, "", templates[ClickHouse].Image, clickhouseLicence)
}

// clickhouseFiles are the two settings files of a new ClickHouse: the ports nobody uses are
// closed, and it is set as its maker advises for under 16 GB (measured in step C1).
func clickhouseFiles() []map[string]any {
	return []map[string]any{
		{"path": "/etc/clickhouse-server/config.d/serverdock.xml", "secret": false, "content": `<clickhouse>
  <mysql_port remove="1"/>
  <postgresql_port remove="1"/>
  <interserver_http_port remove="1"/>
  <mark_cache_size>268435456</mark_cache_size>
  <asynchronous_metric_log remove="1"/>
  <metric_log remove="1"/>
  <text_log remove="1"/>
  <trace_log remove="1"/>
</clickhouse>
`},
		{"path": "/etc/clickhouse-server/users.d/serverdock.xml", "secret": false, "content": `<clickhouse>
  <profiles>
    <default>
      <max_threads>1</max_threads>
      <max_block_size>8192</max_block_size>
      <max_download_threads>1</max_download_threads>
      <input_format_parallel_parsing>0</input_format_parallel_parsing>
      <output_format_parallel_formatting>0</output_format_parallel_formatting>
    </default>
  </profiles>
</clickhouse>
`},
	}
}
