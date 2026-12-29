package hostroot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/httpfetch"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// testFetcher downloads as the panel does; the curl of the program has its own tests.
type testFetcher struct{ httpfetch.Fetcher }

func (testFetcher) Check() error { return nil }

// published is a release on a loopback address, and a server that installs from it.
type published struct {
	t     *testing.T
	gate  Gate
	put   func(string, string, os.FileMode)
	files map[string][]byte
	key   releasetest.Key
	u     *Updater
	pings int
	// versions maps a published program to its version.
	versions map[string]string
}

func newPublished(t *testing.T) *published {
	g, put := machine(t)
	p := &published{t: t, gate: g, put: put, files: map[string][]byte{}, key: releasetest.NewKey(t)}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := p.files[strings.TrimPrefix(r.URL.Path, "/latest/download/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	put(EnvFile, "SERVERDOCK_AGENT_FLAGS=--ca-fingerprint "+fpA+"\nSERVERDOCK_RELEASE_BASE_URL="+srv.URL+"\n", 0o644)
	p.trust(p.key)
	// The folder above the program's, as a real host has it.
	lib := g.p(filepath.Dir(filepath.Dir(ProgramPath)))
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	p.u = &Updater{Gate: g, GOOS: "linux", GOARCH: "amd64", MinVersion: "0.4.0", Fetch: testFetcher{httpfetch.Fetcher{HTTP: srv.Client()}},
		Ping: func(context.Context) error { p.pings++; return nil }}
	// The new program says what the manifest says, unless a test makes it lie.
	p.u.SelfCheck = func(_ context.Context, path string) (Stamp, error) {
		b, err := os.ReadFile(path)
		v, ok := p.versions[string(b)]
		if err != nil || !ok {
			return Stamp{}, errors.New("not a program")
		}
		return Stamp{v, "linux", "amd64"}, nil
	}
	return p
}

func (p *published) trust(k releasetest.Key) {
	ks, err := release.NewKeySet(k.PublicPEM, []byte(release.PlaceholderMarker))
	if err != nil {
		p.t.Fatal(err)
	}
	p.put(KeysDir+"/"+ks.IDs()[0]+".pem", string(k.PublicPEM), 0o644)
}

func (p *published) publish(version, floor, program string, k releasetest.Key) {
	if p.versions == nil {
		p.versions = map[string]string{}
	}
	p.versions[program] = version
	m := &release.Manifest{Version: version, Floor: floor}
	for _, arch := range []string{"amd64", "arm64"} {
		m.Files = append(m.Files, release.File{Name: release.HostBinaryName("linux", arch), OS: "linux", Arch: arch,
			Size: int64(len(program)), SHA256: release.SumHex([]byte(program))})
	}
	text, err := m.MarshalHost()
	if err != nil {
		p.t.Fatal(err)
	}
	p.files[release.HostManifestName], p.files[release.HostSigName] = text, k.Sign(p.t, text)
	p.files[release.NameHostAMD64] = []byte(program)
}

func (p *published) installed() string {
	b, _ := os.ReadFile(p.gate.p(ProgramPath))
	return string(b)
}

func (p *published) install() error { return p.u.Install(context.Background()) }

func TestInstallAndUpdate(t *testing.T) {
	p := newPublished(t)
	p.publish("0.5.0", "0.4.0", "one", p.key)
	if err := p.install(); err != nil || p.installed() != "one" || p.pings != 1 || p.u.floor() != "0.5.0" {
		t.Fatalf("%v %q floor %q", err, p.installed(), p.u.floor())
	}
	p.publish("0.6.0", "0.5.0", "two", p.key)
	if err := p.install(); err != nil || p.installed() != "two" || p.u.floor() != "0.6.0" {
		t.Fatalf("%v %q floor %q", err, p.installed(), p.u.floor())
	}
	st, err := os.Stat(p.gate.p(ProgramPath))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("%v %v", st.Mode(), err)
	}
	// The floor is never lowered, whatever the manifest says, and the same version installs
	// again as a repair.
	p.publish("0.7.0", "0.1.0", "three", p.key)
	if err := p.install(); err != nil || p.u.floor() != "0.7.0" {
		t.Errorf("%v floor %q", err, p.u.floor())
	}
	if err := p.install(); err != nil {
		t.Errorf("a repair: %v", err)
	}
}

// Whoever answers for the address can serve an older release, signed as it is (review C1).
func TestOlderVersionIsRefused(t *testing.T) {
	p := newPublished(t)
	p.publish("0.9.0", "0.5.0", "new", p.key)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	p.publish("0.6.0", "0.5.0", "holes", p.key)
	if err := p.install(); err == nil || p.installed() != "new" {
		t.Errorf("an older version: %v %q", err, p.installed())
	}
	// A first install, or a floor that was removed: the caller's own version counts.
	q := newPublished(t)
	q.u.MinVersion = "0.8.0"
	q.publish("0.7.0", "0.5.0", "holes", q.key)
	if err := q.install(); err == nil || q.installed() != "" {
		t.Errorf("below the caller's version: %v %q", err, q.installed())
	}
	q.u.MinVersion = ""
	if err := q.install(); err == nil {
		t.Error("installed without a lowest version")
	}
}

// The installer and helper.update can run at once: the second is busy (review C2).
func TestSecondRunIsBusy(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "good", p.key)
	var second error
	p.u.Hook = func(step string) error {
		if step == "fetched" {
			other := *p.u
			other.Hook = nil
			second = other.Install(context.Background())
		}
		return nil
	}
	if err := p.install(); err != nil || p.installed() != "good" {
		t.Fatalf("%v %q", err, p.installed())
	}
	if !errors.Is(second, ErrBusy) {
		t.Errorf("the second run: %v", second)
	}
}

