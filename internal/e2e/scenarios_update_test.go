package e2e

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// The update from the dashboard with the data directory on a small ext4 file system (an image file) that
// other writing fills the moment the update has swapped the program (plan 0054, the full-disk rules). The
// filler keeps taking every freed byte, as the user nobody: the disk is full, ext4's part for root is not
// used. Whatever the new version does, systemd (with the unit's real start limit) must not give the unit
// up, and once there is space again a version must serve the panel, through its proxy, with nobody doing
// anything.

// A version that fails its trial: the previous one must be the one that serves.
func TestE2EUpdateOnAFullDiskOfABadVersion(t *testing.T) {
	updateOnAFullDisk(t, relset.Sick, relset.Old)
}

// A good version: it, or the previous one, serves.
func TestE2EUpdateOnAFullDiskOfAGoodVersion(t *testing.T) { updateOnAFullDisk(t, relset.New, "") }

// A version that fails its trial, on a server that was restarted a few times just before: the previous one
// must still be started (the unit's start limit). And a program that only crashes is given up on.
func TestE2ERollbackAfterOtherStarts(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.Old)
	p, _ := h.firstAdmin()
	h.setServerEnv(appFlags + " --release-base-url " + h.srv.URL())
	h.must(h.sudo("systemctl", "reset-failed", "serverdock"), "reset-failed")
	for range 3 {
		h.restartAndWait()
	}
	if err := p.reauth(); err != nil {
		t.Fatal(err)
	}
	if err := p.action("system.update", map[string]any{"version": relset.Sick}, nil); err != nil {
		t.Fatalf("system.update: %v", err)
	}
	var out struct {
		Update struct {
			Current string `json:"current"`
			Last    struct {
				Outcome string `json:"outcome"`
			} `json:"last"`
		} `json:"update"`
	}
	back := h.waitFor("the previous version to serve again", 4*time.Minute, 2*time.Second, func() bool {
		return p.action("system.maintenance", nil, &out) == nil && out.Update.Current == relset.Old && out.Update.Last.Outcome == "rolled_back"
	})
	s := h.systemctlShow("ActiveState", "Result", "NRestarts")
	h.summary("after the rollback: %s result=%s restarts=%s serves=%q", s["ActiveState"], s["Result"], s["NRestarts"], out.Update.Current)
	if !back || s["ActiveState"] != "active" {
		t.Fatalf("the previous version does not serve: unit %s, result %s", s["ActiveState"], s["Result"])
	}

	// A program that exits at once, every time, is still given up on.
	h.must(h.rootSh(`set -e
mkdir -p /etc/systemd/system/serverdock.service.d
printf '[Service]\nExecStart=\nExecStart=/var/lib/serverdock/bin/serverdock no-such-command\n' > /etc/systemd/system/serverdock.service.d/crash.conf
systemctl daemon-reload
systemctl reset-failed serverdock
systemctl restart --no-block serverdock`), "making the program crash")
	t.Cleanup(func() {
		h.rootSh("rm -rf /etc/systemd/system/serverdock.service.d && systemctl daemon-reload && systemctl reset-failed serverdock")
	})
	ended := h.waitFor("systemd to give up", 3*time.Minute, 2*time.Second, func() bool {
		return h.systemctlShow("ActiveState")["ActiveState"] == "failed"
	})
	time.Sleep(15 * time.Second)
	s = h.systemctlShow("ActiveState", "Result", "NRestarts", "ExecMainStatus")
	h.summary("a crash loop: %s result=%s restarts=%s exit=%s", s["ActiveState"], s["Result"], s["NRestarts"], s["ExecMainStatus"])
	if n, _ := strconv.Atoi(s["NRestarts"]); !ended || s["ActiveState"] != "failed" || n < 5 || n > 10 {
		t.Fatalf("a crash loop did not end at the start limit: %v", s)
	}
}

const (
	fullDiskFor = 12 * time.Minute // longer than a start waits for space (10 minutes 10 seconds)
	fillerUnit  = "sd-e2e-filler"
	smallFS     = "/mnt/sd-e2e"
	filler      = smallFS + "/other/filler"
)

