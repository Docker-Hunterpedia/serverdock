package agentops

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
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
}

func newModeRig(t *testing.T, mode string) *modeRig {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "own-images.json"), []byte(`["`+broughtID+`"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	g := &modeRig{rig: newRigMode(t, agent.ModeEnrolled, func(d *Deps) {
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
	stopped, err := g.cl.PreviewStopped(ctx)
	add("stopped", stopped, err)
	cache, err := g.cl.PreviewBuildCache(ctx, time.Now())
	add("cache", cache, err)
	users, err := g.cl.PreviewUsers(ctx, KindImages, []string{broughtID})
	add("users", users, err)
	du, err := g.cl.DiskUsage(ctx)
	add("disk", du, err)
	il, err := g.cl.ImageList(ctx)
	add("images", il, err)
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
	// Asking who uses something that is not ServerDock's does not tell that it exists.
	for kind, ref := range map[string]string{KindImages: theirsID, KindVolumes: "secret-data", KindNetworks: hexid(302)} {
		if _, err := g.cl.PreviewUsers(t.Context(), kind, []string{ref}); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("users of a foreign %s: %v", kind, err)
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

// docker_remove_foreign never takes what the agent brought, whatever the panel says.
func TestCleanKeepsWhatTheAgentBrought(t *testing.T) {
	g := newModeRig(t, DockerPageClean)
	res, err := g.cl.RemoveForeign(t.Context(), RemoveForeignArgs{Kind: KindImages, Ref: broughtID, Fingerprint: "x", InstanceID: testInstance})
	if err != nil || res.Outcome != OutcomeKept || len(g.removed) != 0 {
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

// server_ops/1 is what tells the panel that the seven ops answer.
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
