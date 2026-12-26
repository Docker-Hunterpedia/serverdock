package agentops_test

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Rebuilds from cache: every build of the service gave the same image, which is in use.
func TestSameImageManyNames(t *testing.T) {
	pulled := filepath.Join(t.TempDir(), "pulled.json")
	entries, names := map[string]string{}, map[string]string{}
	var list []map[string]any
	for i := range agentops.MaxBuilt {
		n := fmt.Sprintf("serverdock.invalid/s7:b%d", i+1)
		entries[n], names[n] = digest("same"), digest("same")
		list = append(list, map[string]any{"ref": n, "id": digest("same")})
	}
	putList(t, pulled, list...)
	f := &imageDocker{names: names, used: []string{digest("same")}}
	r := newImageRig(t, f, pulled)
	n, err := r.c.BuiltImagesRemove(context.Background(), agentops.BuiltImagesRemoveArgs{Service: 7, Below: 600, Keep: []string{digest("same")}})
	a, _ := builtArchive("serverdock.invalid/s7:b600", "")
	_, serr := r.send("serverdock.invalid/s7:b600", a)
	if serr != nil || f.names["serverdock.invalid/s7:b512"] == "" {
		t.Errorf("removed %d, %v; next load: %v; newest name there: %v", n, err, serr, f.names["serverdock.invalid/s7:b512"] != "")
	}
}

func TestCutAfterTheLastByte(t *testing.T) {
	archive, _ := builtArchive(lateRef, "")
	f := &imageDocker{hold: make(chan struct{}), holding: make(chan struct{}, 1)}
	r := newImageRig(t, f, "")
	ended := make(chan error, 1)
	go func() { _, err := r.send(lateRef, archive); ended <- err }()
	<-f.holding
	r.cut()
	if err := <-ended; err == nil {
		t.Fatal("no error")
	}
	time.Sleep(300 * time.Millisecond)
	close(f.hold)
	time.Sleep(300 * time.Millisecond)
	got := agentops.BuiltNames(r.pulled)
	id, listed := got[lateRef]
	if !listed || id != "" || len(f.named()) != 1 {
		t.Errorf("list %v, names %v", got, f.named())
	}
}
