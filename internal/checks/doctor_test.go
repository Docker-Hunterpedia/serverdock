package checks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

func doctorEnv() (Env, *memFS, *fakeRunner) {
	env, m, _, rn := goodHost()
	env.Mode = ModeDoctor
	return env, m, rn
}

// unitExtraDefaults are the settings that are not in unitWanted, as systemctl is documented
// to print them for ServerDock's unit (unverified on a real host: see unitprops.go).
var unitExtraDefaults = [][2]string{
	{"SupplementaryGroups", "docker"}, {"SystemCallFilter", "@system-service"},
	{"TimeoutStartUSec", "2min"}, {"TimeoutStopUSec", "1min"}, {"RestartUSec", "5s"}, {"StartLimitIntervalUSec", "10min"},
	{"MainPID", "0"},
}

// showOutput is what systemctl prints for the properties we ask about: ours, with changes.
func showOutput(changes map[string]string, drop ...string) string {
	var sb strings.Builder
	sb.WriteString("LoadState=loaded\nActiveState=active\nSubState=running\nResult=success\n")
	all := append(append([][2]string{}, unitExtraDefaults...), unitWanted()...)
	for _, kv := range all {
		v := kv[1]
		if c, ok := changes[kv[0]]; ok {
			if c == "\x00" {
				continue // not reported at all
			}
			v = c
		}
		sb.WriteString(kv[0] + "=" + v + "\n")
	}
	return sb.String()
}

func TestEffectiveUnitOverrideWarns(t *testing.T) {
	t.Run("ours: ok", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(nil)}
		expectState(t, runOK(t, env), IDUnit, Ok)
	})
	t.Run("ProcSubset=pid warns: it hides what the restart checks read", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(nil) + "ProcSubset=pid\n"}
		x := expectState(t, runOK(t, env), IDUnit, Warn)
		if !strings.Contains(x.Detail, "ProcSubset") {
			t.Errorf("%s", x.Detail)
		}
		rn.out = map[string]string{"systemctl show": showOutput(nil) + "ProcSubset=all\n"}
		expectState(t, runOK(t, env), IDUnit, Ok)
	})
	t.Run("a drop-in that weakens the hardening warns, naming each setting", func(t *testing.T) {
		env, m, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{
			"ProtectSystem": "full", "MemoryMax": "infinity", "NoNewPrivileges": "no",
			// Same set, other order: not a difference.
			"RestrictAddressFamilies": "AF_UNIX AF_NETLINK AF_INET6 AF_INET",
		})}
		m.file(dropInDir+"/override.conf", "[Service]\nEnvironment=API_TOKEN=hunter2-sentinel\nProtectSystem=full\n", 0o644, 0, 0)
		r := runOK(t, env)
		x := expectState(t, r, IDUnit, Warn)
		for _, want := range []string{"ProtectSystem is \"full\"", "MemoryMax is \"infinity\"", "NoNewPrivileges is \"no\"", "override.conf"} {
			if !strings.Contains(x.Detail, want) {
				t.Errorf("missing %q in %q", want, x.Detail)
			}
		}
		if strings.Contains(x.Detail, "RestrictAddressFamilies") {
			t.Errorf("a reordered list is not an override: %q", x.Detail)
		}
		if strings.Contains(x.Detail+x.Fix, "hunter2") {
			t.Error("the drop-in's contents were read into the report")
		}
		if r.Exit != 0 {
			t.Errorf("a warning must not fail the doctor: exit %d", r.Exit)
		}
		for _, p := range m.log {
			if p == dropInDir+"/override.conf" {
				t.Error("a drop-in file was opened; only its name may be read")
			}
		}
	})
	t.Run("a setting systemd did not report is unknown, not ok", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(map[string]string{"ProtectProc": "\x00"})}
		x := expectState(t, runOK(t, env), IDUnit, Unknown)
		if !strings.Contains(x.Detail, "ProtectProc") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("systemctl failing is unknown", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.err = map[string]error{"systemctl": ErrNotFound}
		expectState(t, runOK(t, env), IDUnit, Unknown)
		expectState(t, runOK(t, env), IDService, Unknown)
	})
	t.Run("no unit installed is skipped", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": "LoadState=not-found\nActiveState=inactive\n"}
		r := runOK(t, env)
		expectState(t, r, IDUnit, Skipped)
		expectState(t, r, IDService, Skipped)
	})
	t.Run("the service's state", func(t *testing.T) {
		for state, want := range map[string]State{"active": Ok, "failed": Refuse, "activating": Warn, "inactive": Warn} {
			env, _, rn := doctorEnv()
			rn.out = map[string]string{"systemctl show": strings.Replace(showOutput(nil), "ActiveState=active", "ActiveState="+state, 1)}
			expectState(t, runOK(t, env), IDService, want)
		}
	})
	t.Run("only a fixed program list and no environment values are asked for", func(t *testing.T) {
		env, _, rn := doctorEnv()
		rn.out = map[string]string{"systemctl show": showOutput(nil)}
		runOK(t, env)
		for _, c := range rn.calls {
			if strings.Contains(c, "Environment") || strings.Contains(c, "ExecStart") {
				t.Errorf("secret-bearing property asked for: %s", c)
			}
		}
	})
	t.Run("an install made with --docker-group is not called wrong by doctor", func(t *testing.T) {
		env, m, rn := doctorEnv()
		m.sock(dockerSocket, 0o660, 0, 1500)
		m.file("/etc/group", "deploy:x:1500:\n", 0o644, 0, 0)
		rn.out = map[string]string{"systemctl show": strings.Replace(showOutput(nil), "SupplementaryGroups=docker", "SupplementaryGroups=deploy", 1)}
		expectState(t, runOK(t, env), IDDockerGroup, Ok)
		// And when the unit says docker but the socket's group is deploy, it is a problem.
		rn.out = map[string]string{"systemctl show": showOutput(nil)}
		expectState(t, runOK(t, env), IDDockerGroup, Refuse)
	})
}

