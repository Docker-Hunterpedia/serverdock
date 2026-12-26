package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0046 C: the server's mode decides what an enrolled agent shows and removes.

var (
	broughtID = "sha256:" + hexid(101) // on the own list
	theirsID  = "sha256:" + hexid(102)
)

// foreign are the words of everything that is not ServerDock's on the test server.
var foreign = []string{"private-db", "secret-data", "their-net", hexid(102), hexid(202), hexid(302)}

type modeRig struct {
	*rig
	removed []string
	mode    string // the mode the agent takes it for
}

// ownList is what own-images.json holds now.
func (g *modeRig) ownList() string {
	raw, err := os.ReadFile(ownImagesFile(g.deps.PulledFile))
	if err != nil {
		g.t.Fatal(err)
	}
	return string(raw)
}

// newModeRig is an enrolled agent in mode; files are written beside pulled.json before it
// starts.
func newModeRig(t *testing.T, mode string, files ...map[string]string) *modeRig {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "own-images.json"), []byte(`["`+broughtID+`"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		for name, content := range f {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	shown := DockerPageOwn
	if mode == DockerPageView || mode == DockerPageClean {
		shown = mode
	}
	g := &modeRig{mode: shown, rig: newRigMode(t, agent.ModeEnrolled, func(d *Deps) {
		d.Remote, d.DockerPage, d.PulledFile = true, mode, filepath.Join(dir, "pulled.json")
	})}
	ours := `"serverdock.instance":"` + testInstance + `"`
	m := http.NewServeMux()
	m.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"Id":"%s","Names":["/sd-web"],"ImageID":"%s","State":"exited","Created":1,"Labels":{%s},"Mounts":[{"Type":"volume","Name":"ours-data"},{"Type":"volume","Name":"secret-data"}],"NetworkSettings":{"Networks":{"their-net":{"NetworkID":"%s"}}}},
			{"Id":"%s","Names":["/private-db"],"ImageID":"%s","State":"exited","Created":1,"Labels":{},"Mounts":[{"Type":"volume","Name":"secret-data"}]}]`,
			hexid(201), broughtID, ours, hexid(302), hexid(202), theirsID)
	})
	m.HandleFunc("GET /images/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"Id":"%s","RepoTags":["nginx:1"],"Size":10},{"Id":"%s","RepoTags":["postgres:9"],"Size":20}]`, broughtID, theirsID)
	})
	m.HandleFunc("GET /images/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		tag := "nginx:1"
		if r.PathValue("id") == theirsID {
			tag = "postgres:9"
		}
		_, _ = fmt.Fprintf(w, `{"Id":"%s","RepoTags":["%s"]}`, r.PathValue("id"), tag)
	})
	m.HandleFunc("DELETE /images/{id...}", func(w http.ResponseWriter, r *http.Request) {
		g.removed = append(g.removed, r.PathValue("id"))
		_, _ = io.WriteString(w, `[]`)
	})
	m.HandleFunc("GET /volumes", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"Volumes":[{"Name":"ours-data","Driver":"local","CreatedAt":"2026-01-02T03:04:05Z","Labels":{%s}},{"Name":"secret-data","Driver":"local","CreatedAt":"2026-01-02T03:04:05Z"}]}`, ours)
	})
	m.HandleFunc("GET /networks", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"Id":"%s","Name":"ours-net","Driver":"bridge","Labels":{%s}},{"Id":"%s","Name":"their-net","Driver":"bridge"}]`, hexid(301), ours, hexid(302))
	})
	m.HandleFunc("GET /system/df", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"LayersSize":30,"Images":[{"Id":"%s","Size":10},{"Id":"%s","Size":20}],"Containers":[],"BuildCache":[],
			"Volumes":[{"Name":"ours-data","Labels":{%s},"UsageData":{"Size":5,"RefCount":1}},{"Name":"secret-data","UsageData":{"Size":7,"RefCount":1}}]}`, broughtID, theirsID, ours)
	})
	m.HandleFunc("GET /version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"Version":"27.0.1","ApiVersion":"1.46"}`)
	})
	m.HandleFunc("GET /info", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"MemTotal":1,"NCPU":1}`) })
	g.fd.extra = m
	return g
}

// everything asks every read the panel has and returns the answers as one text.
func (g *modeRig) everything() string {
	g.t.Helper()
	ctx := g.t.Context()
	var out []any
	add := func(what string, v any, err error) {
		if err != nil {
			g.t.Fatalf("%s: %v", what, err)
		}
		out = append(out, v)
	}
	inv, err := g.cl.InventoryWithMode(ctx)
	add("inventory", inv, err)
	vs, err := g.cl.VolumeSizes(ctx)
	add("volume sizes", vs, err)
	// A preview is for removing, which the mode own offers nothing of; view lets the reads pass.
	stopped, err := g.cl.PreviewStopped(ctx)
	if g.mode == DockerPageOwn {
		for what, err := range map[string]error{"stopped": err, "cache": second(g.cl.PreviewBuildCache(ctx, time.Now())),
			"users": second(g.cl.PreviewUsers(ctx, KindImages, []string{broughtID}))} {
			if !IsCode(err, agent.CodeConflict) {
				g.t.Errorf("own: the preview of %s answered: %v", what, err)
			}
		}
	} else {
		add("stopped", stopped, err)
		cache, err := g.cl.PreviewBuildCache(ctx, time.Now())
		add("cache", cache, err)
		users, err := g.cl.PreviewUsers(ctx, KindImages, []string{broughtID})
		add("users", users, err)
	}
	du, err := g.cl.DiskUsage(ctx)
	add("disk", du, err)
	// Nothing asks an enrolled server for this op: it is not served, in any mode.
	if il, err := g.cl.ImageList(ctx); err == nil {
		g.t.Errorf("image_list is served: %+v", il)
	}
	raw, _ := json.Marshal(out)
	return string(raw)
}

func TestOwnShowsOnlyWhatIsServerDocks(t *testing.T) {
	g := newModeRig(t, "")
	all := g.everything()
	for _, word := range foreign {
		if strings.Contains(all, word) {
			t.Errorf("a hostile panel learns of %q: %s", word, all)
		}
	}
	for _, word := range []string{"sd-web", "ours-data", "ours-net", broughtID, `"mode":"own"`} {
		if !strings.Contains(all, word) {
			t.Errorf("%q is missing: %s", word, all)
		}
	}
}

func TestViewShowsEverythingAndRemovesNothingForeign(t *testing.T) {
	g := newModeRig(t, DockerPageView)
	all := g.everything()
	for _, word := range append(foreign[:4:4], `"mode":"view"`) {
		if !strings.Contains(all, word) {
			t.Errorf("%q is missing: %s", word, all)
		}
	}
}

func TestWhatAnEnrolledServerLetsGo(t *testing.T) {
	for mode, foreignGoes := range map[string]bool{"": false, DockerPageView: false, DockerPageClean: true, "clear": false} {
		g := newModeRig(t, mode)
		// image_remove: only what this agent brought, in every mode.
		if err := g.cl.ImageRemove(t.Context(), theirsID); !IsCode(err, agent.CodeConflict) {
			t.Errorf("%q: image_remove of a foreign image: %v", mode, err)
		}
		if err := g.cl.ImageRemove(t.Context(), broughtID); err != nil || !slices.Equal(g.removed, []string{broughtID}) {
			t.Errorf("%q: image_remove of an own image: %v %v", mode, err, g.removed)
		}
		g.removed = nil
		a := RemoveForeignArgs{Kind: KindImages, Ref: theirsID, Fingerprint: "x", InstanceID: testInstance}
		res, err := g.cl.RemoveForeign(t.Context(), a)
		if foreignGoes != (err == nil) {
			t.Errorf("%q: remove_foreign: %+v %v", mode, res, err)
		}
		if !foreignGoes && len(g.removed) != 0 {
			t.Errorf("%q: removed %v", mode, g.removed)
		}
		// Forgotten once removed: brought by somebody else when it comes back.
		if err := g.cl.ImageRemove(t.Context(), broughtID); !IsCode(err, agent.CodeConflict) {
			t.Errorf("%q: the removed image is still on the list: %v", mode, err)
		}
	}
}

// docker_remove_foreign never takes what the agent brought, whatever the panel says: here an
// image that no container uses, asked with the right fingerprint.
func TestCleanKeepsWhatTheAgentBrought(t *testing.T) {
	unused := "sha256:" + hexid(103)
	g := newModeRig(t, DockerPageClean, map[string]string{"own-images.json": `["` + broughtID + `","` + unused + `"]`})
	res, err := g.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: KindImages, Ref: unused,
		Fingerprint: dockerapi.TagsHash([]string{"nginx:1"}), InstanceID: testInstance})
	if err != nil || res.Outcome != OutcomeKept || res.Reason != "it is ServerDock's" || len(g.removed) != 0 {
		t.Fatalf("%+v %v %v", res, err, g.removed)
	}
}

// An image that was on the server before the pull is not ServerDock's.
func TestAPulledImageIsOwnOnlyWhenItWasNotThere(t *testing.T) {
	for name, c := range map[string]struct {
		before string
		own    bool
	}{"new": {`[]`, true}, "there before": {`[{"Id":"` + imgID + `"}]`, false}} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			r := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote, d.PulledFile = true, filepath.Join(dir, "pulled.json") })
			r.fd.imagesJSON = c.before
			r.fd.addImage("nginx:1", imgID)
			if _, err := r.cl.ImagePull(t.Context(), "nginx:1", 0, nil); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(filepath.Join(dir, "own-images.json"))
			if strings.Contains(string(raw), imgID) != c.own {
				t.Fatalf("own list %s", raw)
			}
		})
	}
}

// server_ops/1 is what tells the panel that the Docker ops answer.
func TestAnEnrolledAgentAnnouncesTheDockerOps(t *testing.T) {
	g := newModeRig(t, "")
	info, _, err := g.cl.ServerInfo(t.Context())
	if err != nil || !slices.Contains(info.Caps, agent.CapServerOps) {
		t.Fatalf("%v %v", info.Caps, err)
	}
	local := newRig(t)
	infoDocker(local.fd)
	if info, _, err := local.cl.ServerInfo(t.Context()); err != nil || slices.Contains(info.Caps, agent.CapServerOps) {
		t.Fatalf("local: %v %v", info.Caps, err)
	}
}

// An answer of another type than the gate filters is refused, not passed on.
func TestTheGateRefusesAnAnswerItCannotLimit(t *testing.T) {
	h := &handlers{Deps: Deps{Remote: true}, own: &pulledSet{}}
	for op, gate := range h.dockerGates() {
		if op == agent.OpDockerRemove || op == agent.OpImageRemove {
			continue
		}
		f := gate(func(context.Context, json.RawMessage, *agent.Out) (any, error) { return &InventoryResult{}, nil })
		v, err := f(context.Background(), json.RawMessage(`{}`), nil)
		if v != nil && !reflect.ValueOf(v).IsZero() || !isOpCode(err, agent.CodeConflict) {
			t.Errorf("%s gave %T, %v", op, v, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

func isOpCode(err error, code string) bool {
	var oe *agent.OpError
	return errors.As(err, &oe) && oe.Code == code
}

// What root removed by hand is not ServerDock's when it comes back.
func TestAnImageRemovedByHandIsForgotten(t *testing.T) {
	g := newModeRig(t, "")
	inner := g.fd.extra
	m := http.NewServeMux()
	m.HandleFunc("GET /images/json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"Id":"%s","RepoTags":["postgres:9"],"Size":20}]`, theirsID)
	})
	m.Handle("/", inner)
	g.fd.extra = m
	inv, err := g.cl.InventoryWithMode(t.Context())
	if err != nil || len(inv.OwnImages) != 0 {
		t.Fatalf("own list %v %v", inv.OwnImages, err)
	}
	raw, err := os.ReadFile(ownImagesFile(g.deps.PulledFile))
	if err != nil || strings.Contains(string(raw), broughtID) {
		t.Fatalf("%s %v", raw, err)
	}
}

