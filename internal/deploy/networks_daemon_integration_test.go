//go:build integration

package deploy

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Own, shared and offline services after Docker was restarted, and after it was killed with
// everything in it, as a reboot does. SD_TEST_DOCKERD_RESTART and SD_TEST_DOCKERD_KILL are
// shell commands that do that to the Docker these tests use: only ever a throwaway one.
func TestNetworksSurviveADockerRestart(t *testing.T) {
	cmds := []string{os.Getenv("SD_TEST_DOCKERD_RESTART"), os.Getenv("SD_TEST_DOCKERD_KILL")}
	if cmds[0] == "" {
		t.Skip("SD_TEST_DOCKERD_RESTART is not set")
	}
	n := newIsoRig(t)
	url := listener(t)
	separated := n.separate()
	n.call("networks.shared_create", map[string]any{"server": "", "name": "bridge", "members": []map[string]any{
		{"project": "p", "service": "web"}, {"project": "other", "service": "worker"}}})
	separated["p/web>other/worker"] = "worker.other.internal"
	separated["other/worker>p/web"] = "web.p.internal"
	n.offline("db")
	for _, cmd := range cmds {
		if cmd == "" {
			continue
		}
		if out, err := exec.Command("sh", "-c", cmd).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", cmd, err, out)
		}
		containers := []string{n.container("p/web"), n.container("p/api"), n.container("p/db"), n.container("other/worker")}
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
			out, err := exec.Command("docker", append([]string{"inspect", "-f", "{{.State.Running}}"}, containers...)...).Output()
			if err == nil && !strings.Contains(string(out), "false") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the containers did not come back: %v %s", err, out)
			}
		}
		time.Sleep(2 * time.Second)
		n.matrix("after "+cmd, separated)
		if reaches8(n.container("p/db"), url) {
			t.Error("the app without internet reaches outside after " + cmd)
		}
	}
}

// On a Docker that filters nothing (iptables off in daemon.json) networks separate nothing:
// first the attack, then what ServerDock does. SD_TEST_NO_FILTER says the Docker these tests
// use is such a one.
func TestNetworksWhereDockerDoesNotFilterRefuses(t *testing.T) {
	if os.Getenv("SD_TEST_NO_FILTER") == "" {
		t.Skip("SD_TEST_NO_FILTER is not set")
	}
	n := newIsoRig(t)
	var said []string
	n.nets.cfg.Alert = func(_, why string) { said = append(said, why) }

	// Refused before anything is stored.
	for _, in := range []string{
		`{"project":"p","create":[{"name":"back","services":["db"]}]}`,
		`{"project":"p","internet":[{"service":"db","on":false}]}`,
	} {
		var err error
		var confirm *actions.UserError
		_, err = n.x.reg.Invoke(context.Background(), n.admin, "networks.save", []byte(in), actions.Options{})
		if errors.As(err, &confirm) && confirm.Code == codeConfirmReach {
			t.Fatalf("asked to confirm a separation that does not separate: %s", in)
		}
		if err == nil || !strings.Contains(err.Error(), "do not separate anything") {
			t.Errorf("not refused: %s: %v", in, err)
		}
		t.Log(err)
	}
	var rows int
	if err := n.x.st.R.QueryRow(`SELECT (SELECT count(*) FROM networks) + (SELECT count(*) FROM services WHERE no_internet = 1 OR network_rev > 0)`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("stored: %d %v", rows, err)
	}

	// The attack that the refusal is about: a separation saved earlier (an upgrade, a changed
	// daemon.json) is applied, and web still reaches db's address.
	mustExec(t, n.x.st, `INSERT INTO networks(id, project_id, name, created_at) VALUES (31, 1, 'back', 'x')`)
	mustExec(t, n.x.st, `INSERT INTO network_members(network_id, service_id) VALUES (31, ?)`, n.svc["p/db"])
	n.nets.Repair(context.Background(), "")
	db := n.container("p/db")
	got := false
	for _, ip := range n.addresses(db) {
		if body, ok := isoFetch(n.container("p/web"), ip); ok && body == "app-"+db[:12] {
			got = true
			t.Logf("web reaches the separated db at %s", ip)
		}
	}
	if !got {
		t.Error("web does not reach db: this Docker filters, so the test proves nothing")
	}
	if len(said) == 0 || !strings.Contains(said[len(said)-1], "do not separate anything") {
		t.Errorf("no alert: %q", said)
	}
	view, err := n.x.reg.Invoke(context.Background(), n.admin, "projects.networks", []byte(`{"project":"p"}`), actions.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", view.Out)
}
