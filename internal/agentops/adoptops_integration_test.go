//go:build integration

package agentops

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0044, D3: the adoption's ops against a real Docker.

const adoptInstance = "44d00000000000000000000000000000"

type adoptReal struct {
	t      *testing.T
	h      *handlers
	ops    map[string]agent.Handler
	client *Client
	during func() // runs when a folder is judged for the second time
	judged int
}

type adoptCaller map[string]agent.Handler

func (a adoptCaller) Call(ctx context.Context, op string, args any, _ func(agent.Line)) (json.RawMessage, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	out, err := a[op](ctx, raw, nil)
	if err != nil {
		return nil, err
	}
	return json.Marshal(out)
}

func dock(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func newAdoptReal(t *testing.T) *adoptReal {
	t.Helper()
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	d := dockerapi.New("/var/run/docker.sock")
	t.Cleanup(d.Close)
	rules, err := policy.NewBindRules(policy.BindConfig{DockerSocket: "/var/run/docker.sock", DockerRootDir: func() string {
		dir, _ := d.DataRoot(context.Background())
		return dir
	}})
	if err != nil {
		t.Fatal(err)
	}
	r := &adoptReal{t: t, h: &handlers{Deps: Deps{Docker: d}}}
	table, err := Handlers(Deps{Docker: d, Instance: adoptInstance, CheckCreate: policy.CheckCreateAgent, PanelOps: PanelOps, AdoptFolder: func(p string) (string, error) {
		if r.judged++; r.judged == 2 && r.during != nil {
			r.during()
		}
		return rules.Copyable(p)
	}})
	if err != nil {
		t.Fatal(err)
	}
	r.ops, r.client = table, NewClient(adoptCaller(table))
	return r
}

// old starts a container of somebody else and returns how an adoption names it.
func (r *adoptReal) old(name string, args ...string) AdoptRef {
	r.t.Helper()
	_ = exec.Command("docker", "rm", "-f", "-v", name).Run()
	r.t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	dock(r.t, append([]string{"run", "-d", "--name", name, "--network", "none"}, args...)...)
	created, err := time.Parse(time.RFC3339Nano, dock(r.t, "inspect", "-f", "{{.Created}}", name))
	if err != nil {
		r.t.Fatal(err)
	}
	return AdoptRef{ID: dock(r.t, "inspect", "-f", "{{.Id}}", name), Created: created.Unix()}
}

func (r *adoptReal) volume(name string) string {
	r.t.Helper()
	_ = exec.Command("docker", "volume", "rm", name).Run()
	r.t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", name).Run() })
	dock(r.t, "volume", "create", name)
	return name
}

// fresh makes a new volume of service 1, as the adoption does.
func (r *adoptReal) fresh(short string) string {
	r.t.Helper()
	name := "sd-" + adoptInstance[:8] + "-s1-" + short
	_ = exec.Command("docker", "volume", "rm", name).Run()
	r.t.Cleanup(func() { _ = exec.Command("docker", "volume", "rm", name).Run() })
	if err := r.client.VolumeCreateNew(context.Background(), name, 1); err != nil {
		r.t.Fatal(err)
	}
	return name
}

// folderBase is a place for test folders that not every user can write into, which /tmp is.
func folderBase(t *testing.T) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	wd, _ := os.Getwd()
	for _, base := range []string{"/srv", home, wd} {
		dir, err := os.MkdirTemp(base, "sd-44d-")
		if err != nil {
			continue
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		if strings.HasPrefix(dir, "/root/") || strings.HasPrefix(dir, "/tmp/") {
			continue
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	t.Fatal("no folder to test in")
	return ""
}

func (r *adoptReal) look(volume, script string) string {
	return dock(r.t, "run", "--rm", "--network", "none", "-v", volume+":/v", "alpine", "sh", "-c", "cd /v && "+script)
}

func adoptCode(err error) string {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return ""
}

// A config file cannot go through a link of the image, and a user with a name cannot be given
// a file only the owner reads: both are said by the dry run, about the old container.
func TestIntegrationAdoptSingleFileRules(t *testing.T) {
	r := newAdoptReal(t)
	base := folderBase(t)
	var confs [3]string // one each: two mounts of one file are refused for themselves
	for i := range confs {
		confs[i] = filepath.Join(base, strconv.Itoa(i))
		if err := os.WriteFile(confs[i], []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ref := r.old("sd-44d-ops-links", "--user", "nobody", "-v", confs[0]+":/var/run/app.conf", "-v", confs[1]+":/etc/ssl/cert.pem", "-v", confs[2]+":/etc/app.conf", "alpine", "sleep", "600")
	read := adoptCaller(AdoptHandlers(AdoptDeps{Docker: r.h.Docker, Folder: func(p string) (string, error) { return p, nil }}))
	res, err := NewClient(read).AdoptReadValues(context.Background(), []AdoptRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	c := res.Containers[0]
	got := map[string]string{}
	for _, f := range c.Raw.Files {
		got[f.Target] = f.Refused
	}
	for target, want := range map[string]string{"/var/run/app.conf": "/var/run is a symbolic link", "/etc/ssl/cert.pem": "/etc/ssl/cert.pem is a symbolic link", "/etc/app.conf": "a name and not a number"} {
		if !strings.Contains(got[target], want) {
			t.Errorf("%s: %q", target, got[target])
		}
	}
	for _, m := range c.Mounts {
		if m.FileMode != 0o600 {
			t.Errorf("%s: mode %04o", m.Target, m.FileMode)
		}
	}
}

func TestIntegrationAdoptCopy(t *testing.T) {
	r := newAdoptReal(t)
	ctx := context.Background()
	base := folderBase(t)
	folder, conf := filepath.Join(base, "files"), filepath.Join(base, "app.conf")
	if err := os.MkdirAll(filepath.Join(folder, "sub"), 0o750); err != nil {
		t.Fatal(err)
	}
	for p, body := range map[string]string{filepath.Join(folder, "sub", "a"): "in the folder", conf: "password=x\n"} {
		if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	// A socket is in the folder: Docker's stream leaves it out without a word.
	sock, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(folder, "sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	sock.SetUnlinkOnClose(false)
	sock.Close()
	data, nested := r.volume("sd-44d-ops-data"), r.volume("sd-44d-ops-nested")
	dock(t, "run", "--rm", "--network", "none", "-v", data+":/d", "-v", nested+":/n", "alpine", "sh", "-c",
		"echo other > /n/theirs && cd /d && echo hi > a && ln a b && ln -s ../out c && chmod 4750 a && mkfifo p && truncate -s 3M sparse && chown 999:998 . && chmod 0700 .")
	ref := r.old("sd-44d-ops-app", "-v", data+":/data", "-v", nested+":/data/nested", "-v", conf+":/etc/app.conf", "-v", folder+":/files", "alpine", "sleep", "600")
	args := AdoptCopyArgs{Ref: ref, Target: "/data", Kind: AdoptVolume, Source: data, Volume: r.fresh("data"), Service: 1}

	// Running: nothing is copied.
	if _, err := r.client.AdoptCopy(ctx, args); adoptCode(err) != agent.CodeConflict {
		t.Fatalf("copied while running: %v", err)
	}
	if _, err := r.client.AdoptFile(ctx, AdoptFileArgs{Ref: ref, Target: "/etc/app.conf", Source: conf}); adoptCode(err) != agent.CodeConflict {
		t.Fatalf("read while running: %v", err)
	}
	st, err := r.client.AdoptStop(ctx, AdoptStopArgs{Ref: ref, GraceS: 1})
	if err != nil || st.Running {
		t.Fatalf("%+v %v", st, err)
	}

	res, err := r.client.AdoptCopy(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	got := r.look(args.Volume, "find . | sort; stat -c '%a %u %g' . a; cat a; stat -c %s sparse; stat -c %h b; readlink c")
	want := ".\n./a\n./b\n./c\n./nested\n./p\n./sparse\n700 999 998\n4750 0 0\nhi\n3145728\n2\n../out"
	// The nested volume's mount point is there and empty.
	if got != want {
		t.Errorf("the copy holds:\n%s", got)
	}
	if res.Bytes != 3+3<<20 {
		t.Errorf("%+v", res)
	}
	// The same volume is not empty any more: a second copy writes nothing.
	if _, err := r.client.AdoptCopy(ctx, args); adoptCode(err) != agent.CodeConflict {
		t.Errorf("copied into a full volume: %v", err)
	}
	// Another volume than the confirmed one.
	other := args
	other.Source = nested
	if _, err := r.client.AdoptCopy(ctx, other); adoptCode(err) != agent.CodeConflict {
		t.Errorf("copied another source: %v", err)
	}

	files := AdoptCopyArgs{Ref: ref, Target: "/files", Kind: AdoptFolder, Source: folder, Volume: r.fresh("files"), Service: 1}
	r.judged = 0
	if _, err := r.client.AdoptCopy(ctx, files); err != nil {
		t.Fatal(err)
	}
	if got := r.look(files.Volume, "find . | sort; cat sub/a"); got != ".\n./sub\n./sub/a\nin the folder" {
		t.Errorf("%q", got)
	}

	file, err := r.client.AdoptFile(ctx, AdoptFileArgs{Ref: ref, Target: "/etc/app.conf", Source: conf})
	if err != nil || string(file) != "password=x\n" {
		t.Fatalf("%q %v", file, err)
	}

	// The folder is replaced while it is copied (D3-5).
	files.Volume = r.fresh("files2")
	r.judged, r.during = 0, func() {
		if err := os.Rename(folder, folder+".was"); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(folder, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.client.AdoptCopy(ctx, files); adoptCode(err) != agent.CodeConflict {
		t.Errorf("a replaced folder passed: %v", err)
	}
	r.during = nil
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.AdoptCopy(ctx, files); adoptCode(err) != agent.CodePolicy || !strings.Contains(err.Error(), "writable by every user") {
		t.Errorf("below a world-writable folder: %v", err)
	}
	if left := dock(t, "ps", "-aq", "--filter", "label="+policy.LabelVolumeCopy, "--filter", "label="+LabelInstance+"="+adoptInstance); left != "" {
		t.Errorf("a helper is left: %s", left)
	}
	if got := dock(t, "inspect", "-f", "{{.State.Status}}", ref.ID); got != "exited" {
		t.Errorf("the old container: %s", got)
	}
}

// D3-10: a device node is refused, and nothing passes as a whole copy.
func TestIntegrationAdoptCopyRefusesADevice(t *testing.T) {
	r := newAdoptReal(t)
	data := r.volume("sd-44d-dev-data")
	dock(t, "run", "--rm", "--network", "none", "-v", data+":/d", "alpine", "mknod", "/d/null", "c", "1", "3")
	ref := r.old("sd-44d-dev-app", "-v", data+":/data", "alpine", "sleep", "600")
	dock(t, "stop", "-t", "1", ref.ID)
	_, err := r.client.AdoptCopy(context.Background(), AdoptCopyArgs{Ref: ref, Target: "/data", Kind: AdoptVolume, Source: data, Volume: r.fresh("dev"), Service: 1})
	if adoptCode(err) != agent.CodePolicy {
		t.Fatalf("%v", err)
	}
}

// M2: a stop that was sent is waited for although the caller gave up, and the policy and a
// start work by id.
func TestIntegrationAdoptStopStartPolicy(t *testing.T) {
	r := newAdoptReal(t)
	ref := r.old("sd-44d-stop-app", "--restart", "on-failure:3", "alpine", "sh", "-c", "trap '' TERM; while :; do sleep 1; done")
	state := func() string {
		return dock(t, "inspect", "-f", "{{.State.Status}} {{.HostConfig.RestartPolicy.Name}} {{.HostConfig.RestartPolicy.MaximumRetryCount}}", ref.ID)
	}
	if err := r.client.AdoptPolicy(context.Background(), AdoptPolicyArgs{Ref: ref, Name: "no"}); err != nil || state() != "running no 0" {
		t.Fatalf("%v: %s", err, state())
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(time.Second, cancel)
	st, err := r.client.AdoptStop(ctx, AdoptStopArgs{Ref: ref, GraceS: 4})
	if err != nil || st.Running || st.StartedAt == "" || state() != "exited no 0" {
		t.Fatalf("%+v %v: %s", st, err, state())
	}
	if err := r.client.AdoptPolicy(context.Background(), AdoptPolicyArgs{Ref: ref, Name: "on-failure", Max: 3}); err != nil || state() != "exited on-failure 3" {
		t.Fatalf("%v: %s", err, state())
	}
	for range 2 { // a second start is harmless
		if err := r.client.AdoptStart(context.Background(), ref); err != nil {
			t.Fatal(err)
		}
	}
	if state() != "running on-failure 3" {
		t.Fatal(state())
	}
}

// M5: what a real Docker lists is enough to see a second copy of a Compose service, and one
// that was stopped is not taken for running.
func TestIntegrationAdoptReadSeesANewcomer(t *testing.T) {
	r := newAdoptReal(t)
	read := AdoptHandlers(AdoptDeps{Docker: r.h.Docker, Folder: func(p string) (string, error) { return p, nil }})
	labels := []string{"--label", "com.docker.compose.project=sd-44d-shop", "--label", "com.docker.compose.service=web"}
	old := r.old("sd-44d-shop-web-1", append(labels, "alpine", "sleep", "600")...)
	dock(t, "stop", "-t", "1", old.ID)
	again := r.old("sd-44d-shop-web-2", append(labels, "alpine", "sleep", "600")...)
	get := func() []AdoptOther {
		got, err := NewClient(adoptCaller(read)).AdoptRead(context.Background(), []AdoptRef{old})
		if err != nil {
			t.Fatal(err)
		}
		return got.Containers[0].Newcomers
	}
	if got := get(); len(got) != 1 || got[0].ID != again.ID || got[0].Name != "sd-44d-shop-web-2" {
		t.Fatalf("%+v", got)
	}
	dock(t, "stop", "-t", "1", again.ID)
	if got := get(); len(got) != 0 {
		t.Fatalf("a stopped one: %+v", got)
	}
}
