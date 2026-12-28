package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/e2e/relset"
)

// SSH keys, the terminal and the backup folders from the dashboard (plan 0049 S4), on a real
// systemd and a real sshd. The requests go to root's socket as the service's account, as the
// panel sends them. It needs openssh-server and openssh-client.

const (
	accessDir     = "/root/sd-e2e-access"
	sshdDropIn    = "/etc/ssh/sshd_config.d/00-sd-e2e.conf"
	sshdExtra     = "/etc/ssh/sshd_config.d/00-sd-e2e-extra.conf"
	foldersDropIn = "/etc/systemd/system/serverdock.service.d/60-serverdock-folders.conf"
	e2eFolder     = "/srv/sd-e2e-backups"
	keyComment    = "sd-e2e-laptop-of-nobody"
)

func TestE2EHostAccess(t *testing.T) {
	h := newHost(t)
	h.fresh(relset.New)
	h.useSocketClient()

	n := 200
	ask := func(socket, job string, values map[string]string) helperAnswer {
		h.t.Helper()
		n++
		req := map[string]any{"id": jobID(n), "job": job}
		if values != nil {
			req["values"] = values
		}
		b, err := json.Marshal(req)
		if err != nil {
			h.t.Fatal(err)
		}
		a, out := h.send("serverdock", socket, string(b), false)
		if a.State == "" {
			h.t.Fatalf("%s: no answer: %s", job, out)
		}
		return a
	}
	job := func(name string, values map[string]string) string {
		h.t.Helper()
		if a := ask(jobSocket, name, values); a.State != "succeeded" {
			return a.Reason
		}
		return ""
	}
	want := func(what, got, want string) {
		h.t.Helper()
		if got != want {
			h.t.Errorf("%s: %q, want %q\n%s", what, got, want, h.rootSh("journalctl --no-pager -n 30 -u 'serverdock-host-job@*'").All())
		}
	}

	// No other key on this machine may count as a way in: they are put aside for the scenario.
	aside := `for d in $(cut -d: -f6 /etc/passwd | sort -u); do for f in authorized_keys authorized_keys2; do
  [ -f "$d/.ssh/$f" ] && mv "$d/.ssh/$f" "$d/.ssh/$f.sd-e2e"; done; done; true`
	back := `rm -f ` + sshdDropIn + ` ` + sshdExtra + ` /etc/sudoers.d/sd-e2e; for d in $(cut -d: -f6 /etc/passwd | sort -u); do
  for f in authorized_keys authorized_keys2; do [ -f "$d/.ssh/$f.sd-e2e" ] && mv -f "$d/.ssh/$f.sd-e2e" "$d/.ssh/$f"; done; done; systemctl restart ssh || systemctl restart sshd; true`
	t.Cleanup(func() { h.rootSh(back) })
	h.must(h.rootSh("command -v sshd ssh ssh-keygen"), "openssh-server and openssh-client are needed")
	for _, a := range []string{"sdops", "sdplain", "sdlink"} {
		h.must(h.rootSh("id "+a+" >/dev/null 2>&1 || useradd -m -s /bin/bash "+a), "making the account "+a)
	}
	h.must(h.rootSh("echo 'sdops ALL=(ALL) NOPASSWD: ALL' > /etc/sudoers.d/sd-e2e && chmod 0440 /etc/sudoers.d/sd-e2e"), "sudo for sdops")
	h.must(h.rootSh(aside), "putting other keys aside")
	h.must(h.rootSh(`printf 'PasswordAuthentication no\nKbdInteractiveAuthentication no\nPermitRootLogin prohibit-password\nListenAddress 127.0.0.1\n' > `+sshdDropIn+
		` && { systemctl disable --now ssh.socket 2>/dev/null || true; } && { systemctl restart ssh || systemctl restart sshd; }`), "starting sshd on loopback")
	h.must(h.rootSh("rm -rf "+accessDir+" && mkdir -m 700 "+accessDir+" && cd "+accessDir+
		" && ssh-keygen -q -t ed25519 -N '' -C "+keyComment+" -f one && ssh-keygen -q -t ed25519 -N '' -C "+keyComment+" -f two"), "making keys")
	pub := func(name string) string { return strings.TrimSpace(h.readRoot(accessDir + "/" + name + ".pub")) }
	fingerprint := func(name string) string {
		r := h.must(h.rootSh("ssh-keygen -lf "+accessDir+"/"+name+".pub | awk '{print $2}'"), "the fingerprint")
		return strings.TrimSpace(r.Out)
	}
	one, two := fingerprint("one"), fingerprint("two")
	login := func(key string) bool {
		var r result
		for range 3 {
			r = h.rootSh("ssh -i " + accessDir + "/" + key + " -o BatchMode=yes -o IdentitiesOnly=yes -o StrictHostKeyChecking=no " +
				"-o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 sdops@127.0.0.1 id -un")
			if r.Code == 0 {
				break
			}
			time.Sleep(2 * time.Second)
		}
		return r.Code == 0 && strings.Contains(r.Out, "sdops")
	}
	add := func(account, key string) string {
		h.t.Helper()
		return job("sshkeys.add", map[string]string{"account": account, "key": pub(key)})
	}
	remove := func(account, fp string) string {
		h.t.Helper()
		return job("sshkeys.remove", map[string]string{"account": account, "fingerprint": fp})
	}

	// OpenSSH 9.8 and later shut a source out for a while after a failed log-in, and this
	// scenario fails some on purpose.
	h.must(h.rootSh("mkdir -p /run/sshd && if sshd -T | grep -qi '^persourcepenalties'; then echo 'PerSourcePenalties no' >> "+sshdDropIn+
		" && { systemctl reset-failed ssh sshd 2>/dev/null || true; } && { systemctl restart ssh || systemctl restart sshd; }; fi"), "no penalties for failed log-ins")

	h.sub("a-key-is-added-and-logs-in", func() {
		if login("one") {
			h.t.Fatal("the key works before it is added")
		}
		want("add", add("sdops", "one"), "")
		if !login("one") {
			h.t.Error("no log-in with the added key")
		}
		r := h.rootSh("stat -c '%U %a' /home/sdops/.ssh /home/sdops/.ssh/authorized_keys")
		h.expectText(r, "owner and mode", "sdops 700", "sdops 600")
		list := ask(jobSocket, "sshkeys.list", nil)
		if list.State != "succeeded" || !strings.Contains(string(list.Data), one) || !strings.Contains(string(list.Data), `"changeable":true`) {
			h.t.Errorf("the list: %+v", list)
		}
		if j := h.rootSh("journalctl --no-pager -u 'serverdock-host-job@*'").Out; strings.Contains(j, keyComment) || !strings.Contains(j, one) {
			h.t.Error("the helper's journal holds the key's name, or not its fingerprint")
		}
		h.waitFor("the key's last use", time.Minute, 2*time.Second, func() bool {
			a := ask(readSocket, "key_uses", nil)
			return a.State == "succeeded" && strings.Contains(string(a.Data), one)
		})
	})
	h.sub("the-last-way-in-stays", func() {
		want("the only key", remove("sdops", one), "last_key")
		want("a second key", add("sdops", "two"), "")
		want("remove the first", remove("sdops", one), "")
		if login("one") || !login("two") {
			h.t.Error("the wrong keys work")
		}
		want("the last key", remove("sdops", two), "last_key")
	})
	h.sub("links-are-not-followed", func() {
		h.must(h.rootSh("mkdir -p "+accessDir+"/target && rm -rf /home/sdlink/.ssh && ln -s "+accessDir+"/target /home/sdlink/.ssh"), "linking .ssh")
		want("a linked .ssh", add("sdlink", "one"), "key_file")
		if r := h.rootSh("ls -A " + accessDir + "/target"); strings.TrimSpace(r.Out) != "" {
			h.t.Error("written through the link: ", r.Out)
		}
		before := h.rootSh("sha256sum /etc/shadow").Out
		h.must(h.rootSh("rm /home/sdlink/.ssh && install -d -o sdlink -g sdlink -m 700 /home/sdlink/.ssh && ln -s /etc/shadow /home/sdlink/.ssh/authorized_keys"), "linking the file")
		want("a linked authorized_keys", add("sdlink", "one"), "key_file")
		if h.rootSh("sha256sum /etc/shadow").Out != before {
			h.t.Error("/etc/shadow changed")
		}
		h.must(h.rootSh("rm /home/sdlink/.ssh/authorized_keys"), "unlinking")
	})
	h.sub("unusual-sshd-settings", func() {
		restart := " && { systemctl reset-failed ssh sshd 2>/dev/null || true; } && { systemctl restart ssh || systemctl restart sshd; }"
		h.must(h.rootSh("echo 'AuthorizedKeysFile /etc/ssh/sd-e2e-keys/%u' > "+sshdExtra+restart), "keys elsewhere")
		want("add with keys elsewhere", add("sdops", "one"), "keys_elsewhere")
		want("remove with keys elsewhere", remove("sdops", two), "keys_elsewhere")
		h.must(h.rootSh(`printf 'Match User nobody\n  PasswordAuthentication yes\n' > `+sshdExtra+restart), "a Match block")
		want("add with a Match block", add("sdops", "one"), "")
		want("remove with a Match block", remove("sdops", one), "last_key_unsure")
		h.must(h.rootSh("rm "+sshdExtra+restart), "back")
		want("remove afterwards", remove("sdops", one), "")
	})
	h.sub("the-terminal", func() {
		set := func(state, account, allow string) string {
			h.t.Helper()
			v := map[string]string{"state": state}
			if state == "on" {
				v["account"], v["allow_root"] = account, allow
			}
			return job("terminal.set", v)
		}
		active := func() bool {
			return strings.TrimSpace(h.rootSh("systemctl is-active serverdock-host-shell.socket").Out) == "active"
		}
		want("an account with sudo", set("on", "sdops", "no"), "needs_allow_root")
		want("on", set("on", "sdplain", "no"), "")
		if !active() {
			h.t.Fatal("the socket is not open")
		}
		h.expectText(h.sd("host-shell", "status"), "status", "on, as sdplain")
		want("off", set("off", "", ""), "")
		if active() || h.exists(shellSocket) || !strings.Contains(h.readRoot(shellOff), "ServerDock dashboard") {
			h.t.Error("not off")
		}
		want("on again", set("on", "sdplain", "no"), "")
		h.expectCode(h.sd("host-shell", "disable"), 0, "disable at the console")
		want("against the console", set("on", "sdplain", "no"), "terminal_console_off")
		want("off after the console", set("off", "", ""), "")
		if active() || !h.exists(shellOff) || strings.Contains(h.readRoot(shellOff), "ServerDock dashboard") {
			h.t.Error("the console's marker does not stay")
		}
	})
	h.sub("a-backup-folder", func() {
		folder := func(name, path string) string {
			h.t.Helper()
			return job(name, map[string]string{"path": path})
		}
		// Writable for the service: tried from outside through its own view of the file system
		// (the unit lets nothing run inside it).
		inService := func(path string) result {
			return h.rootSh("touch /proc/$(systemctl show -p MainPID --value serverdock)/root" + path)
		}
		want("outside the places", folder("folder.allow", "/etc"), "bad_value")
		h.must(h.rootSh("install -d -m 0777 /srv/sd-e2e-open"), "a folder others write")
		want("below a folder others write", folder("folder.allow", "/srv/sd-e2e-open/b"), "folder_path")
		want("allow", folder("folder.allow", e2eFolder), "")
		h.waitReady(2 * time.Minute)
		h.expectText(h.rootSh("cat "+foldersDropIn+"; stat -c '%U %a' "+e2eFolder), "drop-in and folder", "ReadWritePaths=-"+e2eFolder+"\n", "serverdock 700")
		h.must(inService(e2eFolder+"/written"), "writing in the service's view")
		h.expectText(inService("/srv/sd-e2e-not-allowed"), "the rest of /srv", "Read-only file system")
		if r := h.sd("doctor"); strings.Contains(r.All(), "ReadWritePaths") {
			h.t.Error("doctor takes the folder for a change of the unit:\n", r.All())
		}
		// As a disk that is not mounted: the folder is not there, and ServerDock starts.
		h.must(h.rootSh("mv "+e2eFolder+" "+e2eFolder+".away && systemctl reset-failed serverdock; systemctl restart serverdock"), "restarting without the folder")
		h.waitReady(2 * time.Minute)
		h.must(h.rootSh("mv "+e2eFolder+".away "+e2eFolder), "the folder is back")
		want("remove", folder("folder.remove", e2eFolder), "")
		h.waitReady(2 * time.Minute)
		if h.exists(foldersDropIn) || !h.exists(e2eFolder+"/written") {
			h.t.Error("the drop-in is left, or the files are gone")
		}
		want("allow again", folder("folder.allow", e2eFolder), "")
		h.waitReady(2 * time.Minute)
	})
	h.sub("uninstall", func() {
		h.expectCode(h.sd("uninstall", "--yes"), 0, "uninstall")
		if h.exists(foldersDropIn) || h.exists(etcDir+"/backup-folders") || !h.exists(e2eFolder) {
			h.t.Error("uninstall leaves the drop-in or the list, or took the folder")
		}
	})
}
