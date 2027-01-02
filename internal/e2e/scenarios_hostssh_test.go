package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// SSH protection (plan 0060) on a real systemd and a real sshd. A person locked out of their
// server is the worst case, so every path ends with the same question: does SSH answer, and
// does the sign-in that should work, work?
//
// TestE2EHostSSH runs with SSH started as a service and by its socket; the workflow runs it.
//
// The restarts are three tests with a restart of the machine between them, which a runner of
// the workflow cannot do: they are run by hand in a system container that keeps /var/lib and
// its root file system over `docker restart`, each with the environment of a scenario plus
// SERVERDOCK_E2E_SSH_MODE=service or socket, in this order:
//
//	e2e.test -test.run '^TestHostSSHBootWaiting$'   # leaves a change waiting
//	docker restart
//	e2e.test -test.run '^TestHostSSHBootAfter$'     # the old settings are back; keeps a change
//	docker restart
//	e2e.test -test.run '^TestHostSSHBootKept$'      # the kept change stayed

const (
	sshOurFile  = "/etc/ssh/sshd_config.d/00-serverdock.conf"
	sshOldFile  = sshOurFile + ".old"
	sshOwnFile  = "/etc/ssh/sshd_config.d/50-sd-e2e.conf"
	sshStateDir = "/var/lib/serverdock-host/ssh"
	sshPending  = sshStateDir + "/pending"
	sshOff      = etcDir + "/ssh.off"
	sshWork     = "/root/sd-e2e-ssh"
	sshPassword = "sd-e2e-long-password-1"
	sshSession  = "e2e-session"
	sshTimer    = "serverdock-ssh-timer"
	sshUnits    = "serverdock-ssh-restore.service serverdock-ssh-undo.service serverdock-ssh-open.service"
)

type sshProtection struct {
	Password    string `json:"password"`
	Root        string `json:"root"`
	OwnPassword string `json:"own_password"`
	Seen        string `json:"seen"`
	State       string `json:"state"`
	Notice      string `json:"notice"`
	Change      *struct {
		ID          string `json:"id"`
		SecondsLeft int    `json:"seconds_left"`
	} `json:"change"`
}

type sshRig struct {
	h    *host
	n    int
	mode string // "service" or "socket"
}

func (r *sshRig) sh(script, what string) result {
	r.h.t.Helper()
	return r.h.must(r.h.rootSh(script), what)
}

// ask sends one request to root's socket as the service's account, as the panel does.
func (r *sshRig) ask(job string, values map[string]string) (helperAnswer, string) {
	r.h.t.Helper()
	r.n++
	id := jobID(r.n)
	req := map[string]any{"id": id, "job": job}
	if values != nil {
		req["values"] = values
	}
	b, err := json.Marshal(req)
	if err != nil {
		r.h.t.Fatal(err)
	}
	a, out := r.h.send("serverdock", jobSocket, string(b), false)
	if a.State == "" {
		r.h.t.Fatalf("%s: no answer: %s", job, out)
	}
	return a, id
}

func (r *sshRig) protection() sshProtection {
	r.h.t.Helper()
	a, _ := r.ask("sshkeys.list", nil)
	var d struct {
		Protection sshProtection `json:"protection"`
	}
	if a.State != "succeeded" || json.Unmarshal(a.Data, &d) != nil {
		r.h.t.Fatalf("sshkeys.list: %+v %s", a, a.Data)
	}
	return d.Protection
}

// set applies the choice and returns the change's id and the reason ("" when it worked).
func (r *sshRig) set(password, root string) (string, string) {
	r.h.t.Helper()
	seen := r.protection().Seen
	a, id := r.ask("ssh.set", map[string]string{"password": password, "root": root, "seen": seen, "session": sshSession})
	if a.State == "succeeded" {
		return id, ""
	}
	return id, a.Reason
}

func (r *sshRig) keep(id string) string {
	r.h.t.Helper()
	a, _ := r.ask("ssh.keep", map[string]string{"id": id, "session": sshSession, "proof": "tick"})
	if a.State == "succeeded" {
		return ""
	}
	return a.Reason
}

func (r *sshRig) back(id string) string {
	r.h.t.Helper()
	a, _ := r.ask("ssh.back", map[string]string{"id": id})
	if a.State == "succeeded" {
		return ""
	}
	return a.Reason
}

func (r *sshRig) want(what, got, want string) {
	r.h.t.Helper()
	if got != want {
		r.h.t.Errorf("%s: %q, want %q\n%s", what, got, want,
			r.h.rootSh("journalctl --no-pager -n 40 -u 'serverdock-host-job@*' -u 'serverdock-ssh*' -u ssh.service -u ssh.socket").All())
	}
}

const sshOpts = " -o IdentitiesOnly=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 sdops@127.0.0.1 "

func (r *sshRig) keyWorks() bool {
	res := r.h.rootSh("ssh -i " + sshWork + "/key -o BatchMode=yes" + sshOpts + "id -un")
	return res.Code == 0 && strings.Contains(res.Out, "sdops")
}