// On a server with more than the list holds, the cut never hides what is ServerDock's.
func TestOwnIsFilteredBeforeTheCut(t *testing.T) {
	g := newModeRig(t, "")
	var b strings.Builder
	for i := range dockerapi.InvMaxVolumes + 1 {
		fmt.Fprintf(&b, `{"Name":"theirs-%d","Driver":"local"},`, i)
	}
	inner := g.fd.extra
	m := http.NewServeMux()
	m.HandleFunc("GET /volumes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"Volumes":[%s{"Name":"ours-data","Driver":"local","Labels":{"serverdock.instance":"%s"}}]}`, b.String(), testInstance)
	})
	m.Handle("/", inner)
	g.fd.extra = m
	inv, err := g.cl.InventoryWithMode(t.Context())
	if err != nil || len(inv.Volumes.Items) != 1 || inv.Volumes.Items[0].Name != "ours-data" || inv.Volumes.Truncated || inv.Volumes.Total != 1 {
		t.Fatalf("%+v %v", inv.Volumes, err)
	}
}

// What is ServerDock's by its name or its labels, without an instance label.
func TestOwnByNameAndByTheBuilderAndTunnelLabels(t *testing.T) {
	h := &handlers{Deps: Deps{Instance: testInstance}}
	short := testInstance[:8]
	for name, want := range map[string]bool{
		"sd-" + short + "-s1-data": true, "sd-ffffffff-s1-data": false, "data": false, "sd-" + short + "-x": false,
	} {
		if h.ownVolume(dockerapi.InvVolume{Name: name}) != want {
			t.Errorf("volume %s: want %v", name, want)
		}
	}
	for name, want := range map[string]bool{
		policy.AppNetworkName(testInstance): true, policy.ProjectNetworkName(testInstance, 7): true, "their-net": false,
	} {
		if h.ownNetwork(dockerapi.InvNetwork{Name: name}) != want {
			t.Errorf("network %s: want %v", name, want)
		}
	}
	for label, want := range map[string]bool{LabelInstance: true, build.LabelBuilder: true, "serverdock.tunnel": true, "other": false} {
		facts := dockerapi.SDFacts{Labels: map[string]string{label: testInstance}}
		if h.ownLabels(facts) != want {
			t.Errorf("label %s: want %v", label, want)
		}
	}
	if h.ownLabels(dockerapi.SDFacts{Labels: map[string]string{LabelInstance: testInstance}, Dropped: true}) {
		t.Error("labels that were cut are trusted")
	}
}

