//go:build integration

package agentops_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os/exec"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// Plan 0042 B1 and B2 against a real Docker: owners, modes, links and the root directory come
// out as they are, and the app is stopped for the copy and runs again.
func TestIntegrationVolumeOut(t *testing.T) {
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	vol, app := "sd-01234567-s7-vbtest", "sd-vb-volume-out"
	cleanup := func() {
		_ = exec.Command("docker", "rm", "-f", "-v", app).Run()
		_ = exec.Command("docker", "volume", "rm", vol).Run()
	}
	cleanup()
	t.Cleanup(cleanup)
	docker("volume", "create", "--label", agentops.LabelManaged+"=1", "--label", agentops.LabelInstance+"="+vcInstance, "--label", agentops.LabelService+"=7", vol)
	docker("run", "--rm", "--network", "none", "-v", vol+":/data", "alpine", "sh", "-c",
		"cd /data && echo hi > a && ln a b && ln -s ../out c && chmod 4750 a && mkfifo p && chown 999:998 . && chmod 0700 .")
	id := docker("run", "-d", "--name", app, "--network", "none", "-v", vol+":/data",
		"--label", agentops.LabelManaged+"=1", "--label", agentops.LabelInstance+"="+vcInstance, "--label", agentops.LabelProject+"=3",
		"--label", agentops.LabelService+"=7", "--label", agentops.LabelDeploy+"=1", "--label", agentops.LabelAttempt+"=1",
		"alpine", "sleep", "600")
	c := volumeSocketRig(t)
	var names []string
	res, err := c.VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vol, Hold: id, Grace: 1, MaxS: 120}, readAll(&names))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"./", "./a", "./b", "./c", "./p"}) || res.Bytes != 3 {
		t.Fatalf("%+v %q", res, names)
	}
	if got := docker("inspect", "-f", "{{.State.Running}}", app); got != "true" {
		t.Fatal("the app is not running:", got)
	}
	if got := docker("ps", "-aq", "--filter", "label="+policy.LabelVolumeCopy, "--filter", "label="+agentops.LabelInstance+"="+vcInstance); got != "" {
		t.Fatal("a helper is left:", got)
	}

	// A container started by hand, without our labels, that can write to the volume: a copy
	// with Stop is refused and the app is not stopped. Read-only, it is fine.
	hand := "sd-43a-by-hand"
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", hand).Run() })
	_ = exec.Command("docker", "rm", "-f", hand).Run()
	docker("run", "-d", "--name", hand, "--network", "none", "-v", vol+":/d", "alpine", "sleep", "600")
	started := docker("inspect", "-f", "{{.State.StartedAt}}", app)
	args := agentops.VolumeOutArgs{Service: 7, Volume: vol, Hold: id, Grace: 1, MaxS: 120}
	if _, err := c.VolumeOut(context.Background(), args, readAll(&names)); err == nil || !strings.Contains(err.Error(), "can write to this volume") {
		t.Fatal(err)
	}
	if got := docker("inspect", "-f", "{{.State.StartedAt}}", app); got != started {
		t.Fatal("the app was stopped")
	}
	docker("rm", "-f", hand)
	docker("run", "-d", "--name", hand, "--network", "none", "-v", vol+":/d:ro", "alpine", "sleep", "600")
	if _, err := c.VolumeOut(context.Background(), args, readAll(&names)); err != nil {
		t.Fatal(err)
	}

	// A writable bind of the volume's folder writes to it as well; one of the folder above
	// does not count.
	folder := docker("volume", "inspect", "-f", "{{.Mountpoint}}", vol)
	for bind, refused := range map[string]bool{folder: true, folder + ":ro": false, path.Dir(folder): false} {
		source, mode, _ := strings.Cut(bind, ":")
		target := source + ":/d"
		if mode != "" {
			target += ":" + mode
		}
		docker("rm", "-f", hand)
		docker("run", "-d", "--name", hand, "--network", "none", "-v", target, "alpine", "sleep", "600")
		_, err := c.VolumeOut(context.Background(), args, readAll(&names))
		if refused != (err != nil) || refused && !strings.Contains(err.Error(), "can write to this volume") {
			t.Errorf("%s: %v", bind, err)
		}
	}
}

