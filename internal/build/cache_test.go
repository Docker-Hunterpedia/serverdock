package build

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Plan 0045 C5: caches apart, the source of a preview fetched on its own, the OOM score.

const testToken = "ghs_SECRETSECRETSECRET123"

func previewRig(t *testing.T) (*Builder, *fakeDocker) {
	t.Helper()
	f := &fakeDocker{getent: "140.82.112.3    STREAM github.com\n", tar: imageTar("serverdock.invalid/s7:b3"), export: "the repository"}
	b := newTestBuilder(f, netpolicy.Policy{})
	b.cfg.idleStop = time.Hour
	b.cfg.freeDisk = func(string) (uint64, uint64, error) { return 50 << 30, 100 << 30, nil }
	b.cfg.freeInodes = func(string) (uint64, bool) { return 1 << 20, true }
	return b, f
}

func runReq(t *testing.T, b *Builder, r Request) error {
	t.Helper()
	_, err := b.Run(context.Background(), r, NewLogBuffer(r.Secrets()), nil)
	return err
}

// builds are the buildctl builds that were started, split into fetches and image builds.
func builds(f *fakeDocker) (fetches, images []int) {
	for i, a := range f.execs {
		switch {
		case len(a) < 4 || a[0] != "buildctl" || a[3] != "build":
		case slices.Contains(a, "type=tar,dest=-"):
			fetches = append(fetches, i)
		default:
			images = append(images, i)
		}
	}
	return
}

func TestPreviewFetchesApartAndBuildsWithoutTheToken(t *testing.T) {
	b, f := previewRig(t)
	r := req(t)
	r.Username, r.Token, r.ContextDir = "x-access-token", testToken, "web"
	asPreview(&r, 7, false)
	if err := runReq(t, b, r); err != nil {
		t.Fatal(err)
	}
	fetches, images := builds(f)
	if len(fetches) != 1 || len(images) != 1 || fetches[0] > images[0] {
		t.Fatalf("fetches %v, builds %v", fetches, images)
	}
	fetch, image := strings.Join(f.execs[fetches[0]], " "), strings.Join(f.execs[images[0]], " ")
	if !strings.Contains(fetch, "context:src=https://github.com/acme/app.git?ref=refs%2Fheads%2Fmain&checksum="+testCommit+"&subdir=web") || !strings.Contains(fetch, "GIT_AUTH_HEADER.") || len(f.envs[fetches[0]]) != 1 {
		t.Fatalf("the fetch: %s %v", fetch, f.envs[fetches[0]])
	}
	if strings.Contains(image, "GIT_AUTH") || strings.Contains(image, "github.com") || len(f.envs[images[0]]) != 0 {
		t.Fatalf("the build got the source or the credential: %s %v", image, f.envs[images[0]])
	}
	if !strings.Contains(image, "--local context="+exportDir+" --local dockerfile="+exportDir) {
		t.Fatalf("the build does not read the fetched folder: %s", image)
	}
	for _, a := range f.execs {
		if strings.Contains(strings.Join(a, " "), testToken) {
			t.Fatalf("the token is in a command: %v", a)
		}
	}
	// The folder is removed after the build (and only the next steps of the builder follow).
	if i := slices.IndexFunc(f.execs[images[0]:], func(a []string) bool { return a[0] == "rm" && slices.Contains(a, exportDir) }); i < 0 {
		t.Fatal("the fetched folder was not removed")
	}
	if want := CacheVolumeName("inst") + "-p7"; f.created.VolumeName != want || f.created.OomScoreAdj != 1000 {
		t.Fatalf("volume %q score %d", f.created.VolumeName, f.created.OomScoreAdj)
	}
	if !strings.Contains(strings.Join(f.created.Cmd, " "), "--oci-worker-gc-keepstorage=1024,0,2048") {
		t.Fatalf("the cap of a preview's cache: %v", f.created.Cmd)
	}

	// Production after a preview: another container, on the volume it always had.
	creates := f.creates
	if err := runReq(t, b, req(t)); err != nil {
		t.Fatal(err)
	}
	if f.creates != creates+1 || f.created.VolumeName != CacheVolumeName("inst") {
		t.Fatalf("creates %d (was %d), volume %q", f.creates, creates, f.created.VolumeName)
	}
}

