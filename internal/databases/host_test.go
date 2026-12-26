package databases

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

const (
	newCPU = "flags\t\t: fpu movbe avx f16c fma abm bmi1 avx2 bmi2\n"
	oldCPU = "flags\t\t: fpu sse4_2\n"
)

func server(totalMB int64, kernel, cpu string) Host {
	return Host{Arch: "amd64", CPUInfo: []byte(cpu), Kernel: kernel, TotalMB: totalMB}
}

func TestOffer(t *testing.T) {
	for _, c := range []struct {
		host            Host
		engine, version string
		refused, warned string
	}{
		{server(1399, "6.18.0", newCPU), MongoDB, "", "at least 1400 MiB", ""},
		{server(1400, "6.18.0", newCPU), MongoDB, "", "", "little memory"},
		{server(1800, "6.18.0", newCPU), MongoDB, "", "", ""},
		{server(8000, "6.19.0", newCPU), MongoDB, "", "MongoDB 8 does not start on Linux 6.19.0", ""},
		{server(8000, "7.0.13", newCPU), MongoDB, "", "7.0.14 or later", ""},
		{server(8000, "7.0.13", newCPU), MongoDB, "7.0", "", "31 August 2027"},
		{server(8000, "7.0.14", newCPU), MongoDB, "7.0", "offered only", ""},
		{server(8000, "7.0.0-28-generic", newCPU), MongoDB, "", "", "does not show"},
		{server(8000, "6.18.0", oldCPU), MongoDB, "", "lacks what MongoDB needs: avx", ""},
		{server(8000, "6.18.0", ""), MongoDB, "", "cannot be read", ""},
		{server(0, "6.18.0", newCPU), MongoDB, "", "memory cannot be read", ""},
		{server(1799, "6.18.0", newCPU), ClickHouse, "", "at least 1800 MiB", ""},
		{server(1900, "7.0.5", newCPU), ClickHouse, "", "", "Restore tests"},
		{server(3599, "6.18.0", newCPU), ClickHouse, "", "", "32 GB"},
		{server(3600, "6.18.0", newCPU), ClickHouse, "", "", ""},
		{server(8000, "6.18.0", oldCPU), ClickHouse, "", "avx2", ""},
		{server(100, "7.0.5", ""), Postgres, "", "", ""},
	} {
		refused, warnings := c.host.offer(c.engine, c.version)
		all := strings.Join(warnings, " ")
		if (c.refused == "") != (refused == "") || !strings.Contains(refused, c.refused) || !strings.Contains(all, c.warned) || c.warned == "" && c.refused == "" && all != "" {
			t.Errorf("%s %s %d %s: %q %q", c.engine, c.version, c.host.TotalMB, c.host.Kernel, refused, all)
		}
	}
}

func TestEngineOffers(t *testing.T) {
	offers := func(h Host) (out []string) {
		for _, e := range (Deps{Host: func() Host { return h }}).engines() {
			out = append(out, e.Engine+":"+e.Version+":"+map[bool]string{true: "no", false: "yes"}[e.Refused != ""])
		}
		return out
	}
	if got := offers(server(8000, "6.18.0", newCPU)); !slices.Equal(got, []string{"mongodb::yes", "clickhouse::yes"}) {
		t.Error(got)
	}
	if got := offers(server(8000, "6.19.0", newCPU)); !slices.Equal(got, []string{"mongodb::no", "mongodb:7.0:yes", "clickhouse::yes"}) {
		t.Error(got)
	}
}

func TestCheckImage(t *testing.T) {
	for image, ok := range map[string]bool{
		"mongo:8.0.40": true, "mongo:8.0.37": true, "mongo:8.0.36": false, "docker.io/library/mongo:8.0.20-noble": false,
		"mongo:7.0.50": true, "mongo:8": true, "example.com/mongo:8.0.1": true, "mongo:8.0.1@sha256:x": false,
	} {
		if err := CheckImage(MongoDB, image); (err == nil) != ok {
			t.Error(image, err)
		}
	}
	if err := CheckImage(Postgres, "mongo:8.0.1"); err != nil {
		t.Error(err)
	}
}

