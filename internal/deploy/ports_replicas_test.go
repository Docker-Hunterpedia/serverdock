package deploy

// A public port of an app with several web copies (plan 0043, A and D).

import (
	"testing"
)

func TestAPortOfAnAppWithThreeCopies(t *testing.T) {
	g := newRRig(t)
	fw := &fakeForwarder{}
	g.routes.enablePorts(fw)
	d := addDeploy(t, g.st, g.svc, 1, "succeeded", "10.250.0.2")
	mustExec(t, g.st, `UPDATE services SET active_deploy_id = ? WHERE id = ?`, d, g.svc)
	ips := []string{"10.250.0.2", "10.250.0.3", "10.250.0.4"}
	for i, ip := range ips {
		mustExec(t, g.st, `INSERT INTO deploy_instances(deploy_id, k, process, replica, ip, live) VALUES (?, ?, '', ?, ?, 1)`, d, i+1, i+1, ip)
	}
	copyIs := func(i int, state string) {
		g.routes.Track(Container{ID: cid(20 + i), Service: g.svc, Deploy: d, State: state, IP: ips[i]})
	}
	for i := range ips {
		copyIs(i, StateRunning)
	}
	addForward(t, g, g.svc, "tcp", 5000, 9000)
	target := func(step, want string) {
		t.Helper()
		if err := g.routes.ApplyRoutes(t.Context(), func() error { return nil }); err != nil {
			t.Fatal(step, err)
		}
		if got := fw.targets(5000); got[len(got)-1] != want {
			t.Fatal(step, ":", got)
		}
	}
	target("opened", "10.250.0.2:9000")
	copyIs(1, "restarting")
	target("another copy rests", "10.250.0.2:9000")
	copyIs(0, "restarting")
	target("its copy rests", "10.250.0.4:9000")
	copyIs(0, StateRunning)
	copyIs(1, StateRunning)
	target("the first copies are back", "10.250.0.4:9000")

	// The port is off a copy before it may be removed.
	g.routes.Track(Container{ID: cid(22), Service: g.svc, Deploy: d, State: "exited", IP: ips[2]})
	if err := g.routes.portsConfirm(t.Context(), g.svc); err != nil {
		t.Fatal(err)
	}
	target("its copy is gone", "10.250.0.2:9000")
	g.live(g.svc, 2, "10.250.0.9")
	if err := g.routes.portsConfirm(t.Context(), g.svc); err != nil {
		t.Fatal(err)
	}
	if got := fw.targets(5000); got[len(got)-1] != "10.250.0.9:9000" {
		t.Fatal("confirmed while the port still names a copy of the old deploy:", got)
	}
}
