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
		"postgres": "", "postgres:latest": "", "postgres:alpine": "", "postgres:17@sha256:x": "", "ghcr.io/x/postgres:17": "",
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