const mountTable = `22 1 8:1 / / rw,relatime - ext4 /dev/sda1 rw
40 22 0:35 / /srv/tight rw,nosuid,nodev,relatime - tmpfs tmpfs rw,size=64m
41 22 0:36 / /srv/nodev-only rw,nodev,relatime - ext4 /dev/sdb1 rw
42 22 0:37 / /srv/open rw,relatime - ext4 /dev/sdc1 rw
`

func TestDoctorReportsHostNosuidNodevForBindRoots(t *testing.T) {
	env, m, _ := doctorEnv()
	m.file(serverEnvPath, "SERVERDOCK_FLAGS=--bind-root /srv/tight --bind-root=/srv/nodev-only --bind-root /srv/open/apps --bind-root /gone --panel-host p.example.com\n", 0o644, 0, 0)
	m.file("/proc/self/mountinfo", mountTable, 0o444, 0, 0)
	m.file("/etc/passwd", "root:x:0:0::/root:/bin/bash\nserverdock:x:990:990::/var/lib/serverdock:/usr/sbin/nologin\n", 0o644, 0, 0)
	m.file("/etc/group", "root:x:0:\ndocker:x:999:\nserverdock:x:990:serverdock,mallory\n", 0o644, 0, 0)
	r := runOK(t, env)
	var got = map[string]Result{}
	for _, x := range r.Results {
		if x.ID == IDBindRoot {
			got[x.Title] = x
		}
	}
	if len(got) != 4 {
		t.Fatalf("one line per bind root: %v", ids(r))
	}
	check := func(root string, state State, contains ...string) {
		t.Helper()
		x, ok := got["Bind mount root "+root]
		if !ok {
			t.Fatalf("no line for %s: %v", root, got)
		}
		if x.State != state {
			t.Errorf("%s: %s (%s), want %s", root, x.State, x.Detail, state)
		}
		for _, c := range contains {
			if !strings.Contains(x.Detail, c) {
				t.Errorf("%s: %q lacks %q", root, x.Detail, c)
			}
		}
	}
	check("/srv/tight", Ok, "nosuid: yes", "nodev: yes", "/srv/tight")
	check("/srv/nodev-only", Warn, "nosuid: no", "nodev: yes")
	check("/srv/open/apps", Warn, "nosuid: no", "nodev: no", "host's mount table")
	check("/gone", Warn, "nosuid: no") // it falls under "/": the host's root mount has neither flag
	// The table is the host's: it was read as /proc/self/mountinfo through the file system,
	// from the process that runs the doctor, not from inside any service's view.
	seen := false
	for _, p := range m.log {
		if p == "/proc/self/mountinfo" {
			seen = true
		}
	}
	if !seen {
		t.Error("the host's mount table was not read")
	}
	// The group check names the other member.
	g := expectState(t, r, IDBindGroup, Warn)
	if !strings.Contains(g.Detail, "mallory") || strings.Contains(g.Detail, "serverdock,") {
		t.Errorf("%q", g.Detail)
	}
	// A warning is not a failure.
	if r.Exit != 0 {
		t.Errorf("exit %d", r.Exit)
	}

	t.Run("bind roots through a link are judged where they really are", func(t *testing.T) {
		env, m, _ := doctorEnv()
		m.file(serverEnvPath, "SERVERDOCK_FLAGS=--bind-root /data/link\n", 0o644, 0, 0)
		m.link("/data/link", "/srv/tight")
		m.file("/proc/self/mountinfo", mountTable, 0o444, 0, 0)
		x := expectState(t, runOK(t, env), IDBindRoot, Ok)
		if !strings.Contains(x.Title, "/data/link") {
			t.Errorf("%q", x.Title)
		}
	})
	t.Run("no bind roots", func(t *testing.T) {
		env, m, _ := doctorEnv()
		m.file(serverEnvPath, "SERVERDOCK_FLAGS=--panel-host a.example.com\n", 0o644, 0, 0)
		r := runOK(t, env)
		x := expectState(t, r, IDBindRoot, Ok)
		if !strings.Contains(x.Detail, "off") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("an unreadable mount table is unknown, not ok", func(t *testing.T) {
		env, m, _ := doctorEnv()
		m.file(serverEnvPath, "SERVERDOCK_FLAGS=--bind-root /srv/tight\n", 0o644, 0, 0)
		expectState(t, runOK(t, env), IDBindRoot, Unknown)
	})
	t.Run("no server.env is skipped", func(t *testing.T) {
		env, _, _ := doctorEnv()
		expectState(t, runOK(t, env), IDBindRoot, Skipped)
	})
}

// dataTree builds an owner-correct DATA tree on a memFS.
func dataTree(m *memFS) {
	const u = 990
	m.file("/etc/passwd", "serverdock:x:990:990::/var/lib/serverdock:/usr/sbin/nologin\n", 0o644, 0, 0)
	m.dir("/var/lib/serverdock", 0o700, u, u)
	m.dir("/var/lib/serverdock/keys", 0o700, u, u)
	m.file("/var/lib/serverdock/keys/master.key", "k", 0o600, u, u)
	m.dir("/var/lib/serverdock/pki", 0o700, u, u)
	m.file("/var/lib/serverdock/pki/ca.key", "k", 0o600, u, u)
	m.dir("/var/lib/serverdock/caddy", 0o700, u, u)
	m.dir("/var/lib/serverdock/caddy/locks", 0o700, u, u)
	m.file("/var/lib/serverdock/caddy/locks/issue_cert_example.com.lock", "", 0o644, u, u)
	m.dir("/var/lib/serverdock/caddy/certificates", 0o700, u, u)
	m.file("/var/lib/serverdock/caddy/certificates/example.com.key", "k", 0o600, u, u)
	m.file("/var/lib/serverdock/setup-token", "t", 0o600, u, u)
	m.file("/var/lib/serverdock/agent.token", "t", 0o600, u, u)
	m.dir("/var/lib/serverdock/backups", 0o700, u, u)
	m.file("/var/lib/serverdock/backups/pre-v6.db", "d", 0o600, u, u)
}

func TestCaddyDirModesWithLocksExempt(t *testing.T) {
	const u = 990
	t.Run("the real shape: lock files at 0644 are fine", func(t *testing.T) {
		env, m, _ := doctorEnv()
		dataTree(m)
		x := expectState(t, runOK(t, env), IDDataModes, Ok)
		if !strings.Contains(x.Detail, "entries checked") {
			t.Errorf("%q", x.Detail)
		}
	})
	cases := []struct {
		name     string
		mutate   func(*memFS)
		state    State
		contains string
	}{
		{"a certificate key at 0644", func(m *memFS) {
			m.file("/var/lib/serverdock/caddy/certificates/example.com.key", "k", 0o644, u, u)
		}, Refuse, "caddy/certificates/example.com.key has mode 0644"},
		{"a caddy directory at 0755", func(m *memFS) { m.dir("/var/lib/serverdock/caddy/certificates", 0o755, u, u) }, Refuse, "caddy/certificates has mode 0755"},
		{"the locks directory itself must be 0700", func(m *memFS) { m.dir("/var/lib/serverdock/caddy/locks", 0o755, u, u) }, Refuse, "caddy/locks has mode 0755"},
		{"a .lock file outside locks/ is not exempt", func(m *memFS) {
			m.file("/var/lib/serverdock/caddy/certificates/x.lock", "", 0o644, u, u)
		}, Refuse, "caddy/certificates/x.lock has mode 0644"},
		{"a lock file in a directory below locks/ is not exempt", func(m *memFS) {
			m.dir("/var/lib/serverdock/caddy/locks/sub", 0o700, u, u)
			m.file("/var/lib/serverdock/caddy/locks/sub/a.lock", "", 0o644, u, u)
		}, Refuse, "caddy/locks/sub/a.lock has mode 0644"},
		{"a non-.lock file in locks/ is not exempt", func(m *memFS) {
			m.file("/var/lib/serverdock/caddy/locks/notes.txt", "", 0o644, u, u)
		}, Refuse, "caddy/locks/notes.txt has mode 0644"},
		{"a lock file owned by root is still wrong", func(m *memFS) {
			m.file("/var/lib/serverdock/caddy/locks/a.lock", "", 0o644, 0, 0)
		}, Refuse, "caddy/locks/a.lock is owned by user id 0"},
		{"the master key readable by the group", func(m *memFS) { m.file("/var/lib/serverdock/keys/master.key", "k", 0o640, u, u) }, Refuse, "keys/master.key has mode 0640"},
		{"the setup token world-readable", func(m *memFS) { m.file("/var/lib/serverdock/setup-token", "t", 0o644, u, u) }, Refuse, "setup-token has mode 0644"},
		{"DATA at 0755", func(m *memFS) { m.dir("/var/lib/serverdock", 0o755, u, u) }, Refuse, ". has mode 0755"},
		{"DATA owned by root", func(m *memFS) { m.dir("/var/lib/serverdock", 0o700, 0, 0) }, Refuse, ". is owned by user id 0"},
		{"a link inside keys/", func(m *memFS) { m.link("/var/lib/serverdock/keys/x", "/etc/shadow") }, Refuse, "keys/x is a link"},
		{"a directory where the token file should be", func(m *memFS) { m.dir("/var/lib/serverdock/agent.token", 0o700, u, u) }, Refuse, "agent.token should be a plain file"},
		{"a pre-migrate backup at 0644", func(m *memFS) { m.file("/var/lib/serverdock/backups/pre-v6.db", "d", 0o644, u, u) }, Refuse, "backups/pre-v6.db has mode 0644"},
		{"a secret entry that does not exist yet is fine", func(m *memFS) {
			delete(m.nodes, "/var/lib/serverdock/agent.token")
			delete(m.nodes, "/var/lib/serverdock/setup-token")
		}, Ok, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, m, _ := doctorEnv()
			dataTree(m)
			c.mutate(m)
			r := runOK(t, env)
			x := expectState(t, r, IDDataModes, c.state)
			if !strings.Contains(x.Detail, c.contains) {
				t.Errorf("%q lacks %q", x.Detail, c.contains)
			}
			if c.state == Refuse && r.Exit != 1 {
				t.Errorf("exit %d", r.Exit)
			}
		})
	}
	t.Run("no data directory is skipped", func(t *testing.T) {
		env, _, _ := doctorEnv()
		expectState(t, runOK(t, env), IDDataModes, Skipped)
	})
}

// signedBin is a manifest and signature for a binary of the given content.
func signManifest(t *testing.T, k releasetest.Key, version, floor string, bin []byte) (manifest, sig []byte) {
	t.Helper()
	sum := sha256.Sum256(bin)
	m := &release.Manifest{Version: version, Floor: floor, Files: []release.File{
		{Name: release.NameAMD64, OS: "linux", Arch: "amd64", Size: int64(len(bin)), SHA256: hex.EncodeToString(sum[:])},
		{Name: release.NameARM64, OS: "linux", Arch: "arm64", Size: int64(len(bin)), SHA256: strings.Repeat("ab", 32)},
	}}
	b, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return b, k.Sign(t, b)
}

// installRoot builds a real directory tree under a temporary root.
type installRoot struct {
	t    *testing.T
	root string
}

func (r installRoot) write(rel string, b []byte, mode os.FileMode) {
	r.t.Helper()
	p := filepath.Join(r.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, b, mode); err != nil {
		r.t.Fatal(err)
	}
}

func (r installRoot) key(k releasetest.Key) string {
	id, err := release.KeyID(&k.Priv.PublicKey)
	if err != nil {
		r.t.Fatal(err)
	}
	r.write("etc/serverdock/keys/"+id+".pem", k.PublicPEM, 0o644)
	return id
}

func (r installRoot) pair(version string, manifest, sig []byte) {
	r.write("var/lib/serverdock/bin/serverdock-release-"+version+".txt", manifest, 0o644)
	r.write("var/lib/serverdock/bin/serverdock-release-"+version+".txt.sig", sig, 0o644)
}

func (r installRoot) env() Env {
	_, _, _, rn := goodHost()
	return Env{Mode: ModeDoctor, FS: OSFS{Root: r.root}, Run: rn, Getenv: func(string) string { return "" },
		GOOS: "linux", GOARCH: "amd64", Data: "/var/lib/serverdock"}
}

func TestDoctorHashesInstalledBinaryAgainstManifests(t *testing.T) {
	bin := []byte("the real release binary, version 0.2.0")
	other := []byte("the older release binary, version 0.1.0")
	good := releasetest.NewKey(t)

	t.Run("a binary that matches the signed manifest is ok, and names the key", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		id := ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		x := expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Ok)
		if !strings.Contains(x.Detail, "0.2.0") || !strings.Contains(x.Detail, id) {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("one changed byte is a problem (F3: the wrapper's cache would hide it)", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", append(append([]byte{}, bin[:5]...), append([]byte{'X'}, bin[6:]...)...), 0o755)
		r := Run(context.Background(), ir.env())
		x := expectState(t, r, IDBinaryHash, Refuse)
		if !strings.Contains(x.Detail, "does not match any signed manifest") || r.Exit != 1 {
			t.Errorf("%q exit %d", x.Detail, r.Exit)
		}
	})
	t.Run("during an interrupted placement either of two pairs may match", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m2, s2 := signManifest(t, good, "0.2.0", "0.1.0", bin)
		m1, s1 := signManifest(t, good, "0.1.0", "0.1.0", other)
		ir.pair("0.2.0", m2, s2)
		ir.pair("0.1.0", m1, s1)
		ir.write("var/lib/serverdock/bin/serverdock", other, 0o755)
		x := expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Ok)
		if !strings.Contains(x.Detail, "0.1.0") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("three pairs is a problem", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		for _, v := range []string{"0.1.0", "0.2.0", "0.3.0"} {
			m, s := signManifest(t, good, v, "0.1.0", bin)
			ir.pair(v, m, s)
		}
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
	})
	t.Run("a manifest signed by a key root does not trust", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, releasetest.NewKey(t), "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
	})
	t.Run("a retired key is not trusted", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		id := ir.key(good)
		ir.write("etc/serverdock/keys/retired", []byte("# retired\n"+id+"\n"), 0o644)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		x := expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
		if !strings.Contains(x.Detail, "no usable release key") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("a key file not named after its id is not used", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.write("etc/serverdock/keys/mine.pem", good.PublicPEM, 0o644)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
	})
	t.Run("a manifest below the security floor does not count", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		ir.write("etc/serverdock/floor", []byte("0.3.0\n"), 0o644)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		x := expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
		if !strings.Contains(x.Detail, "below the security floor") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("an edited manifest does not verify", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		m = []byte(strings.Replace(string(m), "linux amd64", "linux amd64", 1))
		m[len(m)-3] ^= 1 // a digit of the last hash
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
	})
	t.Run("a manifest named for one version and holding another", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.9.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
	})
	t.Run("a binary that is a link is refused", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("elsewhere", bin, 0o755)
		if err := os.MkdirAll(filepath.Join(ir.root, "var/lib/serverdock/bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(ir.root, "elsewhere"), filepath.Join(ir.root, "var/lib/serverdock/bin/serverdock")); err != nil {
			t.Fatal(err)
		}
		x := expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
		if !strings.Contains(x.Detail, "not a plain file") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("a manifest that is a link to something else is not read", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.write("elsewhere.txt", m, 0o644)
		ir.write("var/lib/serverdock/bin/serverdock-release-0.2.0.txt.sig", s, 0o644)
		if err := os.Symlink(filepath.Join(ir.root, "elsewhere.txt"), filepath.Join(ir.root, "var/lib/serverdock/bin/serverdock-release-0.2.0.txt")); err != nil {
			t.Fatal(err)
		}
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
	})
	t.Run("a huge binary is not hashed to the end", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", make([]byte, 10*len(bin)), 0o755)
		x := expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Refuse)
		if !strings.Contains(x.Detail, "much larger") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("a manifest without a program for this architecture", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.key(good)
		m, s := signManifest(t, good, "0.2.0", "0.1.0", bin)
		ir.pair("0.2.0", m, s)
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		env := ir.env()
		env.GOARCH = "riscv64"
		expectState(t, Run(context.Background(), env), IDBinaryHash, Refuse)
	})
	t.Run("not installed is skipped", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Skipped)
	})
	t.Run("no key directory is unknown", func(t *testing.T) {
		ir := installRoot{t: t, root: t.TempDir()}
		ir.write("var/lib/serverdock/bin/serverdock", bin, 0o755)
		expectState(t, Run(context.Background(), ir.env()), IDBinaryHash, Unknown)
	})
}

