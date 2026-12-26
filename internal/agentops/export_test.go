package agentops

import (
	"time"

	"net/netip"
	"path/filepath"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// PortsOnly is a rig for agentops_test, which can use the real forwarder: an app
// container of service 7 and a database port for it, its start checkable.
func PortsOnly(t *testing.T, fw Forwarder) (client *Client, db PortForward) {
	r, _ := portsRigOps(t, func(d *Deps) {
		d.Forwarder = fw
		d.addrs = func() ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr("203.0.113.9")}, nil }
	})
	for _, c := range r.fd.containers {
		c.CapDrop, c.Started = []string{"NET_RAW"}, startedAt
	}
	c := r.fd.containers[0]
	return r.cl, PortForward{Proto: "tcp", Service: 7, Target: c.IP + ":5432", Allow: []string{"192.0.2.0/24"},
		Mode: PortModePostgres, Names: []string{"db.example.com"}, Container: c.ID, StartedAt: startedAt}
}

// SetDiskFree replaces the free space image_in watches.
func SetDiskFree(d *Deps, f build.DiskFree) { d.DiskFree = f }

// BuiltNames is the built images the agent with this pulled file knows, with their ids.
func BuiltNames(pulledFile string) map[string]string {
	out := map[string]string{}
	b, _ := loadBuilt(filepath.Join(filepath.Dir(pulledFile), "built.json"))
	for _, e := range b.all() {
		out[e.Ref] = e.ID
	}
	return out
}

// MaxBuilt is the bound of that list.
const MaxBuilt = maxBuilt

// SetImageWait sets how long image_in waits for the image lock.
func SetImageWait(d *Deps, w time.Duration) { d.imageWait = w }

// SetBuildAlive sets how often build_run shows that it is at work.
func SetBuildAlive(d *Deps, every time.Duration) { d.buildAlive = every }

// SetBuildEnded runs f after build_run's last frame and before its answer.
func SetBuildEnded(d *Deps, f func()) { d.buildEnded = f }

// SetBuildIdle sets how long a build_run may go on after its image was delivered.
func SetBuildIdle(c *Client, d time.Duration) { c.buildIdle = d }
