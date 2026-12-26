package build

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
)

// loadFake is the Docker of one load.
type loadFake struct {
	noStore  bool
	got      strings.Builder
	info     dockerapi.ImageInfo // what inspect says after the load; ID "" is the manifest's
	loadErr  error
	before   time.Duration // Docker reads nothing for this long
	after    time.Duration // and works this long after the last byte
	there    bool          // the name is there before the load
	loaded   bool
	untagged []string
}

func (f *loadFake) ImageInspect(context.Context, string) (dockerapi.ImageInfo, error) {
	if !f.loaded && !f.there {
		return dockerapi.ImageInfo{}, dockerapi.ErrNotFound
	}
	info := f.info
	if info.ID == "" {
		info.ID = manifestID([]byte(f.got.String()))
	}
	if info.OS == "" {
		info.OS, info.Architecture = "linux", runtime.GOARCH
	}
	return info, nil
}

func (f *loadFake) ImageLoad(ctx context.Context, r io.Reader) (dockerapi.LoadedImage, error) {
	wait := func(d time.Duration) error {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if err := wait(f.before); err != nil {
		return dockerapi.LoadedImage{}, err
	}
	if _, err := io.Copy(&f.got, r); err != nil {
		return dockerapi.LoadedImage{}, err
	}
	if err := wait(f.after); err != nil {
		return dockerapi.LoadedImage{}, err
	}
	if f.loadErr != nil {
		return dockerapi.LoadedImage{}, f.loadErr
	}
	f.loaded = true
	return dockerapi.LoadedImage{Names: []string{loadTag}}, nil
}

func (f *loadFake) ImageUntag(_ context.Context, ref string) error {
	f.untagged = append(f.untagged, ref)
	return nil
}

func (f *loadFake) ImageStore(context.Context) (dockerapi.ImageStore, error) {
	if f.noStore {
		return dockerapi.ImageStore{}, errors.New("no answer")
	}
	return dockerapi.ImageStore{Root: "/fake/docker"}, nil
}

const loadTag = "serverdock.invalid/s7:b3"

func loadArchive() string {
	layer := strings.Repeat("this app's files ", 20000)
	return newArchive(loadTag, gzipped(layer), "sha256:"+sha(layer)).pack()
}

func load(f *loadFake, src io.Reader, change func(*LoadOptions)) (string, error) {
	o := LoadOptions{Ref: loadTag, Arch: runtime.GOARCH, Unpack: UnpackLayer, Free: roomy}
	if change != nil {
		change(&o)
	}
	return Load(context.Background(), f, src, o)
}

func TestLoad(t *testing.T) {
	config := func(f *loadFake) string {
		layer := strings.Repeat("this app's files ", 20000)
		return "sha256:" + sha(newArchive(loadTag, gzipped(layer), "sha256:"+sha(layer)).config)
	}
	full := func(string) (uint64, uint64, error) { return 1 << 29, 100 << 30, nil }
	// Under 5 % of a large disk, with more than 1 GB free.
	lowShare := func(string) (uint64, uint64, error) { return 4 << 30, 100 << 30, nil }
	unreadable := func(string) (uint64, uint64, error) { return 0, 0, errors.New("no") }
	// Room for 100 KB above the margin, and the layer unpacks to 340 KB.
	tight := func(string) (uint64, uint64, error) { return 1<<30 + 100<<10, 0, nil }
	failed := errors.New("unpack")
	for name, c := range map[string]struct {
		f      loadFake
		o      func(*LoadOptions)
		want   error
		untag  bool
		loaded bool
	}{
		"taken":                                 {loaded: true},
		"the config's id is taken":              {f: loadFake{info: dockerapi.ImageInfo{ID: "config"}}, loaded: true},
		"another id":                            {f: loadFake{info: dockerapi.ImageInfo{ID: "sha256:" + sha("x")}}, want: ErrLoadOtherID, untag: true, loaded: true},
		"a reserved label":                      {f: loadFake{info: dockerapi.ImageInfo{HasReservedLabel: true}}, want: ErrLoadLabel, untag: true, loaded: true},
		"another processor":                     {f: loadFake{info: dockerapi.ImageInfo{OS: "linux", Architecture: "mips"}}, want: ErrLoadPlatform, untag: true, loaded: true},
		"the name was there before":             {f: loadFake{info: dockerapi.ImageInfo{HasReservedLabel: true}, there: true}, want: ErrLoadLabel, loaded: true},
		"docker fails":                          {f: loadFake{loadErr: failed}, want: failed, untag: true},
		"a full disk":                           {o: func(o *LoadOptions) { o.Free = full }, want: ErrLoadDiskFull, untag: true},
		"under five percent":                    {o: func(o *LoadOptions) { o.Free = lowShare }, want: ErrLoadDiskFull, untag: true},
		"the disk cannot be read":               {o: func(o *LoadOptions) { o.Free = unreadable }, want: ErrLoadNoDisk, untag: true},
		"unreadable, in a container":            {o: func(o *LoadOptions) { o.Free, o.Unwatched = unreadable, func() {} }, loaded: true},
		"docker names no store, in a container": {f: loadFake{noStore: true}, o: func(o *LoadOptions) { o.Unwatched = func() {} }, want: ErrLoadNoDisk, untag: true},
		"unpacks past the room":                 {o: func(o *LoadOptions) { o.Free = tight }, want: errTooLarge, untag: true},
		"too many bytes":                        {o: func(o *LoadOptions) { o.maxBytes = 1000 }, want: ErrLoadTooBig, untag: true},
		"too long":                              {f: loadFake{after: time.Hour}, o: func(o *LoadOptions) { o.maxTime = 200 * time.Millisecond }, want: ErrLoadTooLong, untag: true},
		// Neither a Docker that stops reading nor one that unpacks for long is the sender's
		// silence (D3).
		"docker stops reading": {f: loadFake{before: 400 * time.Millisecond}, o: func(o *LoadOptions) { o.stall, o.FromStart = 100*time.Millisecond, true }, loaded: true},
		"a long unpacking":     {f: loadFake{after: 400 * time.Millisecond}, o: func(o *LoadOptions) { o.stall, o.FromStart = 100*time.Millisecond, true }, loaded: true},
	} {
		f := c.f
		if f.info.ID == "config" {
			f.info.ID = config(&f)
		}
		id, err := load(&f, strings.NewReader(loadArchive()), c.o)
		if !errors.Is(err, c.want) || (c.want == nil) != (id != "") {
			t.Errorf("%s: %q, %v, want %v", name, id, err, c.want)
		}
		if got := slices.Equal(f.untagged, []string{loadTag}); got != c.untag {
			t.Errorf("%s: untagged %q", name, f.untagged)
		}
		if f.loaded != c.loaded {
			t.Errorf("%s: loaded %v", name, f.loaded)
		}
	}
}

// A sender that says nothing is given up; before the first byte only for a sender whose
// clocks start at once.
func TestLoadStalled(t *testing.T) {
	for _, fromStart := range []bool{true, false} {
		pr, pw := io.Pipe()
		if !fromStart {
			go func() {
				time.Sleep(300 * time.Millisecond) // the build, before its first byte
				_, _ = io.WriteString(pw, loadArchive()[:600])
			}()
		}
		f := &loadFake{}
		start := time.Now()
		_, err := load(f, pr, func(o *LoadOptions) {
			o.stall, o.FromStart = 100*time.Millisecond, fromStart
			o.Interrupt = func(cause error) { pr.CloseWithError(cause) }
		})
		if !errors.Is(err, ErrLoadStalled) || f.loaded {
			t.Errorf("from start %v: %v", fromStart, err)
		}
		if took := time.Since(start); !fromStart && took < 400*time.Millisecond {
			t.Errorf("given up after %s, before the first byte's clock", took)
		}
		_ = pw.Close()
	}
}

// The disk running low in the middle of a load ends it, whatever the sender does.
func TestLoadStopsWhenTheDiskRunsLow(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	go func() { _, _ = io.WriteString(pw, loadArchive()[:600]) }()
	var asked atomic.Int32
	f := &loadFake{}
	_, err := load(f, pr, func(o *LoadOptions) {
		o.diskAt = 10 * time.Millisecond
		o.Interrupt = func(cause error) { pr.CloseWithError(cause) }
		o.Free = func(string) (uint64, uint64, error) {
			if asked.Add(1) > 3 {
				return 1 << 29, 0, nil
			}
			return 100 << 30, 0, nil
		}
	})
	if !errors.Is(err, ErrLoadDiskFull) || f.loaded || !slices.Equal(f.untagged, []string{loadTag}) {
		t.Fatalf("%v, untagged %q", err, f.untagged)
	}
	// Docker keeps what it unpacked: the message says so, and what frees it.
	if !strings.Contains(err.Error(), "docker image prune") {
		t.Errorf("%v", err)
	}
}

// A load ended after Docker had the whole archive says that the name may still appear;
// one ended before cannot leave it.
func TestLoadSaysWhenTheNameMayStillAppear(t *testing.T) {
	_, late := load(&loadFake{after: time.Hour}, strings.NewReader(loadArchive()), func(o *LoadOptions) { o.maxTime = 200 * time.Millisecond })
	_, early := load(&loadFake{}, strings.NewReader(loadArchive()), func(o *LoadOptions) { o.maxBytes = 1000 })
	if !errors.Is(late, ErrLoadTooLong) || !NameMayAppear(late) || NameMayAppear(early) {
		t.Fatalf("late %v %v, early %v %v", late, NameMayAppear(late), early, NameMayAppear(early))
	}
}

func TestImageDirs(t *testing.T) {
	old := containerdConfig
	t.Cleanup(func() { containerdConfig = old })
	conf := filepath.Join(t.TempDir(), "config.toml")
	system := dockerapi.ImageStore{Root: "/var/lib/docker", Containerd: true, Socket: "/run/containerd/containerd.sock"}
	for name, c := range map[string]struct {
		s    dockerapi.ImageStore
		conf string
		want []string
	}{
		"the older store":            {dockerapi.ImageStore{Root: "/srv/docker", Socket: system.Socket}, "", []string{"/srv/docker"}},
		"docker's own containerd":    {dockerapi.ImageStore{Root: "/srv/docker", Containerd: true, Socket: "/var/run/docker/containerd/containerd.sock"}, "", []string{"/srv/docker"}},
		"the system's, no config":    {system, "", []string{"/var/lib/docker", "/var/lib/containerd"}},
		"its root set":               {system, "version = 2\n root = \"/data/containerd\" # here\n[plugins]\nroot = \"/no\"\n", []string{"/var/lib/docker", "/data/containerd"}},
		"a root in a section is not": {system, "[plugins.x]\nroot = '/no'\n", []string{"/var/lib/docker", "/var/lib/containerd"}},
		"no data root":               {dockerapi.ImageStore{}, "", nil},
	} {
		containerdConfig = conf
		_ = os.Remove(conf)
		if c.conf != "" {
			if err := os.WriteFile(conf, []byte(c.conf), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := imageDirs(c.s)
		if !slices.Equal(got, c.want) || (err != nil) != (c.want == nil) {
			t.Errorf("%s: %q, %v", name, got, err)
		}
	}
	containerdConfig = t.TempDir() // cannot be read as a file
	if _, err := imageDirs(system); err == nil {
		t.Error("a config that cannot be read was taken as none")
	}
}

// The margin kept free is 5 % of the disk, at least 1 GB and at most 5 GB, and the refusal
// names the figure.
func TestDiskMargin(t *testing.T) {
	for total, want := range map[uint64]uint64{0: 1 << 30, 10 << 30: 1 << 30, 40 << 30: 2 << 30, 100 << 30: 5 << 30, 250 << 30: 5 << 30, 4000 << 30: 5 << 30} {
		if got := diskMargin(total); got != want {
			t.Errorf("disk of %d GB: keeps %d, want %d", total>>30, got, want)
		}
	}
	o := LoadOptions{Free: func(string) (uint64, uint64, error) { return 4 << 30, 250 << 30, nil }}
	_, err := (&guard{o: &o}).room([]string{"/x"})
	if !errors.Is(err, ErrLoadDiskFull) || !strings.Contains(err.Error(), "5.0 GB") {
		t.Fatalf("err = %v", err)
	}
	o.Free = func(string) (uint64, uint64, error) { return 10 << 30, 250 << 30, nil }
	if room, err := (&guard{o: &o}).room([]string{"/x"}); err != nil || room != 5<<30 {
		t.Fatalf("10 GB free on a 250 GB disk: room %d, %v", room, err)
	}
}

func TestDiskMarginOnAHugeDisk(t *testing.T) {
	o := LoadOptions{Free: func(string) (uint64, uint64, error) { return 6 << 30, 2000 << 30, nil }}
	if room, err := (&guard{o: &o}).room([]string{"/x"}); err != nil || room != 1<<30 {
		t.Fatalf("6 GB free on a 2 TB disk: room %d, %v", room, err)
	}
}

// The archive's own blobs take room beside what they unpack to.
func TestUnpackLimitCountsTheArchive(t *testing.T) {
	c := &carried{o: relayOptions{MaxUnpacked: func() int64 { return 100 }}, left: -1}
	if err := c.take(60); err != nil {
		t.Fatal(err)
	}
	if err := c.take(60); !errors.Is(err, errTooLarge) {
		t.Fatalf("%v", err)
	}
}