func TestWrapperCheck(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*memFS)
		want   State
	}{
		{"root-owned, not writable by others, private cache", func(m *memFS) {}, Ok},
		{"no cache yet is not a problem", func(m *memFS) { delete(m.nodes, cliCachePath) }, Ok},
		{"group-writable wrapper", func(m *memFS) { m.file(wrapperPath, "#!/bin/sh\n", 0o775, 0, 0) }, Refuse},
		{"wrapper owned by the service user", func(m *memFS) { m.file(wrapperPath, "#!/bin/sh\n", 0o755, 990, 990) }, Refuse},
		{"wrapper is a link", func(m *memFS) { m.link(wrapperPath, "/var/lib/serverdock/bin/serverdock") }, Refuse},
		{"cache directory at 0755", func(m *memFS) { m.dir(cliCachePath, 0o755, 0, 0) }, Refuse},
		{"cache directory owned by the service user", func(m *memFS) { m.dir(cliCachePath, 0o700, 990, 990) }, Refuse},
		{"cache is a link", func(m *memFS) { m.link(cliCachePath, "/tmp") }, Refuse},
		{"no wrapper", func(m *memFS) { delete(m.nodes, wrapperPath) }, Skipped},
		{"no floor file: a warning, the wrapper enforces no minimum", func(m *memFS) { delete(m.nodes, floorPath) }, Warn},
		{"floor file writable by the group", func(m *memFS) { m.file(floorPath, "0.1.0\n", 0o664, 0, 0) }, Refuse},
		{"floor file owned by the service user", func(m *memFS) { m.file(floorPath, "0.1.0\n", 0o644, 990, 990) }, Refuse},
		{"keys directory owned by the service user", func(m *memFS) { m.dir(keysDir, 0o755, 990, 990) }, Refuse},
		{"keys directory writable by the group", func(m *memFS) { m.dir(keysDir, 0o775, 0, 0) }, Refuse},
		{"keys directory writable by anyone", func(m *memFS) { m.dir(keysDir, 0o777, 0, 0) }, Refuse},
		{"keys directory is a link", func(m *memFS) { m.link(keysDir, "/tmp") }, Refuse},
		{"keys directory missing", func(m *memFS) { delete(m.nodes, keysDir) }, Refuse},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, m, _ := doctorEnv()
			m.file(wrapperPath, "#!/bin/sh\n", 0o755, 0, 0)
			m.dir(cliCachePath, 0o700, 0, 0)
			m.dir(keysDir, 0o755, 0, 0)
			m.file(floorPath, "0.1.0\n", 0o644, 0, 0)
			c.mutate(m)
			expectState(t, runOK(t, env), IDWrapper, c.want)
		})
	}
}