func TestCreateMongoDBAndClickHouse(t *testing.T) {
	g := newRig(t)
	for _, e := range []string{MongoDB, ClickHouse} {
		out, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": e, "engine": e})
		if err != nil {
			t.Fatalf("%s: %v", e, err)
		}
		if co := out.(CreateOut); co.Database.DBName != "app" || !strings.Contains(co.Database.URL, "<password>") {
			t.Fatalf("%+v", co)
		}
		so, err := g.call(admin(), "services.get", map[string]any{"service": "shop/" + e})
		if err != nil {
			t.Fatal(err)
		}
		s := so.(deploy.ServiceOut)
		if s.ImageRef != templates[e].Image || s.MemoryMB != MemoryLimitMB(e) || s.Health.TimeoutS != 600 || s.PublicPort != nil {
			t.Fatalf("%s: %+v", e, s)
		}
		var version string
		if err := g.st.R.QueryRow(`SELECT x.engine_version FROM databases x JOIN services s ON s.id = x.service_id WHERE s.name = ?`, e).Scan(&version); err != nil || version != Versions(e)[0].Version {
			t.Fatal(version, err)
		}
	}
	files, err := g.call(admin(), "services.files_get", map[string]any{"service": "shop/clickhouse"})
	if err != nil || len(files.(deploy.FilesGetOut).Files) != 2 {
		t.Fatalf("%v %+v", err, files)
	}
}

func TestCreateRefusals(t *testing.T) {
	host := server(2000, "6.18.0", newCPU)
	g := newRig(t, func() Host { return host })
	// ClickHouse alone fits (1024 of 1600); MongoDB beside it does not.
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "ch", "engine": "clickhouse"}); err != nil {
		t.Fatal(err)
	}
	_, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "mg", "engine": "mongodb"})
	if !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), "add up to 1792 MiB") {
		t.Fatal(err)
	}
	var n int
	g.st.R.QueryRowContext(context.Background(), `SELECT count(*) FROM services`).Scan(&n)
	if n != 1 {
		t.Fatal("a refused database left a service behind", n)
	}
	// Another engine is warned, not refused, and a database without a limit is named.
	host.TotalMB = 1800
	out, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "pg", "engine": "postgres"})
	if err != nil || len(out.(CreateOut).Warnings) != 0 {
		t.Fatal(out, err)
	}
	host.TotalMB = 1300
	out, err = g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "pg2", "engine": "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if w := strings.Join(out.(CreateOut).Warnings, " "); !strings.Contains(w, "Not counted, having no limit: p/pg.") {
		t.Fatal(w)
	}
	for _, in := range []map[string]any{
		{"project": "p", "name": "x", "engine": "clickhouse", "db_name": "other"},
		{"project": "p", "name": "x", "engine": "postgres", "version": "7.0"},
		{"project": "p", "name": "x", "engine": "mongodb", "version": "8.0"},
	} {
		if _, err := g.call(admin(), "databases.create", in); !errors.Is(err, actions.ErrInvalidInput) {
			t.Error(in, err)
		}
	}
}

func TestCreateMongoDB7OnABrokenKernel(t *testing.T) {
	g := newRig(t, func() Host { return server(8000, "7.0.5", newCPU) })
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "mg", "engine": "mongodb"}); !errors.Is(err, actions.ErrConflict) {
		t.Fatal(err)
	}
	out, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "mg", "engine": "mongodb", "version": "7.0"})
	if err != nil || out.(CreateOut).Database.Image != "mongo:7.0.50" {
		t.Fatal(out, err)
	}
	var version string
	g.st.R.QueryRow(`SELECT engine_version FROM databases`).Scan(&version)
	if version != "7.0" {
		t.Fatal(version)
	}
}