// After a cut run the last program that answered is the one to go back to (review C3).
func TestCutThenNoAnswerKeepsTheGoodProgram(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "good", p.key)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(p.gate.p(ProgramPath) + ".old"); err == nil {
		t.Error(".old stays after a good answer")
	}
	p.publish("0.7.0", "0.5.0", "mute", p.key)
	p.u.Hook = func(step string) error {
		if step == "renamed" {
			return errors.New("cut")
		}
		return nil
	}
	if err := p.install(); err == nil {
		t.Fatal("not cut")
	}
	p.u.Hook = nil
	p.u.Ping = func(context.Context) error { return errors.New("no answer") }
	if err := p.install(); err == nil || p.installed() != "good" {
		t.Errorf("%v %q", err, p.installed())
	}
}

// A folder that cannot be synced after the rename does not skip the question (review C3).
func TestSyncFailureStillAsks(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "good", p.key)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	p.publish("0.7.0", "0.5.0", "mute", p.key)
	real := syncDir
	t.Cleanup(func() { syncDir = real })
	p.u.Hook = func(step string) error {
		if step == "fetched" {
			syncs := 0
			syncDir = func(d string) error {
				if syncs++; syncs == 2 { // the one after the rename
					return errors.New("no sync")
				}
				return real(d)
			}
		}
		return nil
	}
	p.u.Ping = func(context.Context) error { return errors.New("no answer") }
	if err := p.install(); err == nil || p.installed() != "good" {
		t.Errorf("%v %q", err, p.installed())
	}
}

