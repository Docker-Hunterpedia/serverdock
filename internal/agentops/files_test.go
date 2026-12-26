package agentops

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

const fileSecret = "token = s3cret-value-1"

// filesRig is an agent with one container that was created and never started. In its image
// /etc is a directory, /etc/app a link to /data, /etc/run a link to nowhere, /etc/nginx.conf a file.
func filesRig(t *testing.T) (*rig, *fakeContainer) {
	t.Helper()
	r := newRig(t)
	r.fd.fs = map[string]fakePath{
		"/etc": {mode: os.ModeDir | 0o755}, "/data": {mode: os.ModeDir | 0o755}, "/etc/own": {mode: os.ModeDir | 0o700},
		"/etc/app": {mode: os.ModeSymlink | 0o777, link: "/data"}, "/etc/nginx.conf": {mode: 0o644},
		"/etc/link.conf": {mode: os.ModeSymlink | 0o777, link: "/etc/nginx.conf"}, "/etc/fifo": {mode: os.ModeNamedPipe | 0o600},
	}
	return r, r.fd.add(&fakeContainer{Name: "sd-shop-web-d1-a1", Labels: ours(nil), State: "created", Started: "0001-01-01T00:00:00Z"})
}

func put(r *rig, id, path string, mode int) error {
	return r.cl.FilesPut(context.Background(), id, []FileMount{{Path: path, Mode: mode, Content: fileSecret}})
}

func TestFilesPutMakesOnlyWhatIsMissing(t *testing.T) {
	r, c := filesRig(t)
	for path, want := range map[string]struct {
		dir     string
		entries []string
	}{
		"/etc/nginx.conf":     {"/etc", []string{"nginx.conf"}}, // a file of the image is replaced
		"/etc/own/a":          {"/etc/own", []string{"a"}},      // an existing directory is not in the archive
		"/etc/x/y/z.conf":     {"/etc", []string{"x/", "x/y/", "x/y/z.conf"}},
		"/root.conf":          {"/", []string{"root.conf"}},
		"/new/dir/file.conf":  {"/", []string{"new/", "new/dir/", "new/dir/file.conf"}},
		"/etc/own/deep/a.env": {"/etc/own", []string{"deep/", "deep/a.env"}},
	} {
		r.fd.mu.Lock()
		r.fd.puts, r.fd.putDirs = nil, nil
		r.fd.mu.Unlock()
		if err := put(r, c.ID, path, 0o440); err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		var names []string
		for _, h := range r.fd.puts {
			names = append(names, h.Name)
			if h.Typeflag == tar.TypeDir && (h.Mode != 0o755 || h.Uid != 0 || h.Gid != 0) {
				t.Errorf("%s: directory %+v", path, h)
			}
			if h.Typeflag == tar.TypeReg && (h.Mode != 0o440 || h.Uid != 0) {
				t.Errorf("%s: file %+v", path, h)
			}
		}
		if len(r.fd.putDirs) != 1 || r.fd.putDirs[0] != want.dir || strings.Join(names, "|") != strings.Join(want.entries, "|") {
			t.Errorf("%s: wrote %v into %v", path, names, r.fd.putDirs)
		}
		if got := string(r.fd.archives[want.dir+"/"+want.entries[len(want.entries)-1]]); got != fileSecret {
			t.Errorf("%s: content %q", path, got)
		}
	}
}

