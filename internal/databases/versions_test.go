package databases

import (
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func TestVersionsStartWithTheTemplate(t *testing.T) {
	for engine, tmpl := range templates {
		vs := Versions(engine)
		if len(vs) == 0 || vs[0].Image != tmpl.Image || vs[0].DataDir != tmpl.DataDir {
			t.Fatalf("%s: %+v does not start with the template", engine, vs)
		}
		for _, v := range vs {
			if got, ok := ImageVersion(engine, v.Image); !ok || got != v.Version || v.DataDir == "" {
				t.Errorf("%s %s: the image says %q %v", engine, v.Version, got, ok)
			}
		}
		vs[0].Image = "changed"
		if Versions(engine)[0].Image == "changed" {
			t.Error("the list can be changed by a caller")
		}
	}
	if len(Versions("sqlite")) != 0 {
		t.Error("an engine without a template has versions")
	}
}

func TestImageVersionUnknown(t *testing.T) {
	for image, want := range map[string]string{
		"postgres:17": "17", "library/postgres:16.4-bookworm": "16", "docker.io/library/postgres:18.7-alpine": "18",
		"postgres": "", "postgres:latest": "", "postgres:alpine": "", "postgres@sha256:x": "",
		"postgres:17@sha256:x": "17", "index.docker.io/library/postgres:18.7": "18", "ghcr.io/x/postgres:17": "",
		"timescale/timescaledb:2": "", "mysql:17": "", "postgres:017": "",
	} {
		got, ok := ImageVersion(Postgres, image)
		if got != want || ok != (want != "") {
			t.Errorf("%q: %q %v", image, got, ok)
		}
	}
	if v, ok := ImageVersion(MySQL, "mysql:8"); ok {
		t.Error("mysql:8 names no minor version:", v)
	}
}

// Every list by engine knows every engine that has a template.
func TestEverySwitchKnowsEveryEngine(t *testing.T) {
	for engine, tm := range templates {
		if pw := deploy.DatabasePasswords(engine); len(pw) == 0 || pw[0] != tm.PassVar {
			t.Errorf("%s: a clone does not get a new password: %v", engine, pw)
		}
		if len(Versions(engine)) == 0 {
			t.Error(engine, "has no version")
		}
		if _, ok := agentops.DataDir(engine, Versions(engine)[0].Version); !ok {
			t.Error(engine, "has no data directory")
		}
	}
}

// Every offered image says its version in its configuration the way ConfigVersion reads it (the
// values are those of the pinned images).
func TestConfigVersion(t *testing.T) {
	for engine, said := range map[string]map[string]string{
		Postgres: {"17": "17", "18": "18"}, MySQL: {"8.4": "8.4.6-1.el9", "9.7": "9.7.4.1-1.el9"}, Redis: {"7.4": "7.4.5", "8.8": "8.8.6"},
		MongoDB: {"8.0": "8.0.40"}, ClickHouse: {"26.8": "26.8.73.10-alpine"},
	} {
		for want, raw := range said {
			if got, ok := ConfigVersion(engine, map[string]string{engine: raw}); !ok || got != want {
				t.Errorf("%s %q: %q %v", engine, raw, got, ok)
			}
		}
		if len(said) != len(Versions(engine)) {
			t.Error(engine, "has a version that is not covered")
		}
	}
	if v, ok := ConfigVersion(MySQL, map[string]string{"mysql": "innovation"}); ok {
		t.Error(v)
	}
}

// deploy cannot import the templates: its own table of ports must agree with them.
func TestDatabasePortsMatchTemplates(t *testing.T) {
	for engine, tmpl := range templates {
		if got := deploy.DatabasePort(engine); got != tmpl.Port {
			t.Errorf("%s: deploy.DatabasePort is %d, the template's port %d", engine, got, tmpl.Port)
		}
	}
}
