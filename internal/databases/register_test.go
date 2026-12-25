package databases

import (
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

func plainVar(name, value string) deploy.EnvVarOut {
	return deploy.EnvVarOut{Name: name, Value: &value}
}

func secretVar(name string) deploy.EnvVarOut { return deploy.EnvVarOut{Name: name, Secret: true} }

// A database that was made by hand, from a template or by adoption is recorded only when
// ServerDock can dump and upgrade it.
func TestWhatCanBeRegistered(t *testing.T) {
	postgres := func() (deploy.ServiceOut, []deploy.EnvVarOut) {
		return deploy.ServiceOut{Service: "p/db", ImageRef: "postgres:17.6-alpine", Strategy: "stop_first",
				Volumes: []deploy.VolumeOut{{Kind: "volume", Name: "db-data", Target: "/var/lib/postgresql/data"}}},
			[]deploy.EnvVarOut{secretVar("POSTGRES_PASSWORD"), plainVar("POSTGRES_USER", "umami"), plainVar("POSTGRES_DB", "stats")}
	}
	s, env := postgres()
	out, err := judge(s, env)
	if err != nil || out.Engine != "postgres" || out.Version != "17" || out.User != "umami" || out.DBName != "stats" {
		t.Fatalf("%+v %v", out, err)
	}
	// Without the two names Postgres uses its own.
	out, err = judge(s, env[:1])
	if err != nil || out.User != "postgres" || out.DBName != "postgres" {
		t.Fatalf("%+v %v", out, err)
	}
	mysql := deploy.ServiceOut{Service: "p/db", ImageRef: "mysql:8.4.6", Strategy: "stop_first",
		Volumes: []deploy.VolumeOut{{Kind: "volume", Name: "d", Target: "/var/lib/mysql"}}}
	mysqlEnv := []deploy.EnvVarOut{secretVar("MYSQL_ROOT_PASSWORD"), secretVar("MYSQL_PASSWORD"), plainVar("MYSQL_DATABASE", "wordpress"), plainVar("MYSQL_USER", "wordpress")}
	if out, err := judge(mysql, mysqlEnv); err != nil || out.Version != "8.4" || out.DBName != "wordpress" {
		t.Fatalf("%+v %v", out, err)
	}
	if _, err := judge(mysql, mysqlEnv[:2]); err == nil || !strings.Contains(err.Error(), "MYSQL_DATABASE") {
		t.Fatal(err)
	}
	redis := deploy.ServiceOut{Service: "p/r", ImageRef: "redis:7.4.5-alpine", Strategy: "stop_first", Command: deploy.RedisCommand,
		Volumes: []deploy.VolumeOut{{Kind: "volume", Name: "d", Target: "/data"}}}
	if _, err := judge(redis, []deploy.EnvVarOut{secretVar("REDIS_PASSWORD")}); err != nil {
		t.Fatal(err)
	}

	port := 8080
	for name, c := range map[string]struct {
		change func(*deploy.ServiceOut, *[]deploy.EnvVarOut)
		want   string
	}{
		"another image":    {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.ImageRef = "ghcr.io/acme/postgres:17" }, "official"},
		"no version":       {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.ImageRef = "postgres:alpine" }, "official"},
		"unknown version":  {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.ImageRef = "postgres:12.1" }, "official"},
		"a public port":    {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.PublicPort = &port }, "public port"},
		"two copies":       {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Replicas = 2 }, "more than one container"},
		"an extra process": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Processes = []deploy.Process{{}} }, "more than one container"},
		"an entrypoint": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) {
			s.Run = &deploy.RunOptions{Entrypoint: []string{"sh"}}
		}, "entrypoint"},
		"a user":    {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Run = &deploy.RunOptions{User: "0"} }, "entrypoint"},
		"a command": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Command = []string{"postgres"} }, "own command"},
		"a working directory": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) {
			s.Run = &deploy.RunOptions{WorkingDir: "/tmp"}
		}, "entrypoint"},
		"a read-only volume": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Volumes[0].ReadOnly = true }, "named volume"},
		"a mount beside": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) {
			s.Volumes = append(s.Volumes, deploy.VolumeOut{Kind: "bind", Path: "/srv/x", Target: "/docker-entrypoint-initdb.d"})
		}, "nothing else"},
		"no volume": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Volumes = nil }, "named volume"},
		"a folder":  {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) { s.Volumes[0].Kind = "bind" }, "named volume"},
		"a mount inside": {func(s *deploy.ServiceOut, _ *[]deploy.EnvVarOut) {
			s.Volumes = append(s.Volumes, deploy.VolumeOut{Kind: "volume", Name: "x", Target: "/var/lib/postgresql/data/x"})
		}, "nothing else mounted"},
		"no password": {func(_ *deploy.ServiceOut, e *[]deploy.EnvVarOut) { *e = (*e)[1:] }, "no password"},
		"no sign-in": {func(_ *deploy.ServiceOut, e *[]deploy.EnvVarOut) {
			*e = append(*e, plainVar("POSTGRES_HOST_AUTH_METHOD", "trust"))
		}, "scram"},
		"a secret name":  {func(_ *deploy.ServiceOut, e *[]deploy.EnvVarOut) { (*e)[1] = secretVar("POSTGRES_USER") }, "plain variable"},
		"an option name": {func(_ *deploy.ServiceOut, e *[]deploy.EnvVarOut) { (*e)[2] = plainVar("POSTGRES_DB", "-h") }, "lowercase letter"},
		"moved data":     {func(_ *deploy.ServiceOut, e *[]deploy.EnvVarOut) { *e = append(*e, plainVar("PGDATA", "/x")) }, "PGDATA"},
	} {
		s, env := postgres()
		c.change(&s, &env)
		if _, err := judge(s, env); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want %q, got %v", name, c.want, err)
		}
	}
	redis.Command = []string{"redis-server"}
	if _, err := judge(redis, []deploy.EnvVarOut{secretVar("REDIS_PASSWORD")}); err == nil {
		t.Error("a redis without a password command was taken")
	}
}
