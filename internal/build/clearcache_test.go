package build

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Plan 0019 D10 (builds.clear_cache): empty ServerDock's own BuildKit cache.

// prepared runs one build so the container and the cache volume exist (and the idle stop
// is armed), then returns the builder.
func preparedBuilder(t *testing.T) (*Builder, *fakeDocker) {
	t.Helper()
	f := &fakeDocker{getent: "140.82.112.3    STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), buildOut: "#2 DONE\n"}
	b := newTestBuilder(f, netpolicy.Policy{})
	b.cfg.idleStop = time.Hour // the idle stop must not fire during the test
	r := req(t)
	if _, err := b.Run(context.Background(), r, NewLogBuffer(r.Secrets()), func(string) {}); err != nil {
		t.Fatal(err)
	}
	if !f.exists || !f.volExists {
		t.Fatal("the build left no container or volume")
	}
	return b, f
}

func TestClearCacheRefusedWhileABuildRuns(t *testing.T) {
	b, f := preparedBuilder(t)
	_, release, err := b.acquire(context.Background(), Defaults(), NewLogBuffer(nil), false)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := b.ClearCache(context.Background())
	if !errors.Is(err, ErrBuildActive) || removed || f.volCalls != 0 {
		t.Fatalf("removed %v err %v volume calls %d", removed, err, f.volCalls)
	}
	release(false)
}

func TestClearCacheRetiresTheContainerAndRemovesTheVolume(t *testing.T) {
	b, f := preparedBuilder(t)
	removed, err := b.ClearCache(context.Background())
	if err != nil || !removed {
		t.Fatalf("removed %v err %v", removed, err)
	}
	if !f.volDeadline {
		t.Fatal("VolumeRemove has no explicit bound")
	}
	if f.exists || f.volExists || f.volRemoved != 1 || b.id != "" || b.IdleArmed() {
		t.Fatalf("container %v volume %v removed %d id %q idle %v", f.exists, f.volExists, f.volRemoved, b.id, b.IdleArmed())
	}
	// "Not found" counts as done: nothing to empty.
	removed, err = b.ClearCache(context.Background())
	if err != nil || removed {
		t.Fatalf("second call: removed %v err %v", removed, err)
	}
	// The next build inspects again and creates the container and the volume.
	creates := f.creates
	r := req(t)
	if _, err := b.Run(context.Background(), r, NewLogBuffer(r.Secrets()), func(string) {}); err != nil {
		t.Fatal(err)
	}
	if f.creates != creates+1 || !f.volExists {
		t.Fatalf("creates %d (was %d), volume %v", f.creates, creates, f.volExists)
	}
}

// A failed retire leaves the volume alone: 503-style error, VolumeRemove never called.
func TestClearCacheRetireFailureTouchesNoVolume(t *testing.T) {
	for name, set := range map[string]func(*fakeDocker){
		"stop fails":   func(f *fakeDocker) { f.stopErr = errors.New("daemon says no at /var/run/x") },
		"remove fails": func(f *fakeDocker) { f.removeErr = errors.New("daemon says no") },
	} {
		b, f := preparedBuilder(t)
		f.mu.Lock()
		f.running = true
		f.mu.Unlock()
		set(f)
		_, err := b.ClearCache(context.Background())
		var ce *CacheError
		if !errors.As(err, &ce) || ce.Conflict || !strings.Contains(ce.Msg, "the cache was not touched") {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(ce.Msg, "daemon says no") || strings.Contains(ce.Msg, "/var/run") {
			t.Fatalf("%s: the Docker error reached the message: %q", name, ce.Msg)
		}
		if f.volCalls != 0 || !f.volExists {
			t.Fatalf("%s: the volume was touched (%d calls)", name, f.volCalls)
		}
		if b.id != "" {
			t.Fatalf("%s: the old container id is kept", name)
		}
		// stopIdle and Sweep still only log.
		b.Sweep(context.Background())
		b.stopIdle()
	}
}

func TestClearCacheVolumeInUseIsAConflictNeverSuccess(t *testing.T) {
	b, f := preparedBuilder(t)
	f.volInUse = true
	removed, err := b.ClearCache(context.Background())
	var ce *CacheError
	if !errors.As(err, &ce) || !ce.Conflict || removed || !strings.Contains(ce.Msg, "Docker kept the build cache volume") {
		t.Fatalf("removed %v err %v", removed, err)
	}
	if b.id != "" {
		t.Fatal("the id of the removed container was kept after a failure past the retire step")
	}
	// Another Docker error is not a conflict.
	f.volInUse, f.volErr = false, errors.New("boom /secret/path")
	if _, err := b.ClearCache(context.Background()); !errors.As(err, &ce) || ce.Conflict || strings.Contains(ce.Msg, "boom") {
		t.Fatalf("%v", err)
	}
}

func TestClearCacheNeverRemovesAVolumeWithoutTheBuilderLabel(t *testing.T) {
	b, f := preparedBuilder(t)
	f.volLabeled = false
	_, err := b.ClearCache(context.Background())
	var ce *CacheError
	if !errors.As(err, &ce) || !ce.Conflict || f.volCalls != 0 {
		t.Fatalf("%v, volume calls %d", err, f.volCalls)
	}
}

// Systems L3: a build that waits while caches are removed can be cancelled.
func TestBuildWaitingForTheBuilderCanBeCancelled(t *testing.T) {
	b := &Builder{}
	b.mu.Lock()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, _, err := b.acquireCache(ctx, Settings{}, "v", nil, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	b.mu.Unlock()
}
