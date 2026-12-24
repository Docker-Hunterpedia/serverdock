package localops

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const convInst = "0123456789abcdef0123456789abcdef"

// helperFake is the Docker a helper op sees. Unnamed methods panic.
type helperFake struct {
	HelperDocker
	volume  dockerapi.VolumeInfo
	list    []dockerapi.ContainerSummary
	info    map[string]dockerapi.ContainerInfo
	created int
	removed []string
	graces  []int
}

func (f *helperFake) VolumeInspect(context.Context, string) (dockerapi.VolumeInfo, error) {
	return f.volume, nil
}
func (f *helperFake) ImageInspect(_ context.Context, ref string) (dockerapi.ImageInfo, error) {
	return dockerapi.ImageInfo{ID: ref}, nil
}
func (f *helperFake) ContainerList(_ context.Context, o dockerapi.ListOptions) (out []dockerapi.ContainerSummary, _ error) {
	for _, c := range f.list {
		if o.All || c.State == "running" {
			ok := true
			for _, l := range o.Labels {
				k, v, _ := strings.Cut(l, "=")
				ok = ok && c.Labels[k] == v
			}
			if ok {
				out = append(out, c)
			}
		}
	}
	return out, nil
}
func (f *helperFake) ContainerInspect(_ context.Context, id string) (dockerapi.ContainerInfo, error) {
	i, ok := f.info[id]
	if !ok {
		return i, dockerapi.ErrNotFound
	}
	return i, nil
}
func (f *helperFake) ContainerCreate(context.Context, string, dockerapi.CreateSpec, func([]byte) error) (string, error) {
	f.created++
	return "", dockerapi.ErrNotFound
}
func (f *helperFake) Stop(_ context.Context, _ string, graceS int) error {
	f.graces = append(f.graces, graceS)
	return nil
}
func (f *helperFake) ContainerRemove(_ context.Context, id string) error {
	f.removed = append(f.removed, id)
	return nil
}

func TestConvertStartRefusesAVolumeInUse(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	volume := "sd-" + convInst[:8] + "-s7-data"
	labels := map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: convInst, agentops.LabelService: "7"}
	good := func() *helperFake {
		return &helperFake{volume: dockerapi.VolumeInfo{Driver: "local", Labels: labels}}
	}
	run := func(f *helperFake, engine string) error {
		raw, _ := json.Marshal(map[string]any{"deploy": 3, "service": 7, "volume": volume, "image": image, "version": "17", "engine": engine, "env": []string{"A=1"}})
		h := Handlers(Deps{Docker: f, Instance: convInst, Helpers: &Helpers{Docker: f}})
		_, err := h[agent.OpConvertStart](context.Background(), raw, nil)
		return err
	}
	other := good()
	other.list = []dockerapi.ContainerSummary{{ID: "h", State: "exited", Labels: map[string]string{
		agentops.LabelManaged: "1", agentops.LabelInstance: convInst, agentops.LabelConvert: "2", agentops.LabelConvertService: "7"}}}
	used := good()
	used.list = []dockerapi.ContainerSummary{{ID: "c", State: "running", Labels: labels}}
	used.info = map[string]dockerapi.ContainerInfo{"c": {State: dockerapi.ContainerState{Running: true}, Mounts: []dockerapi.ContainerMount{{Name: volume}}}}
	foreign := good()
	foreign.volume.Labels = map[string]string{}
	for name, c := range map[string]struct {
		f      *helperFake
		engine string
		code   string
	}{
		"another helper":       {other, "postgres", agent.CodeConflict},
		"a running container":  {used, "postgres", agent.CodeConflict},
		"not our volume":       {foreign, "postgres", agent.CodeRefusedUnowned},
		"mongodb has no step":  {good(), "mongodb", agent.CodeInvalid},
		"clickhouse has none":  {good(), "clickhouse", agent.CodeInvalid},
		"an unknown container": {good(), "oracle", agent.CodeInvalid},
	} {
		if err := run(c.f, c.engine); !agentops.IsCode(err, c.code) {
			t.Error(name, err)
		}
		if c.f.created != 0 {
			t.Error(name, "made a container")
		}
	}
}

func TestConvertEndSaysWhenAHelperDidNotStopCleanly(t *testing.T) {
	helper := func(id, deploy string) dockerapi.ContainerSummary {
		return dockerapi.ContainerSummary{ID: id, State: "running", Labels: map[string]string{
			agentops.LabelManaged: "1", agentops.LabelInstance: convInst, agentops.LabelConvert: deploy, agentops.LabelConvertService: "7"}}
	}
	end := func(f *helperFake, deploy int) (any, error) {
		raw, _ := json.Marshal(map[string]any{"service": 7, "deploy": deploy})
		return Handlers(Deps{Docker: f, Instance: convInst, Helpers: &Helpers{Docker: f}})[agent.OpConvertEnd](context.Background(), raw, nil)
	}
	f := &helperFake{list: []dockerapi.ContainerSummary{helper("a", "2"), helper("b", "3")},
		info: map[string]dockerapi.ContainerInfo{"a": {State: dockerapi.ContainerState{ExitCode: 137}}, "b": {}}}
	if out, err := end(f, 3); err != nil || out.(agentops.ConvertEndResult).Removed != 1 || f.removed[0] != "b" {
		t.Error(out, err, f.removed)
	}
	if _, err := end(f, 2); err == nil {
		t.Error("a killed helper counted as stopped cleanly")
	}
	// Clean-up before a start only asks that none is left.
	f.removed = nil
	if _, err := end(f, 0); err != nil || len(f.removed) != 2 {
		t.Error(err, f.removed)
	}
}

