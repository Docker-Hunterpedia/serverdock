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

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// published is a release on a loopback address, and a server that installs from it.
type published struct {
	t     *testing.T
	gate  Gate
	put   func(string, string, os.FileMode)
	files map[string][]byte
	key   releasetest.Key
	u     *Updater
	pings int
}

func newPublished(t *testing.T) *published {
	g, put := machine(t)
	p := &published{t: t, gate: g, put: put, files: map[string][]byte{}, key: releasetest.NewKey(t)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	if err := os.MkdirAll(g.p(filepath.Dir(ProgramPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	p.u = &Updater{Gate: g, GOOS: "linux", GOARCH: "amd64",
		SelfCheck: func(context.Context, string) error { return nil },
		Ping:      func(context.Context) error { p.pings++; return nil }}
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
	if err := p.install(); err != nil || p.installed() != "one" || p.pings != 1 || p.u.floor() != "0.4.0" {
		t.Fatalf("%v %q floor %q", err, p.installed(), p.u.floor())
	}
	p.publish("0.6.0", "0.5.0", "two", p.key)
	if err := p.install(); err != nil || p.installed() != "two" || p.u.floor() != "0.5.0" {
		t.Fatalf("%v %q floor %q", err, p.installed(), p.u.floor())
	}
	st, err := os.Stat(p.gate.p(ProgramPath))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Errorf("%v %v", st.Mode(), err)
	}
	// The floor is never lowered.
	p.publish("0.7.0", "0.1.0", "three", p.key)
	if err := p.install(); err != nil || p.u.floor() != "0.5.0" {
		t.Errorf("%v floor %q", err, p.u.floor())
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
			p.u.SelfCheck = func(context.Context, string) error { return errors.New("no") }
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
			p.put(FloorFile, "0.5.0\n", 0o666)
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
		if b, _ := os.ReadFile(p.gate.p(FloorFile)); string(b) != "0.5.0\n" {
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
	if err := p.install(); err == nil || p.installed() != "good" || p.u.floor() != "0.5.0" {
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
		if want := map[string]string{"fetched": "good", "renamed": "next"}[at]; p.installed() != want || p.u.floor() != "0.5.0" {
			t.Errorf("%s: %q floor %q", at, p.installed(), p.u.floor())
		}
		p.u.Hook = nil
		if err := p.install(); err != nil || p.installed() != "next" || p.u.floor() != "0.6.0" {
			t.Errorf("after %s: %v %q", at, err, p.installed())
		}
	}
}