func TestDatabaseCheckUsesTheInjectedReadOnlyOpen(t *testing.T) {
	env, m, _ := doctorEnv()
	m.file("/var/lib/serverdock/serverdock.db", "x", 0o600, 990, 990)
	var asked string
	env.DB = func(dir string) (DBState, error) { asked = dir; return DBState{Schema: "v6"}, nil }
	x := expectState(t, runOK(t, env), IDDatabase, Ok)
	if asked != "/var/lib/serverdock" || !strings.Contains(x.Detail, "v6") || !strings.Contains(x.Detail, "read-only") {
		t.Errorf("%q %q", asked, x.Detail)
	}
	env.DB = func(string) (DBState, error) { return DBState{Refused: "newer schema"}, nil }
	r := runOK(t, env)
	expectState(t, r, IDDatabase, Refuse)
	env.DB = func(string) (DBState, error) { return DBState{}, os.ErrPermission }
	expectState(t, runOK(t, env), IDDatabase, Unknown)
	env.DB = nil
	expectState(t, runOK(t, env), IDDatabase, Unknown)
	delete(m.nodes, "/var/lib/serverdock/serverdock.db")
	expectState(t, runOK(t, env), IDDatabase, Skipped)
}

// recordingFS wraps the real file system and remembers every path.
type recordingFS struct {
	OSFS
	paths []string
}