// Without the whole list from before a pull, nothing pulled counts as brought.
func TestACutImageListBeforeAPullMakesNothingOwn(t *testing.T) {
	dir := t.TempDir()
	r := newRigMode(t, agent.ModeEnrolled, func(d *Deps) { d.Remote, d.PulledFile = true, filepath.Join(dir, "pulled.json") })
	var b strings.Builder
	for i := range 2100 {
		fmt.Fprintf(&b, `{"Id":"sha256:%s"},`, hexid(3000+i))
	}
	r.fd.imagesJSON = "[" + strings.TrimSuffix(b.String(), ",") + "]"
	r.fd.addImage("nginx:1", imgID)
	if _, err := r.cl.ImagePull(t.Context(), "nginx:1", 0, nil); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(filepath.Join(dir, "own-images.json")); strings.Contains(string(raw), imgID) {
		t.Fatalf("own list %s", raw)
	}
}

// No removal while a load holds the image lock, or while a load of that name is not settled.
func TestAnImageBeingLoadedIsKept(t *testing.T) {
	held := &handlers{Deps: Deps{Remote: true}, imageLock: make(chan struct{}, 1)}
	held.imageLock <- struct{}{}
	_, err := held.removeBrought(t.Context(), json.RawMessage(`{"image_id":"`+broughtID+`"}`), nil, nil)
	if KeptReason(err) != msgImageBusy {
		t.Fatalf("locked: %v", err)
	}
	const ref = "serverdock.invalid/s1:b1"
	g := newModeRig(t, "", map[string]string{"built.json": fmt.Sprintf(`[{"ref":"%s","added":%d}]`, ref, time.Now().Unix())})
	m := http.NewServeMux()
	m.HandleFunc("GET /images/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"Id":"%s","RepoTags":["%s"]}`, r.PathValue("id"), ref)
	})
	m.Handle("/", g.fd.extra)
	g.fd.extra = m
	if err := g.cl.ImageRemove(t.Context(), broughtID); KeptReason(err) != msgImageBusy || len(g.removed) != 0 {
		t.Fatalf("loading: %v %v", err, g.removed)
	}
}

