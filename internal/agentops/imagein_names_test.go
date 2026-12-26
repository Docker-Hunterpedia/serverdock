package agentops_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

func putList(t *testing.T, pulled string, e ...map[string]any) {
	raw, _ := json.Marshal(e)
	if err := os.WriteFile(filepath.Join(filepath.Dir(pulled), "built.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

const lateRef = "serverdock.invalid/s7:b3"

func ago(d time.Duration) int64 { return time.Now().Add(-d).Unix() }

// A load cut by its own 60 minutes, one minute later: Docker still unpacks.
func TestCutAtTheTimeLimit(t *testing.T) {
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	putList(t, pulled, map[string]any{"ref": lateRef, "added": ago(61 * time.Minute)})
	f := &imageDocker{}
	r := newImageRig(t, f, pulled)
	rm := agentops.BuiltImagesRemoveArgs{Service: 7, Below: 9}
	_, _ = r.c.BuiltImagesRemove(context.Background(), rm)
	f.mu.Lock()
	f.names[lateRef] = digest("late")
	f.mu.Unlock()
	n, err := r.c.BuiltImagesRemove(context.Background(), rm)
	a, _ := builtArchive(lateRef, "")
	_, serr := r.send(lateRef, a)
	if n != 1 {
		t.Errorf("late image not removable: n=%d err=%v; next image_in: %v", n, err, serr)
	}
}

// A second attempt that fails early forgets the first one's late image.
func TestRetryForgets(t *testing.T) {
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	putList(t, pulled, map[string]any{"ref": lateRef, "added": ago(10 * time.Second)})
	r := newImageRig(t, &imageDocker{}, pulled)
	_, _ = r.c.ImageIn(context.Background(), lateRef, func(w io.Writer) error { return errors.New("gave up") })
	if _, ok := agentops.BuiltNames(pulled)[lateRef]; !ok {
		t.Error("the name left the list ten seconds after the late load")
	}
}

// Another ServerDock on this Docker gave the name to its own image since.
func TestAnothersImageKeepsItsName(t *testing.T) {
	for _, op := range []string{"remove", "image_in"} {
		pulled := filepath.Join(t.TempDir(), "pulled.json")
		putList(t, pulled, map[string]any{"ref": lateRef, "id": digest("ours")})
		f := &imageDocker{names: map[string]string{lateRef: digest("theirs")}}
		r := newImageRig(t, f, pulled)
		var err error
		if op == "remove" {
			_, err = r.c.BuiltImagesRemove(context.Background(), agentops.BuiltImagesRemoveArgs{Service: 7, Below: 9})
		} else {
			a, _ := builtArchive(lateRef, "")
			_, err = r.send(lateRef, a)
		}
		if f.names[lateRef] != digest("theirs") {
			t.Errorf("%s: their image lost its name (now %q), err %v", op, f.names[lateRef], err)
		}
	}
}

// The clock was ahead by a year when the name was saved.
func TestClockAhead(t *testing.T) {
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	putList(t, pulled, map[string]any{"ref": lateRef, "added": ago(-365 * 24 * time.Hour)})
	r := newImageRig(t, &imageDocker{}, pulled)
	_, _ = r.c.BuiltImagesRemove(context.Background(), agentops.BuiltImagesRemoveArgs{Service: 7, Below: 9})
	if _, ok := agentops.BuiltNames(pulled)[lateRef]; ok {
		t.Error("stays for a year")
	}
}