func TestForkCacheIsFreshAndRemoved(t *testing.T) {
	for _, code := range []int{0, 1} {
		b, f := previewRig(t)
		f.buildCode = code
		var seen []string
		for range 2 {
			r := req(t)
			asPreview(&r, 7, true)
			if err := runReq(t, b, r); (err == nil) != (code == 0) {
				t.Fatal(err)
			}
			seen = append(seen, f.created.VolumeName)
			if f.exists || len(f.others) != 0 {
				t.Fatalf("code %d: the container (%v) or its cache (%v) was left", code, f.exists, f.others)
			}
		}
		if seen[0] == seen[1] || !strings.HasPrefix(seen[0], CacheVolumeName("inst")+"-f") {
			t.Fatalf("the caches of two forks: %v", seen)
		}
	}
	for name, edit := range map[string]func(*Request){
		"a token":    func(r *Request) { r.Username, r.Token = "x-access-token", testToken },
		"a secret":   func(r *Request) { r.BuildSecrets = []BuildSecret{{Name: "KEY", Value: "v"}} },
		"no project": func(r *Request) { r.Preview.Project = 0 },
		"an upload":  func(r *Request) { r.Source = TarFile("x") },
	} {
		r := req(t)
		asPreview(&r, 7, true)
		edit(&r)
		if _, err := r.Argv(); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
}

func TestFetchThatFailsOrIsTooLargeBuildsNothing(t *testing.T) {
	old := exportMax
	t.Cleanup(func() { exportMax = old })
	for name, tc := range map[string]struct {
		set  func(*fakeDocker)
		want string
	}{
		"too large": {func(f *fakeDocker) { exportMax = 3 }, "larger than 1 GB"},
		"fetch":     {func(f *fakeDocker) { f.exportCode = 1 }, "the build failed"},
		"unpack":    {func(f *fakeDocker) { f.tarCode = 2 }, "could not be unpacked"},
	} {
		exportMax = old
		b, f := previewRig(t)
		tc.set(f)
		r := req(t)
		asPreview(&r, 7, false)
		err := runReq(t, b, r)
		var fail *Failure
		if !errors.As(err, &fail) || !strings.Contains(fail.Msg, tc.want) {
			t.Fatalf("%s: %v", name, err)
		}
		if _, images := builds(f); len(images) != 0 {
			t.Fatalf("%s: something was built", name)
		}
		if !slices.ContainsFunc(f.execs, func(a []string) bool { return a[0] == "rm" && slices.Contains(a, exportDir) }) {
			t.Fatalf("%s: the folder was not removed", name)
		}
	}
}

func TestCachesAreRemovedByLabel(t *testing.T) {
	base := CacheVolumeName("inst")
	leave := func(f *fakeDocker) {
		f.volExists, f.volLabeled = true, true
		f.others = map[string]bool{base + "-p7": true, base + "-p8": true, base + "-fabc": true}
	}
	has := func(f *fakeDocker, names ...string) bool {
		if len(f.others) != len(names) {
			return false
		}
		for _, n := range names {
			if !f.others[n] {
				return false
			}
		}
		return true
	}
	b, f := previewRig(t)
	leave(f)
	b.Sweep(context.Background())
	if !f.volExists || !has(f, base+"-p7", base+"-p8") {
		t.Fatalf("Sweep: production %v, others %v", f.volExists, f.others)
	}

	f.exists = true
	if err := b.RemoveUnused(context.Background(), []int64{8, 9}); err != nil || !f.volExists || !has(f, base+"-p8") {
		t.Fatalf("RemoveUnused: %v, others %v", err, f.others)
	}
	// With none to remove the builder is left alone.
	f.exists, f.volCalls = true, 0
	if err := b.RemoveUnused(context.Background(), []int64{8}); err != nil || f.volCalls != 0 || !f.exists {
		t.Fatalf("RemoveUnused with nothing unused: %v, %d calls, builder %v", err, f.volCalls, f.exists)
	}

	leave(f)
	f.volCalls = 0
	if removed, err := b.ClearCache(context.Background()); err != nil || !removed || f.volExists || !has(f) || f.volCalls != 4 {
		t.Fatalf("ClearCache: %v %v, production %v, others %v, calls %d", removed, err, f.volExists, f.others, f.volCalls)
	}
	// Only previews have a cache: it is still emptied, and said so.
	f.others = map[string]bool{base + "-p8": true}
	if removed, err := b.ClearCache(context.Background()); err != nil || !removed || !has(f) {
		t.Fatalf("ClearCache of previews only: %v %v %v", removed, err, f.others)
	}
	f.listErr = errors.New("boom /secret/path")
	var ce *CacheError
	if _, err := b.ClearCache(context.Background()); !errors.As(err, &ce) || strings.Contains(ce.Msg, "boom") {
		t.Fatalf("a list that fails: %v", err)
	}
}

func TestRemoveUnusedRefusedWhileABuildRuns(t *testing.T) {
	b, f := previewRig(t)
	_, release, err := b.acquire(context.Background(), Defaults(), NewLogBuffer(nil), false)
	if err != nil {
		t.Fatal(err)
	}
	defer release(false)
	f.others = map[string]bool{CacheVolumeName(b.cfg.Instance) + "-p7": true}
	if err := b.RemoveUnused(context.Background(), nil); !errors.Is(err, ErrBuildActive) || f.volCalls != 0 {
		t.Fatalf("%v, %d calls", err, f.volCalls)
	}
}

func TestOutOfMemoryNamesTheWaysOut(t *testing.T) {
	msg := oomFailure("out at %d MB.", Defaults()).Msg
	if msg != "out at 1024 MB. If the server has free memory, raise the limit there; a build too big for this server can run on a builder server or in GitHub Actions." {
		t.Fatal(msg)
	}
}

func TestCacheVolumeNames(t *testing.T) {
	base := CacheVolumeName("inst")
	for name, want := range map[string]bool{base: true, base + "-p7": true, base + "-fab": true, base + "x": false, CacheVolumeName("other"): false, "": false} {
		if IsCacheVolume(name, "inst") != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
}

func preview(t *testing.T, project int64, fork bool) Request {
	t.Helper()
	r := req(t)
	asPreview(&r, project, fork)
	return r
}

// The operator's smaller build cache counts for a preview too; a larger one does not.
func TestPreviewCacheIsTheSmallerCap(t *testing.T) {
	for cache, want := range map[int]string{1024: "=512,0,1024", 5120: "=1024,0,2048"} {
		b, f := previewRig(t)
		b.cfg.Settings = func(context.Context) (Settings, error) {
			s := Defaults()
			s.CacheMB = cache
			return s, nil
		}
		if err := runReq(t, b, preview(t, 7, false)); err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.created.Cmd, " "); !strings.Contains(got, want) {
			t.Errorf("a build cache of %d: %s", cache, got)
		}
	}
}

// At most two projects keep a preview cache: the one made first goes. Production's and a
// fork's are not counted.
func TestAtMostTwoPreviewCaches(t *testing.T) {
	b, f := previewRig(t)
	base := CacheVolumeName("inst")
	f.volExists, f.volLabeled = true, true
	// By time, not by name or by text: 09:00+02:00 is before 08:00Z.
	f.others = map[string]bool{base + "-p1": true, base + "-p2": true, base + "-fabc": true}
	f.madeAt = map[string]string{base + "-p1": "2026-01-01T08:00:00Z", base + "-p2": "2026-01-01T09:00:00+02:00", base + "-fabc": "2025-01-01T00:00:00Z"}
	f.inUse = map[string]bool{base + "-fabc": true}
	if err := runReq(t, b, preview(t, 3, false)); err != nil {
		t.Fatal(err)
	}
	if !f.volExists || f.others[base+"-p2"] || !f.others[base+"-p1"] || !f.others[base+"-p3"] {
		t.Fatalf("left: %v", f.others)
	}
	// A project that has one takes nothing from the other.
	if err := runReq(t, b, req(t)); err != nil {
		t.Fatal(err)
	}
	if err := runReq(t, b, preview(t, 1, false)); err != nil || !f.others[base+"-p3"] || !f.others[base+"-p1"] {
		t.Fatalf("left: %v %v", f.others, err)
	}
}

func failureOf(t *testing.T, err error) *Failure {
	t.Helper()
	var f *Failure
	if !errors.As(err, &f) {
		t.Fatalf("%v", err)
	}
	return f
}

func TestOnlyWhatShowsItIsCalledOutOfMemory(t *testing.T) {
	b, f := previewRig(t)
	f.buildCode, f.buildOut = 1, "#7 ZOOM_CLIENT_ID is missing\n#7 BATHROOM.test.ts failed\n"
	if got := failureOf(t, runReq(t, b, req(t))); got.Code != CodeBuild {
		t.Errorf("%+v", got)
	}
	f.buildOut = "#7 npm ERR! signal: killed\n"
	if got := failureOf(t, runReq(t, b, req(t))); got.Code != CodeOOM || !strings.Contains(got.Msg, "most likely") {
		t.Errorf("%+v", got)
	}
}

func TestUnpackingThatEndsEarlyIsNotAFetchThatFailed(t *testing.T) {
	b, f := previewRig(t)
	f.tarDies = "tar: write error: No space left on device\n"
	log := NewLogBuffer(nil)
	_, err := b.Run(context.Background(), preview(t, 7, false), log, nil)
	if got := failureOf(t, err); !strings.Contains(got.Msg, "could not be unpacked") {
		t.Errorf("%+v", got)
	}
	if text, _ := log.Text(); !strings.Contains(text, "No space left on device") {
		t.Errorf("tar's words are not in the log: %s", text)
	}
}

func TestClearCacheGoesOnPastOneInUse(t *testing.T) {
	b, f := previewRig(t)
	base := CacheVolumeName("inst")
	f.volExists, f.volLabeled = true, true
	f.others = map[string]bool{base + "-p7": true, base + "-p8": true}
	f.inUse = map[string]bool{base + "-p7": true}
	removed, err := b.ClearCache(context.Background())
	var ce *CacheError
	if !errors.As(err, &ce) || !ce.Conflict || !removed || !strings.Contains(ce.Msg, base+"-p7") ||
		!strings.Contains(ce.Msg, "other build caches were removed") || strings.Contains(ce.Msg, "Nothing was removed") {
		t.Fatalf("%v %v", removed, err)
	}
	if f.volExists || f.others[base+"-p8"] {
		t.Fatalf("the others were not removed: %v %v", f.volExists, f.others)
	}
}

// Sweep does not hold the builder while it deletes a fork's cache, which can take minutes,
// and the delete has a bound of its own.
func TestSweepDeletesForkCachesWithoutHoldingTheBuilder(t *testing.T) {
	b, f := previewRig(t)
	f.others = map[string]bool{CacheVolumeName("inst") + "-fabc": true}
	deleting, goOn := make(chan time.Duration), make(chan struct{})
	f.onRemove = func(ctx context.Context) {
		d, _ := ctx.Deadline()
		deleting <- time.Until(d)
		<-goOn
	}
	done := make(chan struct{})
	go func() { defer close(done); b.Sweep(context.Background()) }()
	if left := <-deleting; left <= sweepBound {
		t.Errorf("the delete has %v", left)
	}
	free := make(chan bool, 1)
	go func() { free <- !b.IdleArmed() }() // takes the builder's lock
	select {
	case <-free:
	case <-time.After(2 * time.Second):
		t.Error("the builder is held while the cache is deleted")
	}
	close(goOn)
	<-done
}

// A fork's build that was stopped leaves its volume to Sweep: nothing waits for the delete.
func TestStoppedForkBuildDoesNotWaitForItsCache(t *testing.T) {
	b, f := previewRig(t)
	f.blockBuild = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := b.Run(ctx, preview(t, 7, true), NewLogBuffer(nil), nil); err == nil {
		t.Fatal("not stopped")
	}
	if f.volCalls != 0 || len(f.others) != 1 || f.exists {
		t.Fatalf("calls %d, caches %v, container %v", f.volCalls, f.others, f.exists)
	}
	b.Sweep(context.Background())
	if len(f.others) != 0 {
		t.Fatalf("Sweep left %v", f.others)
	}
}

// What a Sweep that could not ask Docker left behind is not used again.
func TestBuildAfterAFailedSweepStartsTheBuilderAnew(t *testing.T) {
	b, f := previewRig(t)
	if err := runReq(t, b, req(t)); err != nil {
		t.Fatal(err)
	}
	f.inspectErr = 1
	b.Sweep(context.Background())
	creates := f.creates
	if err := runReq(t, b, req(t)); err != nil {
		t.Fatal(err)
	}
	if f.creates != creates+1 {
		t.Fatalf("the old container was used (%d creates)", f.creates)
	}
}

func TestAnotherCacheStopsTheBuilderCleanly(t *testing.T) {
	b, f := previewRig(t)
	if err := runReq(t, b, preview(t, 7, false)); err != nil {
		t.Fatal(err)
	}
	stops := f.stops
	if err := runReq(t, b, req(t)); err != nil {
		t.Fatal(err)
	}
	if f.stops != stops+1 {
		t.Fatalf("%d stops", f.stops-stops)
	}
}

// "Nothing was removed." is said only when Docker refused: with no answer it is not known.
func TestClearCacheSaysNothingWasRemovedOnlyWhenKnown(t *testing.T) {
	for _, c := range []struct {
		volErr error
		want   bool
	}{{dockerapi.ErrConflict, true}, {context.DeadlineExceeded, false}} {
		b, f := previewRig(t)
		f.volExists, f.volLabeled, f.volErr = true, true, c.volErr
		removed, err := b.ClearCache(context.Background())
		var ce *CacheError
		if removed || !errors.As(err, &ce) || strings.Contains(ce.Msg, "Nothing was removed") != c.want {
			t.Errorf("%v: %v %v", c.volErr, removed, err)
		}
	}
}