func (r *recordingFS) note(p string) { r.paths = append(r.paths, p) }
func (r *recordingFS) ReadFile(n string, l int) ([]byte, error) {
	r.note(n)
	return r.OSFS.ReadFile(n, l)
}
func (r *recordingFS) ReadFileNoFollow(n string, l int) ([]byte, error) {
	r.note(n)
	return r.OSFS.ReadFileNoFollow(n, l)
}
func (r *recordingFS) HashFile(n string, l int64) (string, error) {
	r.note(n)
	return r.OSFS.HashFile(n, l)
}
func (r *recordingFS) Lstat(n string) (FileInfo, error)   { r.note(n); return r.OSFS.Lstat(n) }
func (r *recordingFS) ReadDir(n string) ([]string, error) { r.note(n); return r.OSFS.ReadDir(n) }
func (r *recordingFS) Readlink(n string) (string, error)  { r.note(n); return r.OSFS.Readlink(n) }
func (r *recordingFS) EvalSymlinks(n string) (string, error) {
	r.note(n)
	return r.OSFS.EvalSymlinks(n)
}
func (r *recordingFS) FreeSpace(n string) (uint64, uint64, error) {
	r.note(n)
	return r.OSFS.FreeSpace(n)
}

func TestDoctorNeverOpensTheControlSocket(t *testing.T) {
	// A short root: unix socket paths are limited to about 100 bytes.
	root, err := os.MkdirTemp("", "sdck")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	ir := installRoot{t: t, root: root}
	ir.write("var/lib/serverdock/serverdock.db", []byte("x"), 0o600)
	runDir := filepath.Join(root, "var/lib/serverdock/run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(runDir, "cp.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var accepted atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			c.Close()
		}
	}()

	rec := &recordingFS{OSFS: OSFS{Root: root}}
	env := ir.env()
	env.FS = rec
	env.DB = func(string) (DBState, error) { return DBState{Schema: "v6"}, nil }
	r := Run(context.Background(), env)
	if len(r.Results) < 10 {
		t.Fatalf("the doctor did not run: %v", ids(r))
	}
	time.Sleep(100 * time.Millisecond)
	ln.Close()
	<-done
	if n := accepted.Load(); n != 0 {
		t.Errorf("the doctor connected to the control socket %d times", n)
	}
	for _, p := range rec.paths {
		if strings.Contains(p, "cp.sock") || strings.Contains(p, "serverdock/run") && !strings.Contains(p, "serverdock/run/tunnel") || strings.Contains(p, "debug.sock") {
			t.Errorf("the doctor touched %s", p)
		}
	}
	// No program in the list could reach it either: the only programs are systemctl, ufw
	// and sshd -T (the ShieldDock SSH check, plan 0015 D10).
	for _, c := range env.Run.(*fakeRunner).calls {
		if !strings.HasPrefix(c, "systemctl ") && !strings.HasPrefix(c, "ufw ") && c != "sshd -T" {
			t.Errorf("unexpected program: %s", c)
		}
	}
	// The report says so.
	var found bool
	for _, n := range r.Notes {
		if strings.Contains(n, "never contacts the running server") {
			found = true
		}
	}
	if !found {
		t.Errorf("the report must say what it does not cover: %v", r.Notes)
	}
}

