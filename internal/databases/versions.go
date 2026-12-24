package databases

import (
	"slices"
	"strconv"
	"strings"
)

// EngineVersion is one major version ServerDock offers of an engine: what
// databases.engine_version holds, and how that version runs (plan 0042).
type EngineVersion struct {
	Version string // "17" for Postgres, "8.4" for the others
	Image   string // pinned; a new version of it is a ServerDock release
	DataDir string // the volume's target; Postgres moves it in 18
}

var versions = map[string][]EngineVersion{
	Postgres: {
		{"17", templates[Postgres].Image, templates[Postgres].DataDir},
		{"18", "postgres:18.7-alpine", "/var/lib/postgresql"},
	},
	MySQL: {
		{"8.4", templates[MySQL].Image, templates[MySQL].DataDir},
		{"9.7", "mysql:9.7.4", templates[MySQL].DataDir},
	},
	Redis: {
		{"7.4", templates[Redis].Image, templates[Redis].DataDir},
		{"8.8", "redis:8.8.6-alpine", templates[Redis].DataDir},
	},
	// One each: nothing upgrades them (mongo7 is in host.go).
	MongoDB:    {{"8.0", templates[MongoDB].Image, templates[MongoDB].DataDir}},
	ClickHouse: {{"26.8", templates[ClickHouse].Image, templates[ClickHouse].DataDir}},
}

// Versions lists the offered versions of an engine, oldest first; the first is what a new
// database gets. A version after it is reached by an upgrade.
func Versions(engine string) []EngineVersion { return slices.Clone(versions[engine]) }

// ImageVersion is the major version an image of the engine's official repository says it is, as
// databases.engine_version holds it. ok is false (the version is unknown) for another image, a
// digest, or a tag that does not name the version.
func ImageVersion(engine, image string) (version string, ok bool) {
	repo := map[string]string{Postgres: "postgres", MySQL: "mysql", Redis: "redis", MongoDB: "mongo", ClickHouse: "clickhouse/clickhouse-server"}[engine]
	ref := strings.TrimPrefix(strings.TrimPrefix(image, "docker.io/"), "library/")
	tag, found := strings.CutPrefix(ref, repo+":")
	if repo == "" || !found || strings.Contains(tag, "@") {
		return "", false
	}
	tag, _, _ = strings.Cut(tag, "-")
	parts := strings.Split(tag, ".")
	n := 2 // the others: major and minor
	if engine == Postgres {
		n = 1
	}
	if len(parts) < n {
		return "", false
	}
	for _, p := range parts {
		if v, err := strconv.Atoi(p); err != nil || v < 0 || strconv.Itoa(v) != p {
			return "", false
		}
	}
	return strings.Join(parts[:n], "."), true
}
