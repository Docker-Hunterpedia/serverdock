package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// A panel that is not itself sends any name: nothing but the exact form gets as far as
// Docker or the data.
func TestImageInRefusesEveryOtherName(t *testing.T) {
	h := &handlers{Deps: Deps{Remote: true}}
	for _, ref := range []string{"", "nginx", "nginx:latest", "serverdock.invalid/s1", "serverdock.invalid/s0:b1", "serverdock.invalid/s1:b0",
		"serverdock.invalid/s1:latest", "docker.io/serverdock.invalid/s1:b1", "serverdock.invalid/s1:b1\n", "serverdock.invalid/s1:b1@sha256:" + strings.Repeat("a", 64),
		"serverdock.invalid/s1/x:b1", "SERVERDOCK.invalid/s1:b1"} {
		raw, _ := json.Marshal(ImageInArgs{Ref: ref})
		_, err := h.imageIn(context.Background(), raw, nil)
		var oe *agent.OpError
		if !errors.As(err, &oe) || oe.Code != agent.CodeInvalid {
			t.Errorf("%q: %v", ref, err)
		}
	}
}

// A name whose load did not end well stays on the list for an hour although Docker does not
// have it: the older image store may still give it.
func TestUnsureNames(t *testing.T) {
	fresh := builtImage{Added: time.Now().Unix()}
	old := builtImage{Added: time.Now().Add(-2 * build.LoadMaxTime).Unix()}
	loaded := builtImage{ID: "sha256:x", Added: fresh.Added}
	if !fresh.unsure() || old.unsure() || loaded.unsure() || (builtImage{}).unsure() {
		t.Fatal("which names are unsure")
	}
	b := loadBuilt("")
	for i := range maxBuilt {
		if err := b.add(fmt.Sprintf("serverdock.invalid/s1:b%d", i+1), nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.add("serverdock.invalid/s2:b1", func(string) bool { return true }); !errors.Is(err, errBuiltFull) {
		t.Fatalf("unsure names made room: %v", err)
	}
}

// A container may be made from a loaded image after a restart too, and from nothing that
// was neither pulled nor loaded.
func TestLoadedImagesMayRun(t *testing.T) {
	dir := t.TempDir()
	const ref, id = "serverdock.invalid/s1:b1", "sha256:" + "11111111111111111111111111111111" + "11111111111111111111111111111111"
	b := loadBuilt(filepath.Join(dir, "built.json"))
	if err := b.add(ref, nil); err != nil {
		t.Fatal(err)
	}
	if err := b.setID(ref, id); err != nil {
		t.Fatal(err)
	}
	h := &handlers{pulled: loadPulled(""), built: loadBuilt(filepath.Join(dir, "built.json"))}
	if !h.mayRun(id) || h.mayRun("sha256:"+strings.Repeat("2", 64)) || h.mayRun("") {
		t.Fatal("what may run")
	}
}