func TestCheckOutputHasNoColourAndWordsForEveryState(t *testing.T) {
	r := &Report{Format: ReportFormat, Mode: ModeInstall, Skipped: []string{"os"}}
	for i, s := range []State{Ok, Warn, Refuse, Unknown, Skipped} {
		r.Results = append(r.Results, Result{ID: "x" + string(rune('a'+i)), State: s, Title: "Title " + string(s), Detail: "detail", Fix: "fix it"})
	}
	r.Exit = 1
	words := map[State][2]string{Ok: {"ok", "ok"}, Warn: {"warning", "warning"}, Refuse: {"refused", "problem"}, Unknown: {"unknown", "unknown"}, Skipped: {"skipped", "skipped"}}
	for _, mode := range []Mode{ModeInstall, ModeDoctor} {
		r.Mode = mode
		var sb strings.Builder
		r.WriteText(&sb)
		out := sb.String()
		for _, c := range out {
			if c == '\n' {
				continue
			}
			if c < 0x20 || c == 0x7f || c > 0x7e {
				t.Fatalf("%s: byte %q is not plain text:\n%s", mode, c, out)
			}
		}
		if strings.Contains(out, "\x1b") || strings.Contains(out, "[0m") {
			t.Fatalf("%s: colour codes:\n%s", mode, out)
		}
		idx := 0
		if mode == ModeDoctor {
			idx = 1
		}
		for s, w := range words {
			// The word starts the line (after the symbol).
			found := false
			for _, line := range strings.Split(out, "\n") {
				if strings.HasPrefix(line, s.symbol()+" "+w[idx]+" ") {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: no line with the symbol %q and the word %q for %s:\n%s", mode, s.symbol(), w[idx], s, out)
			}
			if got := s.Word(mode); got != w[idx] {
				t.Errorf("Word(%s, %s) = %q", s, mode, got)
			}
		}
		// Symbols are all different, so the word is never the only clue and never the only difference.
		seen := map[string]State{}
		for s := range words {
			if o, dup := seen[s.symbol()]; dup {
				t.Errorf("%s and %s share a symbol", s, o)
			}
			seen[s.symbol()] = s
		}
		if !strings.Contains(out, "\"unknown\" means the check could not run") {
			t.Errorf("unknown is not explained:\n%s", out)
		}
		if mode == ModeInstall && !strings.Contains(out, "Nothing was changed") {
			t.Errorf("an install refusal must say nothing was changed:\n%s", out)
		}
		// "What to do" only for states that are not ok.
		if strings.Count(out, "What to do:") != 4 {
			t.Errorf("fix lines: %d\n%s", strings.Count(out, "What to do:"), out)
		}
	}
	// A real run is plain text too, and its JSON carries the state as a word.
	env, _, _, _ := goodHost()
	rep := runOK(t, env)
	var sb strings.Builder
	rep.WriteText(&sb)
	if strings.Contains(sb.String(), "\x1b") {
		t.Error("colour in a real report")
	}
	var jb strings.Builder
	if err := rep.WriteJSON(&jb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(jb.String(), `"state": "ok"`) || !strings.Contains(jb.String(), `"format": 1`) {
		t.Errorf("%s", jb.String())
	}
}

func TestReportNeverEchoesHostileText(t *testing.T) {
	env, m, d, _ := goodHost()
	m.file(osReleasePath, "ID=evil\nVERSION_ID=1\nPRETTY_NAME=\"\x1b[31mEvil\x07\u202e OS\"\n", 0o644, 0, 0)
	d.facts.Version = "24.0.\x1b[2J9"
	d.facts.Version = "\x1b[2J" + "24.0.9"
	r := runOK(t, env)
	var sb strings.Builder
	r.WriteText(&sb)
	if strings.ContainsAny(sb.String(), "\x1b\x07\u202e") {
		t.Errorf("control characters reached the output:\n%q", sb.String())
	}
}

func FuzzOSRelease(f *testing.F) {
	for _, s := range []string{ubuntu2404, "ID=debian\nVERSION_ID=12\n", "", "ID=\"a\\\"b", "\x00\xff=\n=", "ID='x\nID=y", strings.Repeat("A=b\n", 50000)} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		o := ParseOSRelease(b)
		for _, v := range []string{o.ID, o.VersionID, o.Pretty} {
			if len(v) > 128 {
				t.Fatalf("a value of %d bytes", len(v))
			}
		}
		if o.ID != strings.ToLower(o.ID) {
			t.Fatalf("ID %q is not lower case", o.ID)
		}
		// Whatever it says, the verdict function and the text cleaner do not panic or let control characters through.
		_ = supported(o.ID, o.VersionID)
		if c := clean(o.Pretty, 80); strings.ContainsAny(c, "\x00\x1b\n\r\x7f") {
			t.Fatalf("cleaned text %q still has control characters", c)
		}
	})
}