// Every refusal: nothing is written, and the content is in no error.
func TestFilesPutRefusals(t *testing.T) {
	r, c := filesRig(t)
	refused := func(name string, err error, code, text string) {
		t.Helper()
		if !IsCode(err, code) || !strings.Contains(err.Error(), text) || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: %v", name, err)
		}
		if len(r.fd.puts) != 0 {
			t.Fatalf("%s: something was written: %+v", name, r.fd.puts)
		}
	}
	refused("a parent that is a link", put(r, c.ID, "/etc/app/x.conf", 0o444), agent.CodePolicy, "/etc/app is a symbolic link in this image and leads to /data")
	refused("a parent higher up", put(r, c.ID, "/etc/app/a/b/c", 0o444), agent.CodePolicy, "/etc/app is a symbolic link")
	refused("a target that is a link", put(r, c.ID, "/etc/link.conf", 0o444), agent.CodePolicy, "leads to /etc/nginx.conf")
	refused("a target that is a directory", put(r, c.ID, "/etc/own", 0o444), agent.CodePolicy, "is a directory")
	refused("a special file", put(r, c.ID, "/etc/fifo", 0o444), agent.CodePolicy, "special file")
	refused("a file as a parent", put(r, c.ID, "/etc/nginx.conf/x", 0o444), agent.CodePolicy, "is a file in this image")
	refused("a path of the host's kernel", put(r, c.ID, "/proc/x", 0o444), agent.CodePolicy, "/proc")
	refused("Docker's own file", put(r, c.ID, "/etc/hosts", 0o444), agent.CodePolicy, "belongs to Docker")
	refused("dots", put(r, c.ID, "/etc/../data/x", 0o444), agent.CodePolicy, "clean path")
	refused("an executable", put(r, c.ID, "/etc/x", 0o755), agent.CodePolicy, "mode")

	call := func(id, content string) error {
		_, err := r.sess.Call(context.Background(), agent.OpFilesPut, FilePutArgs{ID: id, Path: "/etc/x", Mode: 0o444, Content: content}, nil)
		return err
	}
	refused("not base64", call(c.ID, "s3cret!"), agent.CodeInvalid, "base64")
	refused("too large", call(c.ID, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", policy.MaxFileBytes+1)))), agent.CodePolicy, "32 KiB")
	refused("a NUL", call(c.ID, base64.StdEncoding.EncodeToString([]byte("s3cret\x00"))), agent.CodePolicy, "UTF-8")
	refused("a short id", call(c.ID[:12], ""), agent.CodeInvalid, "full 64-character")

	foreign := r.fd.add(&fakeContainer{Name: "other", Labels: map[string]string{"a": "b"}, State: "created"})
	refused("a container of someone else", put(r, foreign.ID, "/etc/x", 0o444), agent.CodeRefusedUnowned, "not owned")
	twin := r.fd.add(&fakeContainer{Name: "sd-shop-web-d2-a1", Labels: ours(map[string]string{LabelInstance: strings.Repeat("f", 32)}), State: "created"})
	refused("another installation's", put(r, twin.ID, "/etc/x", 0o444), agent.CodeRefusedUnowned, "not owned")
	for state, started := range map[string]string{"running": "2026-01-01T00:00:00Z", "exited": "2026-01-01T00:00:00Z", "created": "2026-01-01T00:00:00Z"} {
		ran := r.fd.add(&fakeContainer{Name: "sd-shop-web-d3-a1" + state, Labels: ours(nil), State: state, Started: started})
		refused("one that ran: "+state, put(r, ran.ID, "/etc/x", 0o444), agent.CodeConflict, "never started")
	}
}

// A mount is compared by the place it really has: its own path may lead through a link.
func TestFilesPutAndMounts(t *testing.T) {
	r, c := filesRig(t)
	c.Mounts = []map[string]any{
		{"Type": "bind", "Source": "/srv/x", "Destination": "/etc/app/in"},
		{"Type": "volume", "Name": "sd-01234567-s7-data", "Destination": "/var/lib/app"},
		{"Type": "volume", "Name": strings.Repeat("ab", 32), "Destination": "/config"},
	}
	for _, p := range []string{"/data/in/x", "/data/in", "/var/lib/app/x", "/var/lib/app", "/var/lib", "/data"} {
		if err := put(r, c.ID, p, 0o444); !IsCode(err, agent.CodePolicy) || !strings.Contains(err.Error(), "mount") {
			t.Errorf("%s: %v", p, err)
		}
	}
	if len(r.fd.puts) != 0 {
		t.Fatalf("written: %+v", r.fd.puts)
	}
	for _, p := range []string{"/data/other", "/var/lib/other", "/config/app.yml"} { // the last: a volume of this container alone
		if err := put(r, c.ID, p, 0o444); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	r.fd.mu.Lock()
	r.fd.fs["/etc/app"] = fakePath{mode: os.ModeSymlink}
	r.fd.mu.Unlock()
	if err := put(r, c.ID, "/srv/x", 0o444); !IsCode(err, agent.CodePolicy) {
		t.Errorf("a mount whose link has no answer: %v", err)
	}
}

func TestFileOwner(t *testing.T) {
	for _, c := range []struct {
		user     string
		mode     int
		uid, gid int
		refused  bool
	}{
		{"", 0o400, 0, 0, false}, {"root", 0o400, 0, 0, false}, {"0:0", 0o600, 0, 0, false}, {"1000", 0o400, 1000, 0, false},
		{"1000:2000", 0o440, 1000, 2000, false}, {"1000:staff", 0o440, 1000, 0, false},
		{"app", 0o444, 0, 0, false}, {"app:app", 0o644, 0, 0, false}, {"app", 0o400, 0, 0, true}, {"app:1000", 0o440, 0, 0, true}, {"app", 0o600, 0, 0, true},
		{"99999999999", 0o444, 0, 0, false}, {"-1", 0o400, 0, 0, true},
	} {
		uid, gid, err := fileOwner(c.user, "/etc/x", c.mode)
		if (err != nil) != c.refused || uid != c.uid || gid != c.gid {
			t.Errorf("%q %04o: %d:%d %v", c.user, c.mode, uid, gid, err)
		}
	}
}

func TestTaskWithFiles(t *testing.T) {
	r := newRig(t)
	r.fd.user = "1000:1001"
	args := TaskStartArgs{Name: "sd-shop-web-t9", Spec: taskSpec(), ImageID: imgID, Files: []FileMount{{Path: "/a", Mode: 0o400, Content: "one"}, {Path: "/b", Mode: 0o444, Content: "two"}}}
	id, err := r.cl.TaskStart(context.Background(), args)
	if err != nil {
		t.Fatal(err)
	}
	if c := r.fd.find(id); c == nil || c.State != "running" || len(r.fd.puts) != 2 || r.fd.puts[0].Uid != 1000 || r.fd.puts[0].Gid != 1001 {
		t.Fatalf("%+v %+v", c, r.fd.puts)
	}
	// It runs once, and a version of the app is not started this way.
	if _, err := r.sess.Call(context.Background(), agent.OpTaskBegin, IDArgs{ID: id}, nil); !IsCode(err, agent.CodeConflict) {
		t.Errorf("started twice: %v", err)
	}
	v := r.fd.add(&fakeContainer{Name: "sd-shop-web-d1-a1", Labels: ours(nil), State: "created"})
	if _, err := r.sess.Call(context.Background(), agent.OpTaskBegin, IDArgs{ID: v.ID}, nil); !IsCode(err, agent.CodeRefusedUnowned) || v.State != "created" {
		t.Errorf("a version: %v %s", err, v.State)
	}
	// A file that is refused: the task never starts, and it can still be found and ended.
	args.Name, args.Spec.Labels[LabelTask], args.Files[1].Path = "sd-shop-web-t10", "10", "/proc/x"
	if _, err := r.cl.TaskStart(context.Background(), args); !IsCode(err, agent.CodePolicy) {
		t.Fatalf("a bad file: %v", err)
	}
	l, err := r.cl.TaskList(context.Background())
	if err != nil || len(l) != 2 {
		t.Fatalf("%+v %v", l, err)
	}
	for _, x := range l {
		if x.Task == "10" {
			if r.fd.find(x.ID).State != "created" {
				t.Error("the task started without its files")
			}
			if _, err := r.cl.TaskEnd(context.Background(), x.ID, 0); err != nil {
				t.Error(err)
			}
		}
	}
}

// The largest file fits a request line, whatever it holds, and its content is in no log line.
func TestFilePutArgsFitAndHide(t *testing.T) {
	a := FilePutArgs{ID: strings.Repeat("a", 64), Path: "/" + strings.Repeat("é", 127), Mode: 0o444, Content: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("<", policy.MaxFileBytes)))}
	if b, err := json.Marshal(a); err != nil || len(b) > agent.MaxRequestLine-256 {
		t.Errorf("%d bytes, %v", len(b), err)
	}
	enc := base64.StdEncoding.EncodeToString([]byte(fileSecret))
	var log strings.Builder
	for _, v := range []any{FilePutArgs{Path: "/a", Content: enc}, FileMount{Path: "/a", Content: fileSecret}, []FileMount{{Path: "/a", Content: fileSecret}}, struct{ F FileMount }{FileMount{Path: "/a", Content: fileSecret}}} {
		fmt.Fprintf(&log, "%v %+v %#v %s\n", v, v, v, v)
		slog.New(slog.NewTextHandler(&log, nil)).Info("x", "v", v)
	}
	if s := log.String(); strings.Contains(s, "s3cret") || strings.Contains(s, enc) || !strings.Contains(s, "/a") {
		t.Errorf("printed: %s", s)
	}
}

func TestFilesPutHidesTheContentOnARemoteAgent(t *testing.T) {
	raw, _ := json.Marshal(FilePutArgs{ID: "x", Path: "/a", Mode: 0o444, Content: base64.StdEncoding.EncodeToString([]byte("short\n" + fileSecret + "\n"))})
	got := strings.Join(opSecrets(agent.OpFilesPut, raw), "|")
	if !strings.Contains(got, fileSecret) || strings.Contains(got, "short|") {
		t.Errorf("%q", got)
	}
	r, c := filesRig(t)
	r.fd.putErr = "could not write " + fileSecret
	h := &handlers{Deps: r.deps, network: testNet}
	raw, _ = json.Marshal(FilePutArgs{ID: c.ID, Path: "/a", Mode: 0o444, Content: base64.StdEncoding.EncodeToString([]byte(fileSecret))})
	if _, err := h.redacting(agent.OpFilesPut, h.filesPut)(context.Background(), raw, nil); err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("%v", err)
	}
}