func volumeSocketRig(t *testing.T) *agentops.Client {
	t.Helper()
	d := dockerapi.New("/var/run/docker.sock")
	t.Cleanup(d.Close)
	ops, err := agentops.Handlers(agentops.Deps{Docker: d, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, PanelOps: agentops.PanelOps, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return hubClient(t, ops)
}

// Plan 0042: beside a running app, a log that is truncated and a file that only grows do not
// fail the copy. The log is large for a moment, about 30 times a second: without the pause five
// readings in a row could be cut at it, and giving up then is right (maxStuck).
func TestIntegrationVolumeOutLive(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	vol, app := "sd-01234567-s7-vblive", "sd-vb-volume-live"
	cleanup := func() {
		_ = exec.Command("docker", "rm", "-f", "-v", app).Run()
		_ = exec.Command("docker", "volume", "rm", vol).Run()
	}
	cleanup()
	t.Cleanup(cleanup)
	for _, args := range [][]string{
		{"volume", "create", "--label", agentops.LabelManaged + "=1", "--label", agentops.LabelInstance + "=" + vcInstance, "--label", agentops.LabelService + "=7", vol},
		{"run", "-d", "--name", app, "--network", "none", "-v", vol + ":/data", "alpine", "sh", "-c",
			"cd /data && echo z > z && while true; do truncate -s 4M log; echo x >> grows; truncate -s 100 log; sleep 0.03; done"},
	} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	c := volumeSocketRig(t)
	changed, copies := int64(0), 0
	for ; copies < 10 || changed == 0; copies++ {
		if copies == 500 {
			t.Fatalf("none of %d copies met a file that was being cut", copies)
		}
		var names []string
		res, err := c.VolumeOut(context.Background(), agentops.VolumeOutArgs{Service: 7, Volume: vol, Live: true, MaxS: 120}, readAll(&names))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(names, "./z") {
			t.Fatal("the files after the changing one are missing:", names)
		}
		changed += res.Changed
	}
	t.Logf("changed files over %d copies: %d", copies, changed)
}

// Plan 0042: a volume restored from its copy is the volume: owners, modes, links, long names.
func TestIntegrationVolumeRoundTrip(t *testing.T) {
	if exec.Command("docker", "info").Run() != nil {
		t.Skip("no Docker")
	}
	from, to := "sd-01234567-s7-vbfrom", "sd-01234567-s7-vbto"
	cleanup := func() { _ = exec.Command("docker", "volume", "rm", from, to).Run() }
	cleanup()
	t.Cleanup(cleanup)
	docker := func(args ...string) string {
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return string(out)
	}
	for _, v := range []string{from, to} {
		docker("volume", "create", "--label", agentops.LabelManaged+"=1", "--label", agentops.LabelInstance+"="+vcInstance, "--label", agentops.LabelService+"=7", v)
	}
	long := strings.Repeat("n", 150)
	docker("run", "--rm", "--network", "none", "-v", from+":/data", "alpine", "sh", "-c",
		"cd /data && mkdir -p d/e && echo hello > d/e/"+long+" && ln d/e/"+long+" hard && ln -s ../../etc/passwd soft && echo x > suid && chown 70:71 suid && chmod 4750 suid && mkdir empty && chmod 1777 empty && head -c 3000000 /dev/urandom > big && chown 70:70 . && chmod 700 .")
	c := volumeSocketRig(t)
	ctx := context.Background()
	var copied bytes.Buffer
	if _, err := c.VolumeOut(ctx, agentops.VolumeOutArgs{Service: 7, Volume: from, MaxS: 120}, func(r io.Reader) error {
		_, err := io.Copy(&copied, r)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want, err := agentops.SumTree(agentops.NewVolumeTar(bytes.NewReader(copied.Bytes()), agentops.TarOptions{}))
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.VolumeIn(ctx, agentops.VolumeInArgs{Service: 7, Volume: to, Bytes: want.Bytes}, func(w io.Writer) error {
		_, err := w.Write(copied.Bytes())
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.TreeSHA256 != want.SHA256 || res.Entries != want.Entries || res.Bytes != want.Bytes {
		t.Fatalf("%+v %+v", res, want)
	}
	list := func(v string) string {
		return docker("run", "--rm", "--network", "none", "-v", v+":/data:ro", "alpine", "sh", "-c",
			"cd /data && find . | sort | xargs stat -c '%A %u:%g %h %Y %n' && find . -type f | sort | xargs md5sum && readlink soft")
	}
	if a, b := list(from), list(to); a != b {
		t.Fatal("the volumes differ:\n", a, b)
	}
}