// types signs in by typing the password, with the method "password" or "keyboard-interactive".
func (r *sshRig) types(method string) bool {
	res := r.h.rootSh("SSH_ASKPASS=" + sshWork + "/askpass SSH_ASKPASS_REQUIRE=force setsid -w ssh -o PubkeyAuthentication=no" +
		" -o NumberOfPasswordPrompts=1 -o PreferredAuthentications=" + method + sshOpts + "id -un </dev/null")
	return res.Code == 0 && strings.Contains(res.Out, "sdops")
}

// answers: an SSH banner comes from the port.
func (r *sshRig) answers() bool {
	return r.h.rootSh(`timeout 10 bash -c 'exec 3<>/dev/tcp/127.0.0.1/22 && head -c 4 <&3' | grep -q SSH-`).Code == 0
}

// rootKey and rootTypes are the same sign-ins as root.
func (r *sshRig) rootKey() bool {
	return r.h.rootSh("ssh -i "+sshWork+"/key -o BatchMode=yes"+strings.Replace(sshOpts, "sdops@", "root@", 1)+"id -un").Code == 0
}

func (r *sshRig) rootTypes() bool {
	return r.h.rootSh("SSH_ASKPASS="+sshWork+"/askpass SSH_ASKPASS_REQUIRE=force setsid -w ssh -o PubkeyAuthentication=no"+
		" -o NumberOfPasswordPrompts=1"+strings.Replace(sshOpts, "sdops@", "root@", 1)+"id -un </dev/null").Code == 0
}

// fill fills the disks under dirs; small puts each folder on a disk of its own first.
func (r *sshRig) small(dirs ...string) func() {
	r.h.t.Helper()
	for _, d := range dirs {
		r.sh("mkdir -p "+d+" && rm -rf /tmp/sd-keep && cp -a "+d+" /tmp/sd-keep && mount -t tmpfs -o size=256k,mode=0755 tmpfs "+d+
			" && cp -a /tmp/sd-keep/. "+d+"/ && chown --reference=/tmp/sd-keep "+d+" && chmod --reference=/tmp/sd-keep "+d, "a small disk at "+d)
	}
	return func() {
		for _, d := range dirs {
			r.h.rootSh("rm -f " + d + "/sd-fill; rm -rf /tmp/sd-keep; cp -a " + d + " /tmp/sd-keep; umount " + d + "; rm -rf " + d + "/*; cp -a /tmp/sd-keep/. " + d + "/")
		}
	}
}

func (r *sshRig) fill(dirs ...string) {
	r.h.t.Helper()
	for _, d := range dirs {
		r.h.rootSh("dd if=/dev/zero of=" + d + "/sd-fill bs=1k 2>/dev/null")
		if r.h.rootSh("echo more >> "+d+"/sd-full-probe && sync "+d+"/sd-full-probe && [ -s "+d+"/sd-full-probe ]").Code == 0 {
			r.h.t.Error("the disk at " + d + " is not full")
		}
		r.h.rootSh("rm -f " + d + "/sd-full-probe; dd if=/dev/zero bs=1k 2>/dev/null >> " + d + "/sd-fill")
	}
}

// open: SSH answers, the key works and the password works both ways.
func (r *sshRig) open(what string) {
	r.h.t.Helper()
	r.settled()
	if !r.answers() || !r.keyWorks() || !r.types("password") || !r.types("keyboard-interactive") {
		r.h.t.Errorf("%s: SSH is not as before: answers %v, key %v, password %v, interactive %v\n%s", what, r.answers(), r.keyWorks(),
			r.types("password"), r.types("keyboard-interactive"), r.h.rootSh("cat "+sshOurFile+" 2>&1; ls /etc/ssh/sshd_config.d; systemctl is-active ssh.service ssh.socket").All())
	}
}

// closed: SSH answers, the key works and no password does.
func (r *sshRig) closed(what string) {
	r.h.t.Helper()
	r.settled()
	answers, key, pw, kbd := r.answers(), r.keyWorks(), r.types("password"), r.types("keyboard-interactive")
	if !answers || !key || pw || kbd {
		r.h.t.Errorf("%s: answers %v, key %v, password %v, interactive %v", what, answers, key, pw, kbd)
	}
}

func (r *sshRig) pending() bool { return r.h.exists(sshPending) || r.h.exists(sshOldFile) }

// expire runs what the timer runs, as the timer would at the end of the wait.
func (r *sshRig) expire() {
	r.h.t.Helper()
	// The timer's service returns at once: wait until the way back and its load are done.
	r.h.rootSh("systemctl start " + sshTimer + ".service && sleep 1 && for i in $(seq 300); do " +
		"systemctl list-jobs --no-legend | grep -q serverdock-ssh || break; sleep 0.1; done; sleep 1")
}

