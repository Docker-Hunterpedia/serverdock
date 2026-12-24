//go:build integration

package agentops_test

import (
	"context"
	"log/slog"
	"os/exec"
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
}

func volumeSocketRig(t *testing.T) *agentops.Client {
	t.Helper()
	d := dockerapi.New("/var/run/docker.sock")
	t.Cleanup(d.Close)
	ops, err := agentops.Handlers(agentops.Deps{Docker: d, Instance: vcInstance, CheckCreate: policy.CheckCreateAgent, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return hubClient(t, ops)
}

// Plan 0042: beside a running app, a log that is truncated and a file that only grows do not
// fail the copy.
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
			"cd /data && echo z > z && while true; do truncate -s 4M log; echo x >> grows; truncate -s 100 log; done"},
	} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	c := volumeSocketRig(t)
	changed := int64(0)
	for range 10 {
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
	t.Log("changed files over ten copies:", changed)
}