func FuzzProcNetTCP(f *testing.F) {
	for _, s := range []string{tcpHeader + tcpLine(80, 1) + tcpLine(443, 2), "", "   0: zz:zz zz 0A 0 0 0 0 0 5\n", strings.Repeat("0: 00000000:0050 0:0 0A a b c d e 9\n", 1000),
		"\xff\xfe\n\n\n 1: 1:1 1 0A 1 1 1 1 1 18446744073709551616\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, l := range ParseProcNetTCP(b) {
			if l.Port < 1 || l.Port > 65535 {
				t.Fatalf("port %d out of range", l.Port)
			}
		}
		// The other parsers that read /proc: no panic on any input.
		_ = ParseMeminfo(b)
		_ = ParseShow(b)
		_ = hasDefaultRoute(b)
		_, _, _ = ParseKernel(string(b))
		_, _, _, _ = parseUFW(string(b))
		_ = bindRootsFromEnvFile(b)
	})
}

// The shared agent token was removed (plan 0031 D13): doctor lists what is left of it.
func TestDoctorListsLeftoverAgentToken(t *testing.T) {
	t.Run("nothing left", func(t *testing.T) {
		env, m, _ := doctorEnv()
		m.file(serverEnvPath, "SERVERDOCK_FLAGS=--panel-host a.example.com\n", 0o644, 0, 0)
		expectState(t, runOK(t, env), IDAgentToken, Ok)
	})
	t.Run("the flag in server.env", func(t *testing.T) {
		env, m, _ := doctorEnv()
		m.file(serverEnvPath, "SERVERDOCK_FLAGS=\"--agent-token-file /etc/serverdock/agent.token --panel-host a.example.com\"\n", 0o644, 0, 0)
		x := expectState(t, runOK(t, env), IDAgentToken, Warn)
		if !strings.Contains(x.Detail, "--agent-token-file in "+serverEnvPath) || !strings.Contains(x.Fix, "delete agent.token") {
			t.Errorf("%q %q", x.Detail, x.Fix)
		}
	})
	t.Run("the variable in server.env", func(t *testing.T) {
		env, m, _ := doctorEnv()
		m.file(serverEnvPath, "SD_AGENT_TOKEN=SECRET-VALUE-0123456789\n", 0o600, 0, 0)
		x := expectState(t, runOK(t, env), IDAgentToken, Warn)
		if !strings.Contains(x.Detail, "SD_AGENT_TOKEN in "+serverEnvPath) || strings.Contains(x.Detail+x.Fix, "SECRET-VALUE") {
			t.Errorf("%q", x.Detail)
		}
	})
	t.Run("the file in DATA", func(t *testing.T) {
		env, m, _ := doctorEnv()
		dataTree(m)
		x := expectState(t, runOK(t, env), IDAgentToken, Warn)
		if !strings.Contains(x.Detail, "agent.token") {
			t.Errorf("%q", x.Detail)
		}
	})
}