// settled gives SSH the moment a reload takes: sshd closes its port and opens it again.
func (r *sshRig) settled() {
	for i := 0; i < 20 && !r.answers(); i++ {
		time.Sleep(250 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
}

// startAs starts SSH as a service or by its socket.
func (r *sshRig) startAs(mode string) {
	r.h.t.Helper()
	r.mode = mode
	// Stop both and every listener first: Debian 13 can lose track of the listener when the
	// socket is disabled and the service restarted at once. The pattern does not match itself.
	r.h.rootSh("systemctl stop ssh.socket ssh.service 2>/dev/null; pkill -f 'sshd -[D]' 2>/dev/null; sleep 1")
	script := "systemctl disable --now ssh.socket 2>/dev/null; systemctl reset-failed ssh.service 2>/dev/null; systemctl enable ssh.service && systemctl restart ssh.service"
	if mode == "socket" {
		script = "systemctl disable --now ssh.service 2>/dev/null; systemctl stop ssh.service; systemctl daemon-reload; systemctl enable ssh.socket && systemctl restart ssh.socket"
	}
	r.sh(script, "starting SSH by "+mode)
	if !r.answers() {
		r.h.t.Fatalf("SSH does not answer when started by %s:\n%s", mode, r.h.rootSh("journalctl --no-pager -n 30 -u ssh.service -u ssh.socket").All())
	}
}

// prepare makes the accounts, the key and a server that lets passwords in, as a cloud image does.
func (r *sshRig) prepare() {
	r.h.t.Helper()
	r.sh("command -v sshd ssh ssh-keygen setsid", "openssh-server and openssh-client are needed")
	r.sh("id sdops >/dev/null 2>&1 || useradd -m -s /bin/bash sdops; echo 'sdops:"+sshPassword+"' | chpasswd; "+
		"echo 'sdops ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/sd-e2e-ssh && chmod 0440 /etc/sudoers.d/sd-e2e-ssh", "the account")
	r.sh("rm -rf "+sshWork+" && mkdir -m 700 "+sshWork+" && ssh-keygen -q -t ed25519 -N '' -f "+sshWork+"/key && "+
		"printf '#!/bin/sh\\necho "+sshPassword+"\\n' > "+sshWork+"/askpass && chmod 700 "+sshWork+"/askpass && "+
		"install -d -o sdops -g sdops -m 700 /home/sdops/.ssh && install -o sdops -g sdops -m 600 "+sshWork+"/key.pub /home/sdops/.ssh/authorized_keys", "the key")
	r.sh("echo 'root:"+sshPassword+"' | chpasswd", "a password of root")
	// No other key on this machine counts.
	r.sh("for f in /root/.ssh/authorized_keys /home/runner/.ssh/authorized_keys; do rm -f $f; done", "other keys")
	r.ownSettings()
}

func (r *sshRig) ownSettings() {
	r.h.t.Helper()
	// OpenSSH 9.8 and later shuts an address out after failed sign-ins; this scenario fails many.
	r.sh("mkdir -p /run/sshd; printf 'PasswordAuthentication yes\\nKbdInteractiveAuthentication yes\\nPermitRootLogin yes\\nMaxStartups 100\\n' > "+sshOwnFile+
		"; if sshd -T | grep -qi '^persourcepenalties'; then echo 'PerSourcePenalties no' >> "+sshOwnFile+"; fi; rm -f "+sshOurFile, "the server's own settings")
}

func TestE2EHostSSH(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()
	r := &sshRig{h: h, n: 600}
	r.prepare()
	t.Cleanup(func() {
		h.rootSh("rm -rf /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf " + sshOwnFile + " " + sshOurFile + " " + sshOldFile +
			" /etc/sudoers.d/sd-e2e-ssh; systemctl daemon-reload; systemctl disable --now ssh.socket 2>/dev/null; systemctl restart ssh")
	})

	for _, mode := range []string{"service", "socket"} {
		h.sub(mode+"-change-go-back-and-keep", func() {
			r.startAs(mode)
			r.open("before")
			// A session that is open lives through the change and through going back.
			r.sh("rm -f "+sshWork+"/session; nohup ssh -i "+sshWork+"/key -o BatchMode=yes"+sshOpts+"'sleep 25; echo alive' > "+sshWork+"/session 2>&1 &", "a session")
			time.Sleep(2 * time.Second)

			id, reason := r.set("off", "keys")
			r.want("turning passwords off", reason, "")
			r.closed("while it waits")
			h.expectText(h.rootSh("stat -c '%U %a' "+sshOurFile+"; cat "+sshOurFile), "our file",
				"root 644", "PasswordAuthentication no\n", "KbdInteractiveAuthentication no\n", "PermitRootLogin prohibit-password\n")
			p := r.protection()
			if p.State != "waiting" || p.Change == nil || p.Change.ID != id || p.Change.SecondsLeft < 100 || p.Change.SecondsLeft > 180 {
				h.t.Errorf("while waiting: %+v %+v", p, p.Change)
			}
			_, reason = r.set("own", "own")
			r.want("a second change", reason, "change_waiting")
			a, _ := r.ask("sshkeys.remove", map[string]string{"account": "sdops", "fingerprint": "SHA256:" + strings.Repeat("a", 43)})
			r.want("a key change while waiting", a.Reason, "change_waiting")
			if res := h.sd("uninstall", "--yes"); res.Code == 0 {
				h.t.Error("uninstall ran while a change waited")
			}

			r.want("go back", r.back(id), "")
			r.open("after go back")
			if r.pending() {
				h.t.Error("something is left waiting")
			}
			r.want("keep after go back", r.keep(id), "ssh_gone")
			h.waitFor("the open session ends well", time.Minute, 2*time.Second, func() bool {
				return strings.Contains(h.rootSh("cat "+sshWork+"/session").Out, "alive")
			})

			id, reason = r.set("off", "keys")
			r.want("turning passwords off again", reason, "")
			r.want("keep", r.keep(id), "")
			r.want("keep twice", r.keep(id), "")
			if r.pending() {
				h.t.Error("something is left waiting after Keep")
			}
			// A timer that fires late changes nothing.
			r.expire()
			r.closed("after Keep and a late timer")
			if p := r.protection(); p.State != "ready" || p.Password != "off" || p.Root != "keys" {
				h.t.Errorf("after keep: %+v", p)
			}
			// Removing a limit does not wait.
			_, reason = r.set("own", "own")
			r.want("back to the server's own", reason, "")
			if r.pending() {
				h.t.Error("removing a limit waits")
			}
			r.open("with the server's own settings")
		})

		h.sub(mode+"-the-timer-goes-back", func() {
			id, reason := r.set("off", "off")
			r.want("password and root off", reason, "")
			r.closed("while it waits")
			r.sh("install -d -m 700 /root/.ssh && install -m 600 "+sshWork+"/key.pub /root/.ssh/authorized_keys", "a key of root")
			if r.rootKey() || r.rootTypes() {
				h.t.Error("root signs in though its sign-in is off")
			}
			start := time.Now()
			h.waitFor("the timer", 4*time.Minute, 3*time.Second, func() bool { return !r.pending() })
			if d := time.Since(start); d < 150*time.Second || d > 200*time.Second {
				h.t.Errorf("it went back after %s", d)
			}
			time.Sleep(3 * time.Second)
			r.open("after the timer")
			if !r.rootKey() || !r.rootTypes() {
				h.t.Error("root does not sign in as before")
			}
			r.want("keep after the timer", r.keep(id), "ssh_gone")
			// "Keys only": the key of root works, its password does not.
			id, reason = r.set("own", "keys")
			r.want("root with a key only", reason, "")
			if !r.rootKey() || r.rootTypes() {
				h.t.Errorf("root: key %v, password %v", r.rootKey(), r.rootTypes())
			}
			r.want("go back", r.back(id), "")
			r.sh("rm /root/.ssh/authorized_keys", "as before")
		})

		h.sub(mode+"-keep-in-the-last-second", func() {
			for i, stall := range []string{"0", "0", "0.05", "0.2", "3"} {
				id, reason := r.set("off", "own")
				r.want("passwords off", reason, "")
				before := ""
				switch {
				case stall == "3":
					// Somebody holds the lock: the timer and Keep queue behind it.
					before = "(flock /run/serverdock-ssh.lock sleep 3 &) ; sleep 0.3; "
				case i == 1:
					before = ""
				}
				h.rootSh(before + "systemctl start --no-block " + sshTimer + ".service; sleep " + stall)
				kept := r.keep(id)
				h.waitFor("nothing waits", time.Minute, time.Second, func() bool { return !r.pending() })
				time.Sleep(3 * time.Second)
				h.logf("keep in the last second (%s): %q", stall, kept)
				switch kept {
				case "":
					r.closed("Keep won")
					_, reason = r.set("own", "own")
					r.want("back", reason, "")
				case "ssh_gone":
					r.open("the timer won")
				default:
					h.t.Errorf("keep: %q", kept)
				}
				r.open("after the round")
			}
		})

		h.sub(mode+"-a-full-disk", func() {
			dirs := []string{"/etc/ssh/sshd_config.d", sshStateDir}
			defer r.small(dirs...)()
			seen := r.protection().Seen
			r.fill(dirs...)
			a, _ := r.ask("ssh.set", map[string]string{"password": "off", "root": "own", "seen": seen, "session": sshSession})
			if a.State == "succeeded" || r.pending() {
				h.t.Errorf("a change on a full disk: %+v, waiting %v", a, r.pending())
			}
			r.open("nothing was changed on a full disk")
			h.rootSh("rm -f " + strings.Join(dirs, "/sd-fill ") + "/sd-fill")
			_, reason := r.set("off", "own")
			r.want("passwords off", reason, "")
			r.fill(dirs...)
			r.expire()
			r.open("going back on a full disk")
			if r.pending() {
				h.t.Error("something is left waiting")
			}
			h.rootSh("rm -f " + strings.Join(dirs, "/sd-fill ") + "/sd-fill")
			id, reason := r.set("off", "own")
			r.want("passwords off again", reason, "")
			r.fill(dirs...)
			r.want("keep on a full disk", r.keep(id), "")
			r.expire()
			r.closed("kept on a full disk")
			h.rootSh("rm -f " + strings.Join(dirs, "/sd-fill ") + "/sd-fill")
			_, reason = r.set("own", "own")
			r.want("back to the server's own", reason, "")
		})

		h.sub(mode+"-another-file-breaks-during-the-wait", func() {
			_, reason := r.set("off", "own")
			r.want("passwords off", reason, "")
			r.sh("echo 'NotAnOption yes' > /etc/ssh/sshd_config.d/99-sd-e2e-broken.conf", "breaking it")
			r.expire()
			if strings.Contains(h.rootSh("cat "+sshOurFile).Out, "PasswordAuthentication") {
				h.t.Error("the old file is not back")
			}
			if mode == "service" {
				// The running sshd answers, with the new settings: the page says that it did not load the old ones.
				if !r.answers() || !r.keyWorks() {
					h.t.Error("SSH stopped answering")
				}
			}
			r.sh("rm /etc/ssh/sshd_config.d/99-sd-e2e-broken.conf", "repairing it")
			// With a daemon for every connection (Accept=yes, Ubuntu 22.04) nothing is loaded, so
			// nothing fails to: the next connection reads the repaired files.
			perConnection := mode == "socket" && h.rootSh("systemctl show -p Accept --value ssh.socket").Out == "yes\n"
			if p := r.protection(); (p.Notice == "") != perConnection {
				h.t.Errorf("the notice: %+v", p)
			}
			// What the person is told to run.
			r.sh("systemctl reset-failed ssh.service ssh.socket; systemctl restart ssh.service", "loading it by hand")
			_, reason = r.set("own", "own")
			r.want("the next change", reason, "")
			if p := r.protection(); p.Notice != "" {
				h.t.Errorf("the notice stays: %+v", p)
			}
			r.open("after the repair")
		})

		// SIGKILL of the real helper: in the reload, and just after SSH read the new file.
		h.sub(mode+"-the-helper-is-killed", func() {
			for _, at := range []string{"in the load", "after the load"} {
				if at == "in the load" {
					r.sh("mkdir -p /etc/systemd/system/ssh.service.d && printf '[Service]\\nExecReload=\\nExecReload=/bin/sleep 20\\nExecStartPre=/bin/sleep 8\\n' > /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf && systemctl daemon-reload", "a slow load")
				}
				// Waits for the new file and, for "after", for sshd to listen again, then kills.
				wait := "until grep -q '^PasswordAuthentication' " + sshOurFile + " 2>/dev/null; do sleep 0.05; done; sleep 2"
				if at == "after the load" {
					wait = "since=$(date +%s); until journalctl -q -u ssh.service --since=@$since | grep -q 'Server listening'; do sleep 0.05; done; sleep 0.3"
				}
				r.sh("rm -f "+sshWork+"/killed; nohup sh -c \""+strings.ReplaceAll(wait, "$", "\\$")+"; systemctl kill -s KILL 'serverdock-host-job@*.service' 2>"+sshWork+"/kill.err; touch "+sshWork+"/killed\" >/dev/null 2>&1 &", "a killer")
				seen := r.protection().Seen
				r.n++
				b, err := json.Marshal(map[string]any{"id": jobID(r.n), "job": "ssh.set", "values": map[string]string{"password": "off", "root": "own", "seen": seen, "session": sshSession}})
				if err != nil {
					h.t.Fatal(err)
				}
				a, _ := h.send("serverdock", jobSocket, string(b), false)
				r.h.rootSh("rm -rf /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf; systemctl daemon-reload")
				// The helper's end is seen here before systemctl has had its answer. What systemctl says
				// does not count: inside a container it kills the helper and still reports an error for
				// "auxiliary processes". A helper that ended without an answer, after the kill, does.
				for i := 0; i < 20 && !h.exists(sshWork+"/killed"); i++ {
					time.Sleep(500 * time.Millisecond)
				}
				if a.State != "" || !h.exists(sshWork+"/killed") || !r.pending() {
					h.t.Fatalf("%s: the helper was not killed: %+v, waiting %v, systemctl: %s", at, a, r.pending(), h.rootSh("cat "+sshWork+"/kill.err").Out)
				}
				r.want(at+": keep", r.keep(jobID(r.n)), "ssh_gone")
				h.waitFor("the timer", 4*time.Minute, 3*time.Second, func() bool { return !r.pending() })
				time.Sleep(3 * time.Second)
				r.open(at + ": after the timer")
			}
		})
	}

	h.sub("refused-before-anything-changes", func() {
		r.startAs("service")
		keys := "/home/sdops/.ssh/authorized_keys"
		// A machine of a cloud has an account of its own with a key, and with it there is a way in: put those away.
		others := "getent passwd | cut -d: -f6 | sort -u | grep -v '^/home/sdops$' | while read -r d; do for f in authorized_keys authorized_keys2; do "
		r.sh(others+"[ ! -f \"$d/.ssh/$f\" ] || mv \"$d/.ssh/$f\" \"$d/.ssh/$f.sd-e2e\"; done; done", "the keys of the other accounts away")
		defer h.rootSh(others + "[ ! -f \"$d/.ssh/$f.sd-e2e\" ] || mv \"$d/.ssh/$f.sd-e2e\" \"$d/.ssh/$f\"; done; done")
		refused := func(what, password, root, want string) {
			h.t.Helper()
			_, reason := r.set(password, root)
			r.want(what, reason, want)
			// After a go back the file is there with no setting in it.
			if h.rootSh("grep -cE '^(PasswordAuthentication|PermitRootLogin)' "+sshOurFile+" 2>/dev/null; ls "+sshOldFile+" 2>/dev/null").Out != "0\n" &&
				h.exists(sshOurFile) || r.pending() {
				h.t.Errorf("%s: something was changed", what)
			}
			r.open(what)
		}
		r.sh("mv "+keys+" "+keys+".away", "no key")
		_, reason := r.set("off", "own")
		r.want("no key", reason, "ssh_no_key")
		r.sh("mv "+keys+".away "+keys, "the key again")
		// Only root has a key: root cannot be turned off.
		r.sh("mv "+keys+" "+keys+".away && install -d -m 700 /root/.ssh && install -m 600 "+sshWork+"/key.pub /root/.ssh/authorized_keys", "only root")
		_, reason = r.set("own", "off")
		r.want("root only", reason, "ssh_root_only")
		// An account with a key and the group sudo, but no password: sudo never works for it.
		r.sh("id sdnopw >/dev/null 2>&1 || useradd -m -s /bin/bash sdnopw; usermod -aG sudo sdnopw; install -d -o sdnopw -g sdnopw -m 700 /home/sdnopw/.ssh && "+
			"install -o sdnopw -g sdnopw -m 600 "+sshWork+"/key.pub /home/sdnopw/.ssh/authorized_keys", "an account without a password")
		_, reason = r.set("own", "off")
		r.want("sudo without a password", reason, "ssh_root_only")
		r.sh("userdel -r sdnopw 2>/dev/null; rm /root/.ssh/authorized_keys; mv "+keys+".away "+keys, "as before")

		r.sh("cp "+sshOwnFile+" "+sshWork+"/own && echo 'AuthenticationMethods publickey,keyboard-interactive' >> "+sshOwnFile+" && systemctl reload ssh && sleep 1", "a key and a code")
		_, reason = r.set("off", "own")
		r.want("a key and a code", reason, "ssh_methods")
		r.sh("cp "+sshWork+"/own "+sshOwnFile+" && systemctl reload ssh && sleep 1", "as before")

		// Changed and not loaded: the reload would move SSH.
		r.sh("echo 'Port 2222' >> "+sshOwnFile, "a port change that was not loaded")
		_, reason = r.set("off", "own")
		r.want("unloaded", reason, "ssh_unloaded")
		_, reason = r.set("own", "own")
		r.want("unloaded, removing", reason, "ssh_unloaded")
		r.sh("cp "+sshWork+"/own "+sshOwnFile, "as before")

		// A value above the Include wins over ours: seen before any reload.
		r.sh("cp /etc/ssh/sshd_config "+sshWork+"/main && sed -i '1i PasswordAuthentication yes' /etc/ssh/sshd_config && systemctl reload ssh && sleep 1", "above the include")
		refused("a value above the Include", "off", "own", "ssh_no_include")
		r.sh("cp "+sshWork+"/main /etc/ssh/sshd_config && systemctl reload ssh && sleep 1", "as before")

		r.sh("echo 'mine' > "+sshOurFile+".tmp && mv "+sshOurFile+".tmp "+sshOurFile+"; sed -i 's/^mine/# mine/' "+sshOurFile, "a file of somebody else")
		_, reason = r.set("off", "own")
		r.want("a foreign file", reason, "foreign_file")
		r.sh("rm "+sshOurFile, "as before")
		a, _ := r.ask("ssh.set", map[string]string{"password": "off", "root": "own", "seen": strings.Repeat("0", 32), "session": sshSession})
		r.want("a stale view", a.Reason, "ssh_changed")
		refused("a bad word", "off", "bogus", "bad_value")
	})

	h.sub("old-settings-never-come-back", func() {
		r.startAs("service")
		id, reason := r.set("off", "own")
		r.want("passwords off", reason, "")
		r.want("keep", r.keep(id), "")
		// Somebody locked out runs the way without ServerDock.
		r.sh("rm "+sshOurFile+" && systemctl try-reload-or-restart ssh", "by hand")
		r.open("removed by hand")
		id, reason = r.set("own", "off")
		r.want("root off", reason, "")
		r.want("go back", r.back(id), "")
		r.open("an old password-off did not return")
	})

	h.sub("ssh-dies-at-the-reload", func() {
		r.startAs("service")
		r.sh("mkdir -p /etc/systemd/system/ssh.service.d && printf '[Service]\\nExecReload=\\nExecReload=/bin/kill -KILL $MAINPID\\nRestart=no\\n' > /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf && systemctl daemon-reload", "a reload that kills")
		_, reason := r.set("off", "own")
		r.want("the change", reason, "ssh_died")
		r.sh("rm /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf && systemctl daemon-reload", "as before")
		r.open("after SSH died")
		// The way back must not have waited for the job's own lock and then opened SSH instead.
		if h.rootSh("systemctl is-failed serverdock-ssh-restore.service").Out == "failed\n" {
			h.t.Error("the old settings could not be put back")
		}
		if r.pending() {
			h.t.Error("something is left waiting")
		}
	})

	// ssh.service is restarted in socket mode: a restart that fails is said, and not as
	// "the old settings were put back".
	h.sub("a-restart-that-fails", func() {
		r.startAs("socket")
		r.sh("systemctl start ssh.service", "the service too")
		if h.rootSh("systemctl is-active ssh.socket").Out != "active\n" {
			// Ubuntu 22.04: the two conflict, so no restart is part of a change in socket mode.
			h.logf("ssh.service stops ssh.socket here: there is no restart that could fail")
			r.startAs("service")
			return
		}
		r.sh("mkdir -p /etc/systemd/system/ssh.service.d && printf '[Service]\\nExecStartPre=/bin/false\\nRestart=no\\n' > /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf && systemctl daemon-reload", "a start that fails")
		_, reason := r.set("off", "own")
		h.logf("a restart that fails: %q", reason)
		if reason != "ssh_back_failed" && reason != "ssh_not_restored" {
			h.t.Errorf("the change: %q", reason)
		}
		if p := r.protection(); p.Notice == "" {
			h.t.Errorf("no notice: %+v", p)
		}
		r.sh("rm /etc/systemd/system/ssh.service.d/zz-sd-e2e.conf && systemctl daemon-reload && systemctl reset-failed ssh.service ssh.socket", "as before")
		r.startAs("socket")
		r.open("after the repair")
		if h.rootSh("grep -c '^PasswordAuthentication' "+sshOurFile+" 2>/dev/null").Out == "1\n" {
			h.t.Error("the old file is not back")
		}
	})

	h.sub("the-units", func() {
		h.must(h.rootSh("cd /etc/systemd/system && ls "+sshUnits+" && systemd-analyze verify "+sshUnits+" > /tmp/sd-verify 2>&1; r=$?; cat /tmp/sd-verify; [ $r = 0 ] && ! grep -qi 'ordering cycle' /tmp/sd-verify"), "the units verify")
	})

	for _, mode := range []string{"service", "socket"} {
		h.sub(mode+"-the-console", func() {
			r.startAs(mode)
			_, reason := r.set("off", "off")
			r.want("password and root off", reason, "")
			r.sh("systemctl stop serverdock", "ServerDock stopped")
			h.expectCode(h.sd("ssh", "reset"), 0, "ssh reset")
			r.sh("systemctl start serverdock", "ServerDock started")
			h.waitReady(2 * time.Minute)
			r.open("after reset")
			if r.pending() || h.exists(sshOurFile) || !h.exists(sshOff) {
				h.t.Error("reset left something, or no marker")
			}
			r.expire()
			r.open("a late timer after reset")
			_, reason = r.set("off", "own")
			r.want("after reset", reason, "ssh_console_off")
			h.expectCode(h.sd("ssh", "enable"), 0, "ssh enable")
			if h.exists(sshOurFile) || h.exists(sshOff) {
				h.t.Error("enable changed something, or the marker stays")
			}
			id, reason := r.set("off", "own")
			r.want("after enable", reason, "")
			r.want("keep", r.keep(id), "")
			r.closed("kept")

			// While the timer fires: the way back gets the lock, and nothing of it fails.
			_, reason = r.set("own", "own")
			r.want("back", reason, "")
			_, reason = r.set("off", "own")
			r.want("passwords off", reason, "")
			h.rootSh("systemctl start --no-block " + sshTimer + ".service")
			h.expectCode(h.sd("ssh", "reset"), 0, "ssh reset while the timer fires")
			r.open("after both")
			if h.rootSh("systemctl is-failed serverdock-ssh-restore.service").Out == "failed\n" {
				h.t.Error("the way back did not get the lock")
			}
			// An SSH that the owner turned off is not turned on.
			r.sh("systemctl disable --now ssh.socket ssh.service", "turned off")
			res := h.sd("ssh", "reset")
			if res.Code == 0 || r.answers() {
				h.t.Errorf("reset of an SSH that is off: %d, answers %v\n%s", res.Code, r.answers(), res.All())
			}
			h.expectCode(h.sd("ssh", "enable"), 0, "ssh enable")
			r.startAs(mode)
		})
	}

	// Changes right after one another, each a restart in socket mode: systemd's start limit
	// (five starts within ten seconds) would fail ssh.socket with the service and leave port
	// 22 closed. A slow machine does not make six changes and ways back in ten seconds, so the
	// limit counts over two minutes here: five starts reach it wherever this runs.
	for _, mode := range []string{"service", "socket"} {
		h.sub(mode+"-changes-in-a-row", func() {
			r.startAs(mode)
			r.sh("for u in ssh.service ssh.socket; do mkdir -p /etc/systemd/system/$u.d && printf '[Unit]\\nStartLimitIntervalSec=120\\nStartLimitBurst=5\\n' > /etc/systemd/system/$u.d/zz-sd-e2e-limit.conf; done; systemctl daemon-reload", "a longer count of starts")
			defer r.h.rootSh("rm -f /etc/systemd/system/ssh.service.d/zz-sd-e2e-limit.conf /etc/systemd/system/ssh.socket.d/zz-sd-e2e-limit.conf; systemctl daemon-reload")
			if out := h.rootSh("systemctl show -p StartLimitIntervalUSec --value ssh.service").Out; out != "2min\n" {
				h.t.Fatalf("the longer count is not in force: %q", out)
			}
			r.open("before") // in socket mode the first connection starts the service
			check := func(what string, closed bool) {
				h.t.Helper()
				for i := 0; i < 50 && !r.answers(); i++ {
					time.Sleep(100 * time.Millisecond)
				}
				switch {
				case !r.answers():
					h.t.Fatalf("%s: SSH does not answer\n%s", what, h.rootSh("journalctl --no-pager -n 30 -u ssh.service -u ssh.socket").All())
				case closed && (!r.keyWorks() || r.types("password")):
					h.t.Errorf("%s: the key does not sign in, or a password does", what)
				case !closed && !r.types("password"):
					h.t.Errorf("%s: the password does not sign in", what)
				}
			}
			start := time.Now()
			var six time.Duration
			for i := range 4 {
				id, reason := r.set("off", "own")
				r.want(fmt.Sprintf("change %d", i), reason, "")
				check(fmt.Sprintf("after change %d", i), true)
				r.want(fmt.Sprintf("back %d", i), r.back(id), "")
				check(fmt.Sprintf("after back %d", i), false)
				if i == 2 {
					six = time.Since(start)
				}
			}
			h.logf("six changes and ways back took %s, eight %s", six, time.Since(start))
			if six > 2*time.Minute {
				h.t.Errorf("six changes and ways back took %s: too far apart to reach the start limit, so this run says nothing about it", six)
			}
			r.open("after changes in a row")
		})
	}

	h.sub("uninstall", func() {
		r.startAs("socket")
		_, reason := r.set("off", "own")
		r.want("passwords off", reason, "")
		h.rootSh("systemctl start " + sshTimer + ".service && sleep 3")
		id, reason := r.set("off", "own")
		r.want("passwords off", reason, "")
		r.want("keep", r.keep(id), "")
		h.expectText(h.sd("uninstall", "--yes"), "uninstall", "Password sign-in follows the server's own setting again")
		r.open("after uninstall")
		if h.exists(sshOurFile) || h.exists(sshOldFile) || h.exists("/etc/systemd/system/serverdock-ssh-restore.service") {
			h.t.Error("uninstall leaves files")
		}
	})
}

// bootHost is a host for the scenarios around a restart: what the one before left stays.
func bootHost(t *testing.T) *sshRig {
	t.Helper()
	if os.Getenv(gateEnv) != "1" || os.Getenv("SERVERDOCK_E2E_SSH_MODE") == "" {
		t.Skip("run around a restart of a throw-away machine, with SERVERDOCK_E2E_SSH_MODE=service or socket")
	}
	h := &host{t: t, root: t, secrets: map[string]string{}, logDir: os.Getenv("SERVERDOCK_E2E_LOGS"), transcript: bytes.Buffer{}}
	t.Cleanup(h.writeTranscript)
	return &sshRig{h: h, n: 900, mode: os.Getenv("SERVERDOCK_E2E_SSH_MODE")}
}

func TestHostSSHBootWaiting(t *testing.T) {
	if os.Getenv(gateEnv) != "1" || os.Getenv("SERVERDOCK_E2E_SSH_MODE") == "" {
		t.Skip("run around a restart of a throw-away machine")
	}
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()
	r := &sshRig{h: h, n: 700}
	r.prepare()
	r.startAs(os.Getenv("SERVERDOCK_E2E_SSH_MODE"))
	_, reason := r.set("off", "off")
	r.want("password and root off", reason, "")
	r.closed("while it waits")
	r.sh("sync", "writing to disk")
}

// booted waits for the machine to be up and checks that its boot had no ordering cycle.
func (r *sshRig) booted() {
	r.h.t.Helper()
	r.h.rootSh("systemctl is-system-running --wait")
	if res := r.h.rootSh("journalctl -b --no-pager _PID=1 | grep -i 'ordering cycle'"); res.Out != "" {
		r.h.t.Error("an ordering cycle at boot:\n", res.Out)
	}
}

func TestHostSSHBootAfter(t *testing.T) {
	r := bootHost(t)
	r.booted()
	r.h.useSocketClient()
	r.open("after a restart during the wait")
	if r.pending() {
		r.h.t.Error("something is left waiting after the restart")
	}
	id, reason := r.set("off", "own")
	r.want("passwords off", reason, "")
	r.want("keep", r.keep(id), "")
	r.sh("sync", "writing to disk")
}

func TestHostSSHBootKept(t *testing.T) {
	r := bootHost(t)
	r.booted()
	r.closed("a kept change after a restart without a waiting one")
}