// A folder of another account, or a link, is not installed into (review C5).
func TestProgramFolderMustBeRoots(t *testing.T) {
	for name, change := range map[string]func(p *published, dir string){
		"a link": func(p *published, dir string) {
			_ = os.MkdirAll(p.gate.p("/tmp/elsewhere"), 0o755)
			_ = os.Symlink(p.gate.p("/tmp/elsewhere"), dir)
		},
		"writable by others": func(_ *published, dir string) { _ = os.Mkdir(dir, 0o755); _ = os.Chmod(dir, 0o777) },
		"writable above":     func(_ *published, dir string) { _ = os.Chmod(filepath.Dir(dir), 0o777) },
	} {
		p := newPublished(t)
		p.publish("0.6.0", "0.5.0", "good", p.key)
		change(p, p.gate.p(filepath.Dir(ProgramPath)))
		if err := p.install(); err == nil || p.installed() != "" {
			t.Errorf("%s: %v %q", name, err, p.installed())
		}
	}
	p := newPublished(t)
	if err := os.Mkdir(p.gate.p(filepath.Dir(ProgramPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p.gate.p(filepath.Dir(ProgramPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.u.ownFolder(p.gate.p(filepath.Dir(ProgramPath))); err != nil {
		t.Fatal(err)
	}
	p.u.Gate.RootUID++
	if err := p.u.ownFolder(p.gate.p(filepath.Dir(ProgramPath))); err == nil {
		t.Error("another owner")
	}
}

func TestLeftoversAreRemoved(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "good", p.key)
	old, fresh := p.gate.p("/etc/serverdock-agent/.new1"), p.gate.p("/etc/serverdock-agent/.new2")
	p.put("/etc/serverdock-agent/.new1", "x", 0o600)
	p.put("/etc/serverdock-agent/.new2", "x", 0o600)
	then := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(old, then, then)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(old); err == nil {
		t.Error("an old leftover stays")
	}
	if _, err := os.Lstat(fresh); err != nil {
		t.Error("a file that may be being written was removed")
	}
}

// Every refusal leaves the installed program and the floor as they were, and nothing behind.
func TestInstallRefuses(t *testing.T) {
	other := releasetest.NewKey(t)
	for name, spoil := range map[string]func(p *published){
		"a signature by another key": func(p *published) { p.publish("0.7.0", "0.5.0", "bad", other) },
		"a retired key": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			ks, _ := release.NewKeySet(p.key.PublicPEM, []byte(release.PlaceholderMarker))
			p.put(KeysDir+"/retired", ks.IDs()[0]+"\n", 0o644)
		},
		"a changed manifest": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.files[release.HostManifestName] = append(p.files[release.HostManifestName], '\n')
		},
		"older than the floor": func(p *published) { p.publish("0.4.9", "0.4.0", "bad", p.key) },
		"another program than the listed": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.files[release.NameHostAMD64] = []byte("bax")
		},
		"a longer program": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.files[release.NameHostAMD64] = []byte("bad and more")
		},
		"another architecture": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.u.GOARCH = "riscv64"
		},
		"its own check fails": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.u.SelfCheck = func(context.Context, string) (Stamp, error) { return Stamp{}, errors.New("no") }
		},
		"no keys": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			_ = os.RemoveAll(p.gate.p(KeysDir))
		},
		"keys that others can write": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			_ = os.Chmod(p.gate.p(KeysDir), 0o777)
		},
		"a plain address": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.put(EnvFile, "SERVERDOCK_RELEASE_BASE_URL=http://releases.example.test\n", 0o644)
		},
		"a floor that cannot be read": func(p *published) {
			p.publish("0.7.0", "0.5.0", "bad", p.key)
			p.put(FloorFile, "0.6.0\n", 0o666)
		},
	} {
		p := newPublished(t)
		p.publish("0.6.0", "0.5.0", "good", p.key)
		if err := p.install(); err != nil {
			t.Fatal(err)
		}
		spoil(p)
		if err := p.install(); err == nil {
			t.Errorf("%s: installed", name)
		}
		if p.installed() != "good" {
			t.Errorf("%s: the program is %q", name, p.installed())
		}
		if b, _ := os.ReadFile(p.gate.p(FloorFile)); string(b) != "0.6.0\n" {
			t.Errorf("%s: floor %q", name, b)
		}
		if left, _ := filepath.Glob(p.gate.p(filepath.Dir(ProgramPath)) + "/.stage*"); len(left) != 0 {
			t.Errorf("%s: left %v", name, left)
		}
	}
}

// A program that does not answer is taken back.
func TestNoAnswerBringsTheOldBack(t *testing.T) {
	p := newPublished(t)
	p.publish("0.6.0", "0.5.0", "good", p.key)
	if err := p.install(); err != nil {
		t.Fatal(err)
	}
	p.publish("0.7.0", "0.7.0", "mute", p.key)
	p.u.Ping = func(context.Context) error { return errors.New("no answer") }
	if err := p.install(); err == nil || p.installed() != "good" || p.u.floor() != "0.6.0" {
		t.Errorf("%v %q floor %q", err, p.installed(), p.u.floor())
	}
	// On a first install there is nothing to bring back: nothing stays.
	q := newPublished(t)
	q.publish("0.7.0", "0.7.0", "mute", q.key)
	q.u.Ping = p.u.Ping
	if err := q.install(); err == nil || q.installed() != "" {
		t.Errorf("%v %q", err, q.installed())
	}
}

// A run that is cut before or after the rename leaves a whole program, and the next run works.
func TestCutRun(t *testing.T) {
	for _, at := range []string{"fetched", "renamed"} {
		p := newPublished(t)
		p.publish("0.6.0", "0.5.0", "good", p.key)
		if err := p.install(); err != nil {
			t.Fatal(err)
		}
		p.publish("0.7.0", "0.6.0", "next", p.key)
		p.u.Hook = func(step string) error {
			if step == at {
				return errors.New("cut")
			}
			return nil
		}
		if err := p.install(); err == nil {
			t.Fatal("not cut")
		}
		if want := map[string]string{"fetched": "good", "renamed": "next"}[at]; p.installed() != want || p.u.floor() != "0.6.0" {
			t.Errorf("%s: %q floor %q", at, p.installed(), p.u.floor())
		}
		p.u.Hook = nil
		if err := p.install(); err != nil || p.installed() != "next" || p.u.floor() != "0.7.0" {
			t.Errorf("after %s: %v %q", at, err, p.installed())
		}
	}
}