// The CA's certificate and fingerprint are public: ServerDock writes them 0644 (a restore
// 0600). Nothing else about them, and no other file of pki/, is treated that way.
func TestDoctorPublicCAFiles(t *testing.T) {
	const u = 990
	const dir = "/var/lib/serverdock/pki/"
	for _, c := range []struct {
		name     string
		file     string
		mode     fs.FileMode
		uid      uint32
		state    State
		contains string
	}{
		{"the certificate at 0644", "ca.crt", 0o644, u, Ok, "entries checked"},
		{"the certificate at 0600", "ca.crt", 0o600, u, Ok, "entries checked"},
		{"the fingerprint at 0644", "ca.fingerprint", 0o644, u, Ok, "entries checked"},
		{"the fingerprint at 0600", "ca.fingerprint", 0o600, u, Ok, "entries checked"},
		{"the certificate writable by the group", "ca.crt", 0o664, u, Refuse, "pki/ca.crt has mode 0664"},
		{"the certificate writable by all", "ca.crt", 0o646, u, Refuse, "pki/ca.crt has mode 0646"},
		{"the fingerprint writable by all", "ca.fingerprint", 0o666, u, Refuse, "pki/ca.fingerprint has mode 0666"},
		{"the certificate at 0640", "ca.crt", 0o640, u, Refuse, "pki/ca.crt has mode 0640"},
		{"the certificate executable", "ca.crt", 0o755, u, Refuse, "pki/ca.crt has mode 0755"},
		{"the certificate owned by root", "ca.crt", 0o644, 0, Refuse, "pki/ca.crt is owned by user id 0"},
		{"the CA's key at 0644", "ca.key", 0o644, u, Refuse, "pki/ca.key has mode 0644"},
		{"the hub's key and chain at 0644", "hub.pem", 0o644, u, Refuse, "pki/hub.pem has mode 0644"},
		{"the same name elsewhere", "old/ca.crt", 0o644, u, Refuse, "pki/old/ca.crt has mode 0644"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, m, _ := doctorEnv()
			dataTree(m)
			m.dir(dir+"old", 0o700, u, u)
			m.file(dir+c.file, "x", c.mode, c.uid, u)
			x := expectState(t, runOK(t, env), IDDataModes, c.state)
			if !strings.Contains(x.Detail, c.contains) {
				t.Errorf("%q lacks %q", x.Detail, c.contains)
			}
		})
	}
}

// The tunnel's directory (plan 0041) is secret; only the proxy's socket, by its exact name, is
// not held to the mode of a plain file.
func TestDoctorTunnelDirectory(t *testing.T) {
	const u = 990
	const dir = "/var/lib/serverdock/run/tunnel"
	tree := func(m *memFS) {
		dataTree(m)
		m.dir(dir, 0o700, u, u)
		m.file(dir+"/config.yml", "c", 0o600, u, u)
		m.file(dir+"/credentials.json", "s", 0o600, u, u)
		m.sock(dir+"/origin.sock", 0o200, u, u)
	}
	for _, c := range []struct {
		name     string
		mutate   func(*memFS)
		state    State
		contains string
	}{
		{"the real shape", func(*memFS) {}, Ok, "entries checked"},
		{"credentials readable by others", func(m *memFS) { m.file(dir+"/credentials.json", "s", 0o644, u, u) }, Refuse, "run/tunnel/credentials.json has mode 0644"},
		{"the directory open", func(m *memFS) { m.dir(dir, 0o755, u, u) }, Refuse, "run/tunnel has mode 0755"},
		{"another socket", func(m *memFS) { m.sock(dir+"/other.sock", 0o600, u, u) }, Refuse, "run/tunnel/other.sock"},
		{"a plain file in the socket's place", func(m *memFS) { m.file(dir+"/origin.sock", "x", 0o644, u, u) }, Refuse, "run/tunnel/origin.sock has mode 0644"},
	} {
		t.Run(c.name, func(t *testing.T) {
			env, m, _ := doctorEnv()
			tree(m)
			c.mutate(m)
			x := expectState(t, runOK(t, env), IDDataModes, c.state)
			if !strings.Contains(x.Detail, c.contains) {
				t.Errorf("%q lacks %q", x.Detail, c.contains)
			}
		})
	}
}