func TestListNamesTheKernel(t *testing.T) {
	host := server(8000, "6.18.0", newCPU)
	g := newRig(t, func() Host { return host })
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "p", "name": "mg", "engine": "mongodb"}); err != nil {
		t.Fatal(err)
	}
	problem := func() string {
		out, err := g.call(admin(), "databases.list", map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		return out.(ListOut).Databases[0].Problem
	}
	if p := problem(); p != "" {
		t.Fatal(p)
	}
	host.Kernel = "7.0.5"
	if p := problem(); !strings.HasPrefix(p, "MongoDB 8 does not start on Linux 7.0.5.") {
		t.Fatal(p)
	}
}

// A new ClickHouse reports nothing to its maker and bounds its logs; MongoDB's shell asks
// for no updates.
func TestSettingsFiles(t *testing.T) {
	text := func(engine string) (all string) {
		for _, f := range deploy.DatabaseSettingsFiles(engine) {
			all += f.Content
		}
		return all
	}
	for _, want := range []string{"<enabled>false</enabled>", "<send_logical_errors>false</send_logical_errors>", "<level>warning</level>",
		"<size>10M</size>", "<count>3</count>", "<ttl>event_date + INTERVAL 3 DAY DELETE</ttl>", `<part_log remove="1"/>`, `<query_metric_log remove="1"/>`} {
		if !strings.Contains(text(ClickHouse), want) {
			t.Error("clickhouse:", want)
		}
	}
	if !strings.Contains(text(MongoDB), `updateURL: ""`) || deploy.DatabaseSettingsFiles(Postgres) != nil {
		t.Error(text(MongoDB))
	}
}

func TestMongoDBOwnDatabasesAreRefused(t *testing.T) {
	for _, name := range []string{"admin", "config", "local"} {
		if err := (CreateIn{Project: "p", Name: "db", Engine: MongoDB, DBName: name}).Validate(); err == nil {
			t.Error(name, "was accepted")
		}
	}
	if err := (CreateIn{Project: "p", Name: "db", Engine: Postgres, DBName: "local"}).Validate(); err != nil {
		t.Error(err)
	}
}

// A clone runs beside its original, so it is judged as another database.
func TestCloneCheck(t *testing.T) {
	g := newRig(t)
	if _, err := g.call(admin(), "databases.create", map[string]any{"project": "shop", "name": "docs", "engine": MongoDB}); err != nil {
		t.Fatal(err)
	}
	check := func(h Host, project int64) error {
		return CloneCheck(g.st, func() Host { return h })(context.Background(), project)
	}
	if err := check(server(8000, "6.18.0", newCPU), 1); err != nil {
		t.Error(err)
	}
	for what, c := range map[string]struct {
		h     Host
		words string
	}{
		"the sum":    {server(1900, "6.18.0", newCPU), "would add up to 1536 MiB"},
		"the kernel": {server(8000, "7.0.5", newCPU), "does not start"},
		"the memory": {server(1000, "6.18.0", newCPU), "at least"},
	} {
		if err := check(c.h, 1); !errors.Is(err, actions.ErrConflict) || !strings.Contains(err.Error(), c.words) {
			t.Error(what, err)
		}
	}
	// A project without a database is not judged.
	if err := check(server(100, "7.0.5", newCPU), 99); err != nil {
		t.Error(err)
	}
}

func TestMySQLsOwnDatabasesAreRefused(t *testing.T) {
	for _, name := range []string{"mysql", "sys", "information_schema", "performance_schema"} {
		if err := (CreateIn{Project: "p", Name: "db", Engine: MySQL, DBName: name}).Validate(); err == nil {
			t.Error(name, "was accepted")
		}
	}
	if err := (CreateIn{Project: "p", Name: "db", Engine: Postgres, DBName: "mysql"}).Validate(); err != nil {
		t.Error(err)
	}
}