func updateOnAFullDisk(t *testing.T, to, want string) {
	h := newHost(t)
	h.fresh(relset.Old)
	p, _ := h.firstAdmin()
	h.setServerEnv(appFlags + " --release-base-url " + h.srv.URL())
	h.must(h.rootSh(fmt.Sprintf(`set -e
systemctl stop serverdock
truncate -s 600M /var/lib/sd-e2e.img
mkfs.ext4 -q -F /var/lib/sd-e2e.img
mkdir -p %[2]s
mount -o loop /var/lib/sd-e2e.img %[2]s
mkdir %[2]s/data %[2]s/other
chmod 0755 %[2]s
chmod 1777 %[2]s/other
cp -a %[1]s/. %[2]s/data/
chown --reference=%[1]s %[2]s/data
chmod --reference=%[1]s %[2]s/data
mount --bind %[2]s/data %[1]s`, dataDir, smallFS)), "moving the data directory to a small ext4 file system")
	t.Cleanup(func() {
		h.rootSh("systemctl stop " + fillerUnit + " serverdock; umount -l " + dataDir + "; umount -l " + smallFS + "; rm -f /var/lib/sd-e2e.img")
	})
	h.must(h.sudo("systemctl", "reset-failed", "serverdock"), "reset-failed")
	h.restartAndWait()
	if err := p.reauth(); err != nil {
		t.Fatal(err)
	}
	// update.json appears just before the swap, which is renames only and needs no space.
	h.must(h.sudo("systemd-run", "--unit="+fillerUnit, "sh", "-c",
		"while [ ! -e "+dataDir+"/update.json ]; do sleep 0.01; done; exec runuser -u nobody -- sh -c 'while :; do cat /dev/zero >> "+filler+" 2>/dev/null; sleep 0.1; done'"), "starting the filler")
	if err := p.action("system.update", map[string]any{"version": to}, nil); err != nil {
		t.Fatalf("system.update: %v", err)
	}
	if !h.waitFor("the update to have started", 3*time.Minute, time.Second, func() bool { return h.exists(filler) }) {
		t.Fatal("the update never wrote update.json")
	}

	served := func() string {
		var out struct {
			Update struct {
				Current string `json:"current"`
			} `json:"update"`
		}
		if err := p.action("system.maintenance", nil, &out); err != nil {
			return ""
		}
		return out.Update.Current
	}
	sample := func(when string) (state string) {
		s := h.systemctlShow("ActiveState", "SubState", "Result", "NRestarts", "ExecMainStatus", "StatusText")
		u := strings.TrimSpace(h.rootSh("cat " + dataDir + "/update.json 2>/dev/null | tr -d ' \\n'; echo; df --output=avail " + dataDir + " | tail -1; stat -c %s " + dataDir + "/update.reserve 2>/dev/null").Out)
		h.summary("%s: %s/%s result=%s restarts=%s exit=%s status=%q serves=%q %s", when, s["ActiveState"], s["SubState"], s["Result"], s["NRestarts"], s["ExecMainStatus"], s["StatusText"], served(), strings.ReplaceAll(u, "\n", " | "))
		return s["ActiveState"]
	}
	start := time.Now()
	for time.Since(start) < fullDiskFor {
		if sample(fmt.Sprintf("full disk +%ds", int(time.Since(start).Seconds()))) == "failed" {
			t.Errorf("systemd gave the unit up after %s of a full disk", time.Since(start).Round(time.Second))
			break
		}
		time.Sleep(10 * time.Second)
	}
	onFull := served()
	h.must(h.rootSh("systemctl stop "+fillerUnit+"; rm -f "+filler), "freeing the space")
	freed := time.Now()
	ok := h.waitFor("a version to serve the panel after the space is free", 4*time.Minute, 5*time.Second, func() bool {
		sample(fmt.Sprintf("freed +%ds", int(time.Since(freed).Seconds())))
		v := served()
		return v != "" && (want == "" || v == want)
	})
	h.summary("RESULT update to %s: served on the full disk: %q; after freeing: %q in %s", to, onFull, served(), time.Since(freed).Round(time.Second))
	if !ok {
		t.Fatalf("no version %s serves the panel with space free again, without a manual step", want)
	}
}