func TestTally(t *testing.T) {
	count := func(s ...string) tally {
		x := tally{sum: sha256.New()}
		for _, p := range s {
			_, _ = x.Write([]byte(p))
		}
		return x
	}
	got := count("public.a|b|1", "00\ns.p|2\nt\t3\n#routines\t9\n")
	if got.items != 3 || got.rows != 105 {
		t.Error(got.items, got.rows)
	}
}

// A load that made a user, or took one away, is told apart from one that did neither.
func TestChangedServerState(t *testing.T) {
	before := []string{"role|app|t", "pg_hba.conf|host all all all scram-sha-256"}
	if got := changed(before, before); got != "" {
		t.Fatal(got)
	}
	if got := changed(before, append([]string{"role|evil|t"}, before...)); got != "added or changed: role evil" {
		t.Fatal(got)
	}
	if got := changed(before, before[:1]); !strings.HasPrefix(got, "removed: pg_hba.conf") {
		t.Fatal(got)
	}
}

type failingDumps struct{ Dumps }

func (failingDumps) Load(context.Context, agentops.BackupArgs) error {
	return errors.New("the client lost the connection")
}

// The service's memory limit ends the new server, and the client only sees its connection drop.
func TestConvertLoadSaysWhenTheNewDatabaseRanOutOfMemory(t *testing.T) {
	f := &helperFake{list: []dockerapi.ContainerSummary{{ID: "h", State: "running", Labels: map[string]string{
		agentops.LabelManaged: "1", agentops.LabelInstance: convInst, agentops.LabelConvert: "3", agentops.LabelConvertService: "7"}}},
		info: map[string]dockerapi.ContainerInfo{"h": {State: dockerapi.ContainerState{Running: true, OOMKilled: true}}}}
	raw, _ := json.Marshal(map[string]any{"deploy": 3, "service": 7, "key": "p/x.sdb", "data_key": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"dump_bytes": 1, "dump_sha256": strings.Repeat("a", 64), "raw_bytes": 1, "dump": agentops.DumpSpec{Engine: "redis", Cmd: []string{"x"}},
		"target": agentops.TargetArgs{Kind: agentops.TargetLocal, Local: &agentops.LocalTarget{Dir: "/x", Marker: "m"}}})
	_, err := Handlers(Deps{Docker: f, Instance: convInst, Helpers: &Helpers{Docker: f, Dumps: failingDumps{}}})[agent.OpConvertLoad](context.Background(), raw, nil)
	if !agentops.IsCode(err, agent.CodeOutOfMemory) {
		t.Fatal(err)
	}
	// Its volume is thrown away: the old version does not wait five minutes for it.
	if len(f.graces) != 1 || f.graces[0] != discardStopS || len(f.removed) != 1 {
		t.Fatal(f.graces, f.removed)
	}
}

// removing is a Docker in which another request is removing the helper already.
type removing struct{ *helperFake }

func (f removing) ContainerRemove(_ context.Context, id string) error {
	delete(f.info, id)
	return dockerapi.ErrConflict
}

// A cancelled step removes its helper while the delete of the service asks for the same.
func TestConvertEndWaitsForARemovalUnderWay(t *testing.T) {
	f := &helperFake{list: []dockerapi.ContainerSummary{{ID: "a", State: "running", Labels: map[string]string{
		agentops.LabelManaged: "1", agentops.LabelInstance: convInst, agentops.LabelConvert: "2", agentops.LabelConvertService: "7"}}},
		info: map[string]dockerapi.ContainerInfo{"a": {}}}
	d := removing{f}
	raw, _ := json.Marshal(map[string]any{"service": 7})
	if _, err := Handlers(Deps{Docker: d, Instance: convInst, Helpers: &Helpers{Docker: d}})[agent.OpConvertEnd](context.Background(), raw, nil); err != nil {
		t.Fatal(err)
	}
}

// What a start-up or a delete removes on a new, discarded volume is not waited for: its server
// may sit on a full disk, and every service's state waits behind it.
func TestConvertEndGivesANewVolumesHelperAShortGrace(t *testing.T) {
	for _, c := range []struct {
		discard bool
		deploy  int
		want    int
	}{{true, 0, discardStopS}, {false, 0, helperStopS}, {true, 2, helperStopS}} {
		labels := map[string]string{agentops.LabelManaged: "1", agentops.LabelInstance: convInst, agentops.LabelConvert: "2", agentops.LabelConvertService: "7"}
		if c.discard {
			labels[policy.LabelConvertNew] = "1"
		}
		f := &helperFake{list: []dockerapi.ContainerSummary{{ID: "a", State: "running", Labels: labels}}, info: map[string]dockerapi.ContainerInfo{"a": {}}}
		raw, _ := json.Marshal(map[string]any{"service": 7, "deploy": c.deploy})
		if _, err := Handlers(Deps{Docker: f, Instance: convInst, Helpers: &Helpers{Docker: f}})[agent.OpConvertEnd](context.Background(), raw, nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.graces, []int{c.want}) {
			t.Errorf("new %v, deploy %d: %v, want %d", c.discard, c.deploy, f.graces, c.want)
		}
	}
}