// An image this agent built and loaded is its own, by id, without ever having been pulled.
func TestABuiltImageIsOnTheOwnList(t *testing.T) {
	g := newModeRig(t, "", map[string]string{"built.json": `[{"ref":"serverdock.invalid/s1:b1","id":"` + theirsID + `"}]`})
	inv, err := g.cl.InventoryWithMode(t.Context())
	if err != nil || !slices.Contains(inv.OwnImages, theirsID) || !slices.ContainsFunc(inv.Images.Items, func(i dockerapi.InvImage) bool { return i.ID == theirsID }) {
		t.Fatalf("%+v %v", inv, err)
	}
}

// An image that was removed by hand is forgotten when its removal finds it gone.
func TestARemovalThatFindsNothingForgetsTheImage(t *testing.T) {
	g := newModeRig(t, "")
	m := http.NewServeMux()
	m.HandleFunc("GET /images/{id}/json", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"no such image"}`)
	})
	m.Handle("/", g.fd.extra)
	g.fd.extra = m
	if err := g.cl.ImageRemove(t.Context(), broughtID); !IsCode(err, agent.CodeNotFound) || strings.Contains(g.ownList(), broughtID) {
		t.Fatalf("%v %s", err, g.ownList())
	}
}

// The panel takes no answer of an agent whose mode or own list it cannot read.
func TestAnInventoryWithAnUnknownModeOrBadOwnListIsRefused(t *testing.T) {
	for name, res := range map[string]InventoryResult{
		"mode":       {Mode: "all"},
		"no mode":    {},
		"own images": {Mode: DockerPageOwn, OwnImages: []string{"nginx"}},
	} {
		if _, err := NewClient(fixed{emptyLists(res)}).InventoryWithMode(t.Context()); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// fixed is a caller whose every answer is v.
type fixed struct{ v any }

func (a fixed) Call(context.Context, string, any, func(agent.Line)) (json.RawMessage, error) {
	return json.Marshal(a.v)
}

func emptyLists(v InventoryResult) InventoryResult {
	v.Containers.Items, v.Images.Items = []dockerapi.InvContainer{}, []dockerapi.InvImage{}
	v.Volumes.Items, v.Networks.Items = []dockerapi.InvVolume{}, []dockerapi.InvNetwork{}
	return v
}

// Names can be guessed, ids cannot: in the mode own a server answers for an image by its id
// only, so the panel cannot ask what else the machine holds (security review of 46-C, A3).
func TestAnImageIsInspectedByNameOnlyWhereTheModeShowsIt(t *testing.T) {
	for _, mode := range []string{"", DockerPageView, DockerPageClean} {
		g := newModeRig(t, mode)
		g.fd.addImage("private.example.com/payroll:7", imgID)
		_, err := g.cl.ImageInspect(t.Context(), "private.example.com/payroll:7", false)
		if mode == "" && !IsCode(err, agent.CodeInvalid) || mode != "" && err != nil {
			t.Errorf("%q by name: %v", mode, err)
		}
		if _, err := g.cl.ImageInspect(t.Context(), imgID, true); err != nil {
			t.Errorf("%q by id: %v", mode, err)
		}
	}
}
