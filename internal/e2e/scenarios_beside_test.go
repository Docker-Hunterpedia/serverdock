package e2e

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// Plan 0056 S2: ServerDock is installed and upgraded beside another panel, and nothing of
// that panel changes. The panel is a stand-in for Dokploy: a Swarm service `dokploy` and a
// container `dokploy-traefik` that publishes 80 and 443.
func TestE2EInstallBesideAnotherPanel(t *testing.T) {
	h := newHost(t)
	// A machine that cannot pull gets the image as a file beside the release set.
	if tarball := filepath.Join(h.set.Dir, "busybox.tar"); h.exists(tarball) {
		h.must(h.sudo("docker", "load", "-i", tarball), "loading the stand-in image")
	} else {
		h.must(h.sudo("docker", "pull", "busybox:1.37.0"), "pulling the stand-in image")
	}
	h.must(h.rootSh(`set -e
docker swarm init --advertise-addr 127.0.0.1 >/dev/null
docker service create --detach --no-resolve-image --name dokploy busybox:1.37.0 sleep 86400 >/dev/null
docker run -d --restart=always --name dokploy-traefik -p 80:80 -p 443:443 busybox:1.37.0 httpd -f -p 80 >/dev/null
mkdir -p /etc/dokploy/traefik
echo 'entryPoints: {}' > /etc/dokploy/traefik/traefik.yml
sleep 5`), "starting the stand-in for Dokploy")

	// What belongs to the other panel, without anything that moves by itself.
	other := func() string {
		return h.must(h.rootSh(`docker ps -a --no-trunc --filter name=dokploy --format '{{.ID}} {{.Names}} {{.State}} {{.Ports}}' | sort
docker service ls --format '{{.ID}} {{.Name}} {{.Replicas}} {{.Image}}'
docker service inspect dokploy --format '{{.Version.Index}} {{json .Spec}}'
docker network ls --no-trunc --format '{{.ID}} {{.Name}} {{.Driver}}' | grep -v -e ' sd-' -e ' serverdock-' | sort
docker volume ls --format '{{.Name}}' | grep -v '^sd-' | sort
docker info --format '{{.Swarm.LocalNodeState}} {{.Swarm.NodeID}}'
find /etc/dokploy -printf '%p %m %u %s %T@\n' | sort
cat /etc/docker/daemon.json 2>/dev/null || true`), "looking at the other panel").Out
	}
	before := other()
	unchanged := func(when string) {
		if after := other(); after != before {
			h.t.Errorf("%s the other panel changed.\nbefore:\n%s\nafter:\n%s", when, before, after)
		}
	}

	h.sub("without-beside-nothing-is-changed", func() {
		r := h.installSh(relset.Old, "--version", relset.Old, "--yes")
		if r.Code == 0 {
			h.t.Fatalf("installed without --beside:\n%s", r.All())
		}
		h.expectText(r, "the refusal", "--beside", "Nothing was changed")
		if h.exists(dataDir) || h.exists(unitFile) {
			h.t.Error("something of ServerDock was made")
		}
		unchanged("after the refusal")
	})

	h.sub("beside", func() {
		r := h.installSh(relset.Old, "--version", relset.Old, "--yes", "--beside")
		h.must(r, "install.sh --beside")
		h.expectText(r, "the printout", "is installed and running", "runs beside Dokploy", "ssh -L 8443:127.0.0.1:8443",
			"https://localhost:8443/setup", "Through the tunnel they do not.")
		h.expectNoText(r, "the printout", "allow port 443", "127.0.0.1:443")
		h.waitReady(2 * time.Minute)
		if got := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "cat", dataDir+"/front").Out); got != "guest" {
			h.t.Errorf("DATA/front is %q", got)
		}
		h.must(h.run(opts{Silent: true}, "curl", "-fsSk", "https://127.0.0.1:8443/healthz"), "the panel on :8443")
		ss := h.run(opts{Silent: true}, "sudo", "-n", "ss", "-H", "-ltnp").Out
		for _, l := range strings.Split(ss, "\n") {
			f := strings.Fields(l)
			if len(f) > 3 && strings.Contains(l, `"serverdock"`) && !strings.HasSuffix(f[3], ":8443") {
				h.t.Errorf("serverdock also listens on %s", f[3])
			}
		}
		rep, dr := h.doctor()
		for _, x := range rep.Results {
			if x.State == "refuse" {
				h.t.Errorf("doctor: %s: %s", x.ID, x.Detail)
			}
		}
		h.expectText(dr, "doctor", "Guest: Dokploy holds ports 80 and 443", "panel-port")
		unchanged("after the install")
	})

	h.sub("upgrade", func() {
		r := h.upgrade("--version", relset.New, "--yes")
		h.must(r, "upgrade of a guest")
		h.waitReady(2 * time.Minute)
		h.must(h.run(opts{Silent: true}, "curl", "-fsSk", "https://127.0.0.1:8443/healthz"), "the panel on :8443 after the upgrade")
		if got := strings.TrimSpace(h.run(opts{Silent: true}, "sudo", "-n", "cat", dataDir+"/front").Out); got != "guest" {
			h.t.Errorf("DATA/front is %q", got)
		}
		unchanged("after the upgrade")
	})
}
