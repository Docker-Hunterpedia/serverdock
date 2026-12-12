package main

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests of build/install.sh (plan 0009 D2, D4, D12, D22, step 7). The stamped script runs in
// containers as root against a local HTTPS release server; the "serverdock binary" it downloads is a
// signed stand-in that records how it was started.

// shq quotes one word for sh.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func shqAll(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = shq(s)
	}
	return strings.Join(q, " ")
}

// step runs the script as a named step against base, then notes which staging directories are left.
func stepAt(name, base string, args ...string) string {
	return fmt.Sprintf("mkdir -p /out; echo 'STEP %s' >>/out/stub.log\nrun %s sh /in/install.sh --base-url %s %s\nls -d /var/lib/.serverdock-install.* >/out/%s.stages 2>/dev/null\n", name, name, shq(base), shqAll(args), name)
}

func (s *relServer) step(name string, args ...string) string { return stepAt(name, s.base(), args...) }

func (s *relServer) scenario(body string) scenario { return scenario{files: s.files(), body: body} }

func mergeFiles(a, b map[string][]byte) map[string][]byte {
	m := map[string][]byte{}
	for k, v := range a {
		m[k] = v
	}
	for k, v := range b {
		m[k] = v
	}
	return m
}

// hostScenario is a scenario on an installed host (the wrapper, a binary, keys) that also serves a release.
func (s *relServer) hostScenario(h *hostTree, body string) scenario {
	sc := h.scenario(body)
	sc.files = mergeFiles(sc.files, s.files())
	return sc
}

const unitFile = `printf '%s\n[Unit]\nDescription=ServerDock\n' ` + "'" + unitHeader + "'" + ` > /etc/systemd/system/serverdock.service
`

// installedHost lays out a working install of rel: the wrapper, the binary, its manifest pair, the keys, our unit
// and an enabled, active service. It is a complete install unless the test breaks it.
func installedHost(t *testing.T, rel *testRelease) *hostTree {
	h := newHostTree(t)
	h.release(rel)
	h.line("mkdir -p /etc/systemd/system")
	h.line("%s", unitFile)
	h.line("touch /stub/enabled /stub/active")
	return h
}

// segment is the part of the stub's log written while one step ran.
func segment(log, step string) string {
	i := strings.Index(log, "STEP "+step+"\n")
	if i < 0 {
		return ""
	}
	rest := log[i+len("STEP "+step+"\n"):]
	if j := strings.Index(rest, "STEP "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func wantRefused(t *testing.T, r *scenarioResult, step string, contains ...string) {
	t.Helper()
	if r.status(step) == 0 {
		t.Fatalf("%s: the script should have refused, but it succeeded:\n%s", step, r.text(step))
	}
	txt := r.text(step)
	for _, c := range contains {
		if !strings.Contains(txt, c) {
			t.Errorf("%s: the refusal should say %q:\n%s", step, c, txt)
		}
	}
	if st := strings.TrimSpace(r.file(step + ".stages")); st != "" {
		t.Errorf("%s: a staging directory was left behind: %s", step, st)
	}
	if strings.Contains(segment(r.file("stub.log"), step), "INSTALL") {
		t.Errorf("%s: the binary was started to install although the script refused:\n%s", step, segment(r.file("stub.log"), step))
	}
}

func wantInstalled(t *testing.T, r *scenarioResult, step string) {
	t.Helper()
	if r.status(step) != 0 {
		t.Fatalf("%s: the script should have run the installer:\n%s\n%s", step, r.text(step), r.file("stub.log"))
	}
	if !strings.Contains(segment(r.file("stub.log"), step), "INSTALL stage=/var/lib/.serverdock-install.") {
		t.Fatalf("%s: the verified binary was not started to install:\n%s\n%s", step, r.text(step), r.file("stub.log"))
	}
}

const verifyFirstWords = "openssl dgst -sha256 -verify"

func TestScriptRefusesWithoutRoot(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		sc := srv.scenario(srv.step("inst"))
		sc.user = "1000:1000"
		r := sc.run(t, img)
		wantRefused(t, r, "inst", "install.sh: this must run as root")
		if len(srv.requests()) != 0 {
			t.Errorf("nothing may be downloaded without root: %v", srv.requests())
		}
	})
}

func TestScriptRefusesWithoutOpenSSL(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		r := srv.scenario("mv /usr/bin/openssl /usr/bin/openssl.gone\n"+srv.step("inst")).run(t, img)
		wantRefused(t, r, "inst", "apt-get install openssl")
		if len(srv.requests()) != 0 {
			t.Errorf("nothing may be downloaded without openssl: %v", srv.requests())
		}
	})
}

func TestScriptRefusesUnknownFlag(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		bad := [][]string{{"--frobnicate"}, {"--yes=1"}, {"-y"}, {"--version"}, {"--version", "1.2"}, {"--version", "0.1.0\nevil"},
			{"--version", "0.1.0 evil"}, {"--skip-check", "a b"}, {"--skip-check", "../x"}, {"--docker-group", "root;id"}, {"--downgrade-to", "x"},
			{"--base-url", "http://example.com"}, {"--base-url", "ftp://127.0.0.1"}, {"--base-url", "https://user@host"}, {"--base-url", "https://h/a b"},
			{"--base-url", "http://127.0.0.1.evil.com"}, {"extra"}}
		var body strings.Builder
		for i, a := range bad {
			// The base-url cases pass their own --base-url; the others get the real one.
			if len(a) > 0 && a[0] == "--base-url" {
				fmt.Fprintf(&body, "run bad%d sh /in/install.sh %s\n", i, shqAll(a))
			} else {
				body.WriteString(srv.step(fmt.Sprintf("bad%d", i), a...))
			}
		}
		r := srv.scenario(body.String()).run(t, img)
		for i := range bad {
			wantRefused(t, r, fmt.Sprintf("bad%d", i))
		}
		if len(srv.requests()) != 0 {
			t.Errorf("a refused command line must download nothing: %v", srv.requests())
		}
		if !strings.Contains(r.text("bad0"), "unknown option") {
			t.Errorf("the refusal should say what is wrong: %s", r.text("bad0"))
		}
	})
}

func TestScriptArchMapping(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		fakeUname := `mv /usr/bin/uname /usr/bin/uname.real
cat > /usr/bin/uname <<'EOF'
#!/bin/sh
if [ "$1" = -m ]; then cat /stub/machine; else exec /usr/bin/uname.real "$@"; fi
EOF
chmod 0755 /usr/bin/uname
`
		cases := []struct{ machine, want string }{{"x86_64", "amd64"}, {"aarch64", "arm64"}, {"arm64", "arm64"}, {"armv7l", ""}, {"riscv64", ""}, {"i686", ""}, {"", ""}}
		for _, c := range cases {
			srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
			r := srv.scenario(fakeUname+fmt.Sprintf("printf '%%s\\n' %s > /stub/machine\n", shq(c.machine))+srv.step("inst")).run(t, img)
			if c.want == "" {
				wantRefused(t, r, "inst", "unsupported architecture")
				if len(srv.requests()) != 0 {
					t.Errorf("%q: nothing may be downloaded for an unsupported machine: %v", c.machine, srv.requests())
				}
				continue
			}
			wantInstalled(t, r, "inst")
			other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[c.want]
			if !srv.asked("", "serverdock-linux-"+c.want) || srv.asked("", "serverdock-linux-"+other) {
				t.Errorf("machine %s must download serverdock-linux-%s only: %v", c.machine, c.want, srv.requests())
			}
		}
	})
}

// A release served under a prefix whose served files are changed after signing.
func (s *relServer) variant(t *testing.T, prefix string, o releaseOpts, mutate func(r *testRelease)) string {
	t.Helper()
	o.keys = s.main
	rel := newTestRelease(t, o)
	if mutate != nil {
		mutate(rel)
	}
	s.add(prefix, rel)
	return s.baseFor(prefix)
}

func flipByte(b []byte, i int) []byte {
	c := append([]byte(nil), b...)
	c[i] ^= 0x01
	return c
}

func TestScriptRefusesTamperedManifest(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		main := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, main)
		stranger := newTestRelease(t, releaseOpts{}) // another key set: not the one stamped into the script
		bases := map[string]string{
			"flipped-manifest": srv.variant(t, "m", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt", flipByte(r.manifest, len(r.manifest)/2)) }),
			"flipped-sig":      srv.variant(t, "s", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt.sig", flipByte(r.sig, len(r.sig)-2)) }),
			"short-sig":        srv.variant(t, "t", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt.sig", r.sig[:4]) }),
			"empty-sig":        srv.variant(t, "e", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt.sig", nil) }),
			"another-key":      srv.variant(t, "k", releaseOpts{sign: &stranger.key}, nil),
		}
		var body strings.Builder
		for name, base := range bases {
			body.WriteString(stepAt(name, base))
		}
		r := srv.scenario(body.String()).run(t, img)
		for name := range bases {
			wantRefused(t, r, name, "Nothing was changed", verifyFirstWords)
		}
		for _, p := range []string{"m", "s", "t", "e", "k"} {
			if srv.asked(p, "serverdock-linux-amd64") || srv.asked(p, "serverdock-linux-arm64") {
				t.Errorf("%s: a binary was downloaded although the manifest did not verify", p)
			}
		}
		if strings.Contains(r.text("another-key"), "key ") && strings.Contains(r.text("another-key"), "signature is valid") {
			t.Errorf("a manifest of another key must not be called valid")
		}
	})
}

func TestScriptRefusesTamperedManifestWrongArch(t *testing.T) {
	// The first name in the plan's list is TestScriptRefusesTamperedManifest…WrongArch: a signed manifest that has
	// no build for this machine, or whose line names the wrong architecture, is refused.
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		arch, other := hostArch(), map[string]string{"amd64": "arm64", "arm64": "amd64"}[hostArch()]
		drop := srv.variant(t, "drop", releaseOpts{rawManif: func(m []byte) []byte {
			return []byte(regexp.MustCompile(`(?m)^file serverdock-linux-`+arch+` .*\n`).ReplaceAllString(string(m), ""))
		}}, nil)
		swap := srv.variant(t, "swap", releaseOpts{rawManif: func(m []byte) []byte {
			return []byte(strings.Replace(string(m), "serverdock-linux-"+arch+" linux "+arch, "serverdock-linux-"+arch+" linux "+other, 1))
		}}, nil)
		r := srv.scenario(stepAt("drop", drop)+stepAt("swap", swap)).run(t, img)
		wantRefused(t, r, "drop", "no build for linux "+arch)
		wantRefused(t, r, "swap", "format")
		if srv.asked("drop", "serverdock-linux-"+arch) || srv.asked("swap", "serverdock-linux-"+arch) {
			t.Error("a binary was downloaded for a manifest that does not name it correctly")
		}
	})
}

func TestScriptRefusesTamperedManifestOlder(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{version: "0.1.0", floor: "0.1.0"}))
		old := srv.variant(t, "old", releaseOpts{version: "0.0.9", floor: "0.0.1"}, nil)
		newer := newTestRelease(t, releaseOpts{version: "0.2.0", floor: "0.1.0", keys: srv.main})
		srv.add("asked", newer, "0.1.0")
		r := srv.scenario(stepAt("older", old)+
			stepAt("older-allowed", old, "--allow-below-floor")+
			// A signed 0.2.0 manifest served where 0.1.0 was asked for must not be taken for it.
			stepAt("mismatch", srv.baseFor("asked"), "--version", "0.1.0")).run(t, img)
		wantRefused(t, r, "older", "below the security floor 0.1.0", verifyFirstWords)
		wantRefused(t, r, "mismatch", "you asked for version 0.1.0", verifyFirstWords)
		if r.status("older-allowed") != 0 {
			t.Fatalf("--allow-below-floor must accept it: %s", r.text("older-allowed"))
		}
		if !strings.Contains(r.file("stub.log"), "--allow-below-floor") {
			t.Errorf("the flag must reach the installer, which records it:\n%s", r.file("stub.log"))
		}
	})
}

func TestScriptRefusesTamperedManifestWrongHash(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		name := "serverdock-linux-" + hostArch()
		flip := srv.variant(t, "flip", releaseOpts{}, func(r *testRelease) { b := r.read(name); r.write(name, flipByte(b, len(b)/2)) })
		short := srv.variant(t, "short", releaseOpts{}, func(r *testRelease) { b := r.read(name); r.write(name, b[:len(b)-1]) })
		long := srv.variant(t, "long", releaseOpts{}, func(r *testRelease) { r.write(name, append(r.read(name), '#')) })
		r := srv.scenario(stepAt("flip", flip)+stepAt("short", short)+stepAt("long", long)).run(t, img)
		wantRefused(t, r, "flip", "does not match the SHA-256")
		wantRefused(t, r, "short", "")
		wantRefused(t, r, "long", "")
	})
}

func TestScriptRefusesTamperedManifestUnexpectedFileName(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		edit := func(old, new string) releaseOpts {
			return releaseOpts{rawManif: func(m []byte) []byte {
				if !strings.Contains(string(m), old) {
					t.Fatalf("manifest has no %q", old)
				}
				return []byte(strings.Replace(string(m), old, new, 1))
			}}
		}
		cases := map[string]releaseOpts{
			"dotdot":   edit("file install.sh any any", "file ../install.sh any any"),
			"dot":      edit("file install.sh any any", "file .install.sh any any"),
			"other":    edit("file install.sh any any", "file evil.sh any any"),
			"slash":    edit("file docker.asc any any", "file /docker.asc any any"),
			"keyword":  edit("floor 0.1.0\n", "floor 0.1.0\nsbom x\n"),
			"upper":    edit("file docker.asc any any", "file Docker.asc any any"),
			"dblspace": edit("floor 0.1.0\n", "floor  0.1.0\n"),
			"tab":      edit("floor 0.1.0\n", "floor\t0.1.0\n"),
			"cr":       edit("floor 0.1.0\n", "floor 0.1.0\r\n"),
			"header":   edit("serverdock-release-manifest 1", "serverdock-release-manifest 2"),
		}
		var body strings.Builder
		for n, o := range cases {
			body.WriteString(stepAt(n, srv.variant(t, n, o, nil)))
		}
		r := srv.scenario(body.String()).run(t, img)
		for n := range cases {
			wantRefused(t, r, n, "format")
			if srv.asked(n, "serverdock-linux-"+hostArch()) {
				t.Errorf("%s: a binary was downloaded for a manifest that is not in the strict format", n)
			}
		}
	})
}

func TestScriptPointsToUpgradeWhenInstalled(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		r := srv.hostScenario(h, srv.step("complete")+srv.step("complete-reinstall", "--reinstall")+
			// An incomplete install continues as a repair: not active, a pending event, a unit that is not ours.
			"rm /stub/active\n"+srv.step("inactive")+"touch /stub/active\n"+
			"printf '{\"format\":1,\"events\":[{\"id\":\"00000000000000000000000000000001\",\"kind\":\"upgrade\",\"from\":\"0.0.9\",\"to\":\"0.1.0\"}]}' > /var/lib/serverdock/lifecycle.json\n"+srv.step("pending")+"rm /var/lib/serverdock/lifecycle.json\n"+
			"rm /stub/enabled\n"+srv.step("disabled")+"touch /stub/enabled\n"+
			"echo '[Unit]' > /etc/systemd/system/serverdock.service\n"+srv.step("foreign-unit")).run(t, img)
		wantRefused(t, r, "complete", "sudo serverdock upgrade", "is installed and complete", verifyFirstWords)
		wantRefused(t, r, "complete-reinstall", "sudo serverdock upgrade --reinstall", verifyFirstWords)
		for _, n := range []string{"inactive", "pending", "disabled", "foreign-unit"} {
			if r.status(n) != 0 || !strings.Contains(r.text(n), "not complete") && n != "foreign-unit" {
				t.Errorf("%s: an incomplete install must continue as a repair: %d %s", n, r.status(n), r.text(n))
			}
		}
		if got := strings.Count(r.file("stub.log"), "INSTALL stage="); got != 4 {
			t.Errorf("the four incomplete installs must reach the installer, %d did", got)
		}
	})
}

func TestScriptReinstallOnlyWhenWrapperFailsOrNoBinary(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		h.files["tampered"] = []byte("#!/bin/sh\necho tampered\n")
		B := "/var/lib/serverdock/bin/serverdock"
		r := srv.hostScenario(h, srv.step("working", "--reinstall")+
			"cp /in/tampered "+B+"; rm -rf /var/lib/serverdock-cli/cache\n"+srv.step("tampered-binary", "--reinstall")+
			"rm "+B+"; rm -rf /var/lib/serverdock-cli/cache\n"+srv.step("no-binary", "--reinstall")+
			"rm -f /usr/local/bin/serverdock\n"+srv.step("no-wrapper", "--reinstall")).run(t, img)
		wantRefused(t, r, "working", "install.sh will not reinstall", "serverdock upgrade --reinstall")
		for _, n := range []string{"tampered-binary", "no-binary", "no-wrapper"} {
			if r.status(n) != 0 {
				t.Errorf("%s: --reinstall must be accepted when the wrapper's check fails or no binary is left: %s", n, r.text(n))
			}
		}
		log := r.file("stub.log")
		if got := strings.Count(log, "--reinstall"); got < 3*2 {
			t.Errorf("--reinstall must be passed on to the installer (check and install, three runs): %d\n%s", got, log)
		}
	})
}

func TestScriptNeverExecsDataBinDirectly(t *testing.T) {
	script := readRepoFile(t, "build/install.sh")
	for _, bad := range []string{"/var/lib/serverdock/bin", "$DATA/bin", "DATA/bin/serverdock"} {
		if strings.Contains(string(script), bad) {
			t.Errorf("install.sh names %s: root must run the installed binary only through the wrapper", bad)
		}
	}
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		// The service is not running, so the script verifies with the installed binary and continues as a repair.
		r := srv.hostScenario(h, "rm /stub/active\n"+srv.step("repair")).run(t, img)
		wantInstalled(t, r, "repair")
		log := r.file("stub.log")
		var wrapped, staged int
		for _, self := range logValues(log, "SELF") {
			switch {
			case self == "/var/lib/serverdock/bin/serverdock":
				t.Fatalf("root ran DATA/bin/serverdock directly:\n%s", log)
			case strings.HasPrefix(self, cacheDir+"/cache/"):
				wrapped++
			case strings.HasPrefix(self, "/var/lib/.serverdock-install."):
				staged++
			default:
				t.Errorf("unexpected program path %s", self)
			}
		}
		if wrapped < 2 || staged < 2 {
			t.Errorf("want the wrapper's verified copy for version and verify-manifest (%d) and the staged binary for check and install (%d):\n%s", wrapped, staged, log)
		}
		if !strings.Contains(log, "ARGV verify-manifest --manifest") {
			t.Errorf("a usable installed binary must verify the manifest too:\n%s", log)
		}
	})
}

func TestScriptInstalledVerifierMustAlsoPass(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		r := srv.hostScenario(h, "rm /stub/active\necho 1 > /stub/verify-rc\n"+srv.step("refused")).run(t, img)
		wantRefused(t, r, "refused", "the installed ServerDock does not accept this release")
		if srv.asked("", "serverdock-linux-"+hostArch()) {
			t.Error("the binary must not be downloaded when the installed verifier refuses")
		}
	})
}

func TestScriptCurlCapsAndNoRedirectToHTTP(t *testing.T) {
	// Static: the one curl call carries the protocol limits and a size cap.
	script := string(readRepoFile(t, "build/install.sh"))
	if n := strings.Count(script, "\tcurl --proto \"$PROTO\""); n != 1 || !strings.Contains(script, `--proto-redir '=https'`) || !strings.Contains(script, `--max-filesize "$3"`) {
		t.Error("every download must go through fetch(): curl with --proto, --proto-redir '=https' and --max-filesize")
	}
	if len(regexp.MustCompile(`(?m)^\s*curl `).FindAllString(script, -1)) != 1 {
		t.Error("a curl call outside fetch()")
	}
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		bigm := srv.variant(t, "bigm", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt", append(r.manifest, make([]byte, 16385)...)) })
		bigs := srv.variant(t, "bigs", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt.sig", append(r.sig, make([]byte, 20)...)) })
		bigb := srv.variant(t, "bigb", releaseOpts{}, func(r *testRelease) {
			r.write("serverdock-linux-"+hostArch(), append(r.read("serverdock-linux-"+hostArch()), make([]byte, 100000)...))
		})
		// An endless download with no Content-Length: curl must stop at the cap, not at the end of the world.
		endless := srv.variant(t, "endless", releaseOpts{}, nil)
		var sent atomic.Int64
		srv.handle("/endless/latest/download/serverdock-linux-"+hostArch(), func(w http.ResponseWriter, r *http.Request) {
			chunk := make([]byte, 32<<10)
			for i := 0; i < 2048; i++ { // up to 64 MiB
				n, err := w.Write(chunk)
				sent.Add(int64(n))
				if err != nil {
					return
				}
				w.(http.Flusher).Flush()
			}
		})
		// A redirect from https to plain http, to a server that would serve the file.
		var plainHits atomic.Int64
		plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			plainHits.Add(1)
			b, _ := os.ReadFile(srv.main.dir + "/serverdock-release.txt")
			w.Write(b)
		}))
		t.Cleanup(plain.Close)
		redir := srv.variant(t, "redir", releaseOpts{}, nil)
		srv.handle("/redir/latest/download/serverdock-release.txt", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/serverdock-release.txt", http.StatusFound)
		})
		// A redirect to another https path is what GitHub does for assets, and is followed.
		hop := srv.variant(t, "hop", releaseOpts{}, nil)
		srv.handle("/hop/latest/download/serverdock-linux-"+hostArch(), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/hop/real/"+hostArch(), http.StatusFound)
		})
		srv.handle("/hop/real/"+hostArch(), func(w http.ResponseWriter, r *http.Request) {
			b, _ := os.ReadFile(srv.rels["hop"].rel.dir + "/serverdock-linux-" + hostArch())
			w.Write(b)
		})
		// A loopback http base is allowed.
		httpBase := httptest.NewServer(http.HandlerFunc(srv.serve))
		t.Cleanup(httpBase.Close)
		r := srv.scenario(stepAt("bigm", bigm)+stepAt("bigs", bigs)+stepAt("bigb", bigb)+stepAt("endless", endless)+
			stepAt("redir", redir)+stepAt("hop", hop)+stepAt("http", httpBase.URL)).run(t, img)
		for _, n := range []string{"bigm", "bigs", "bigb", "endless", "redir"} {
			wantRefused(t, r, n)
		}
		if got := sent.Load(); got > 8<<20 {
			t.Errorf("an endless download was read for %d bytes before curl stopped", got)
		}
		if plainHits.Load() != 0 {
			t.Errorf("a redirect from https to http was followed (%d requests)", plainHits.Load())
		}
		if r.status("hop") != 0 {
			t.Errorf("a redirect to another https path must be followed: %s", r.text("hop"))
		}
		if r.status("http") != 0 {
			t.Errorf("a loopback http --base-url is allowed: %s", r.text("http"))
		}
	})
}

func TestScriptFloorFromItsOwnStamp(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		// The release's manifest floor is 0.0.1, the version 0.1.0. A script stamped with floor 0.2.0 refuses it:
		// the script's own constant decides, not the manifest's floor line and not an installed binary.
		rel := newTestRelease(t, releaseOpts{version: "0.1.0", floor: "0.0.1"})
		srv := newRelServer(t, rel)
		strict := srv.files()
		strict["install.sh"] = stampWith(t, rel.key, rel.key2, "0.2.0")
		lenient := srv.files()
		lenient["install.sh"] = stampWith(t, rel.key, rel.key2, "0.0.1")
		r := scenario{files: mergeFiles(strict, map[string][]byte{"strict.sh": strict["install.sh"], "lenient.sh": lenient["install.sh"]}), body: "" +
			"run strict sh /in/strict.sh --base-url " + shq(srv.base()) + "\n" +
			"run strict-allowed sh /in/strict.sh --base-url " + shq(srv.base()) + " --allow-below-floor\n" +
			"run lenient sh /in/lenient.sh --base-url " + shq(srv.base()) + "\n"}.run(t, img)
		if r.status("strict") == 0 || !strings.Contains(r.text("strict"), "below the security floor 0.2.0") {
			t.Fatalf("the script's own floor must refuse 0.1.0: %d %s", r.status("strict"), r.text("strict"))
		}
		if r.status("strict-allowed") != 0 || r.status("lenient") != 0 {
			t.Fatalf("--allow-below-floor and a lower stamp must accept it: %s %s", r.text("strict-allowed"), r.text("lenient"))
		}
	})
}

func TestRefusalsShowVerifyFirstForm(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		flipped := srv.variant(t, "flip", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt", flipByte(r.manifest, 10)) })
		old := srv.variant(t, "old", releaseOpts{version: "0.0.9", floor: "0.0.1"}, nil)
		r := srv.hostScenario(h, srv.step("complete")+srv.step("reinstall", "--reinstall")+stepAt("tampered", flipped)+stepAt("below", old)+
			stepAt("missing", srv.baseFor("nothing-here"))).run(t, img)
		for _, n := range []string{"complete", "reinstall", "tampered", "below", "missing"} {
			wantRefused(t, r, n, verifyFirstWords, "serverdock-release.txt.sig", "SECURITY.md", "Nothing was changed")
		}
	})
}

var stagePath = regexp.MustCompile(`^/var/lib/\.serverdock-install\.[A-Za-z0-9]{6}$`)

func TestScriptStagesUnderVarLibAndCleansUp(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		flipped := srv.variant(t, "flip", releaseOpts{}, func(r *testRelease) { r.write("serverdock-release.txt", flipByte(r.manifest, 10)) })
		slow := srv.variant(t, "slow", releaseOpts{}, nil)
		started := make(chan struct{}, 4)
		srv.handle("/slow/latest/download/serverdock-linux-"+hostArch(), func(w http.ResponseWriter, r *http.Request) {
			started <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-time.After(60 * time.Second):
			}
		})
		// /tmp and TMPDIR are unusable: the script must not depend on them (it is often noexec).
		r := srv.scenario(`export TMPDIR=/does/not/exist
chmod 0555 /tmp
`+srv.step("ok", "--yes")+stepAt("tampered", flipped)+
			// Ctrl-C reaches the whole foreground process group: here a new session stands for it.
			`setsid sh /in/install.sh --base-url `+shq(slow)+` >/out/slow.out 2>&1 &
pid=$!
n=0; while [ ! -f /out/slow.seen ] && [ $n -lt 150 ]; do
  if ls -d /var/lib/.serverdock-install.* >/dev/null 2>&1 && grep -q 'serverdock-linux' /out/slow.out; then touch /out/slow.seen; fi
  sleep 0.1; n=$((n + 1))
done
ls -d /var/lib/.serverdock-install.* > /out/slow.during 2>/dev/null
kill -TERM -$pid
n=0; while kill -0 $pid 2>/dev/null && [ $n -lt 100 ]; do sleep 0.1; n=$((n + 1)); done
ls -d /var/lib/.serverdock-install.* > /out/slow.after 2>/dev/null
`).run(t, img)
		wantInstalled(t, r, "ok")
		log := r.file("stub.log")
		stage := logValues(log, "INSTALL")[0]
		stage = strings.TrimPrefix(stage, "stage=")
		if !stagePath.MatchString(stage) {
			t.Errorf("the staging directory must be /var/lib/.serverdock-install.XXXXXX, got %q", stage)
		}
		if got := logValues(log, "STAGEINFO"); len(got) != 1 || got[0] != "0:700" {
			t.Errorf("the staging directory must be root-owned 0700: %v", got)
		}
		if ls := logValues(log, "STAGELS")[0]; !strings.Contains(ls, "serverdock ") || !strings.Contains(ls, "serverdock-release.txt ") || !strings.Contains(ls, "serverdock-release.txt.sig") {
			t.Errorf("the stage must hold the verified binary, manifest and signature: %q", ls)
		}
		wantRefused(t, r, "tampered")
		if strings.TrimSpace(r.file("slow.during")) == "" {
			t.Errorf("the slow download never had a staging directory:\n%s", r.file("slow.out"))
		}
		if strings.TrimSpace(r.file("slow.after")) != "" {
			t.Errorf("a signal must remove the staging directory: %s", r.file("slow.after"))
		}
	})
}

func TestScriptCutOffDownloadRunsNothing(t *testing.T) {
	script := readRepoFile(t, "build/install.sh")
	if !strings.HasSuffix(string(script), "\nmain \"$@\" END-OF-INSTALL-SH\n") {
		t.Fatal("the last line of install.sh must be the one call to main, with the end mark")
	}
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		r := scenario{files: mergeFiles(srv.files(), nil), body: `
mv /usr/bin/curl /usr/bin/curl.real
printf '#!/bin/sh\ntouch /out/curl-called\n' > /usr/bin/curl; chmod 0755 /usr/bin/curl
size=$(wc -c < /in/install.sh)
cut_at() { head -c "$1" /in/install.sh > /cut.sh; cat /cut.sh | sh -s -- --yes --base-url https://127.0.0.1:1 >/dev/null 2>&1; if [ -e /out/curl-called ]; then echo "$1" >>/out/cut.bad; rm -f /out/curl-called; fi; }
off=0
while [ "$off" -lt "$((size - 1))" ]; do cut_at "$off"; off=$((off + 7)); done
off=$((size - 400)); while [ "$off" -lt "$((size - 1))" ]; do cut_at "$off"; off=$((off + 1)); done
ls /out > /out/cut.listing
ls -d /var/lib/.serverdock-install.* /var/lib/serverdock /etc/serverdock 2>/dev/null > /out/cut.leftovers
# the control: the whole script does run main (the stub curl is the first thing it needs)
cat /in/install.sh | sh -s -- --yes --base-url https://127.0.0.1:1 >/out/full.out 2>&1
echo $? > /out/full.rc
ls /out > /out/full.listing
`}.run(t, img)
		if r.status("full") != 0 && !strings.Contains(r.file("full.listing"), "curl-called") {
			t.Fatalf("the control run never reached the first download:\n%s", r.file("full.out"))
		}
		if r.has("cut.bad") {
			t.Errorf("a cut-off copy of the script ran a download (cut at byte offsets %s)", strings.Fields(r.file("cut.bad")))
		}
		if strings.TrimSpace(r.file("cut.leftovers")) != "" {
			t.Errorf("a cut-off copy left files: %s", r.file("cut.leftovers"))
		}
	})
}

func TestScriptFlagsThroughPipe(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		r := srv.scenario(`mkdir -p /out; echo 'STEP piped' >>/out/stub.log
run piped sh -c 'cat /in/install.sh | sh -s -- --base-url `+srv.base()+` --version 0.1.0 --yes --skip-check os --skip-check disk --docker-group dockerx --allow-below-floor --downgrade-to 0.0.9 --reinstall'
ls -d /var/lib/.serverdock-install.* >/out/piped.stages 2>/dev/null
`).run(t, img)
		wantInstalled(t, r, "piped")
		args := logValues(r.file("stub.log"), "ARGV")
		forward := "--yes --skip-check os --skip-check disk --docker-group dockerx --allow-below-floor --downgrade-to 0.0.9 --reinstall"
		if len(args) != 2 || args[0] != "install --check "+forward {
			t.Fatalf("flags must reach `install --check` in order, and not --version or --base-url: %v", args)
		}
		if !regexp.MustCompile(`^install --stage /var/lib/\.serverdock-install\.\w{6} --manifest \S+/serverdock-release\.txt --sig \S+/serverdock-release\.txt\.sig ` + regexp.QuoteMeta(forward) + `$`).MatchString(args[1]) {
			t.Fatalf("flags must reach `install`: %q", args[1])
		}
		if got := logValues(r.file("stub.log"), "STDIN"); len(got) != 1 || got[0] != "/dev/null" {
			t.Errorf("the installer must not inherit the pipe that carries the script: %v", got)
		}
		if !srv.asked("", "serverdock-linux-"+hostArch()) || !strings.Contains(strings.Join(srv.requests(), " "), "/download/v0.1.0/") {
			t.Errorf("--version must pick the release URL: %v", srv.requests())
		}
	})
}

func TestScriptDockerOfferDefaultsNo(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		answer := func(name, ans string) string {
			return fmt.Sprintf("echo 'STEP %s' >>/out/stub.log\nrm -f /etc/apt/keyrings/docker.asc /etc/apt/sources.list.d/docker.sources\nrun %s sh -c %s\n",
				name, name, shq("printf "+shq(ans)+" | script -qec "+shq("sh /in/install.sh --base-url "+srv.base())+" /dev/null"))
		}
		r := srv.scenario("echo 10 > /stub/check-rc\n"+
			srv.step("notty")+
			answer("empty", "\\n")+answer("no", "n\\n")+answer("other", "maybe\\n")+"cp /out/apt.log /out/apt.before 2>/dev/null; rm -f /out/apt.log\n"+
			answer("yes", "y\\n")).run(t, img)
		wantRefused(t, r, "notty", "--install-docker", "Nothing was installed")
		for _, n := range []string{"empty", "no", "other"} {
			if r.status(n) == 0 || !strings.Contains(r.text(n), "Install Docker Engine now from Docker's own apt repository (docker-ce, containerd.io and the buildx and compose plugins; usually 1 to 2 minutes)?") {
				t.Errorf("%s: the offer must be shown and declined: %d %s", n, r.status(n), r.text(n))
			}
		}
		if r.has("apt.before") {
			t.Errorf("Docker was installed although the answer was not yes:\n%s", r.file("apt.before"))
		}
		if r.status("yes") != 0 || !strings.Contains(r.file("apt.log"), "apt-get install -y docker-ce") {
			t.Errorf("an answer of y must install Docker: %d %s\n%s", r.status("yes"), r.text("yes"), r.file("apt.log"))
		}
	})
}

func TestScriptWritesShippedDockerKeyBytes(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		bad := srv.variant(t, "bad", releaseOpts{}, func(r *testRelease) { r.write("docker.asc", flipByte(r.read("docker.asc"), 100)) })
		shipped := rel.read("docker.asc")
		r := srv.scenario("echo 10 > /stub/check-rc\n"+
			stepAt("tampered", bad, "--install-docker")+
			srv.step("ok", "--install-docker")+
			"stat -c '%a %u' /etc/apt/keyrings/docker.asc > /out/keymode\ncmp /etc/apt/keyrings/docker.asc /in/shipped.asc && echo same > /out/keysame\ncp /etc/apt/sources.list.d/docker.sources /out/docker.sources\n").
			withFile("shipped.asc", shipped).run(t, img)
		wantRefused(t, r, "tampered", "docker.asc")
		if strings.TrimSpace(r.file("keysame")) != "same" || strings.TrimSpace(r.file("keymode")) != "644 0" {
			t.Errorf("the key file must be the shipped bytes, 0644, root: %q %q", r.file("keysame"), r.file("keymode"))
		}
		if strings.Contains(r.file("apt.log"), "tampered") || strings.Count(r.file("apt.log"), "apt-get update") != 1 {
			t.Errorf("apt must run once, for the verified key only:\n%s", r.file("apt.log"))
		}
		want := "Types: deb\nURIs: https://download.docker.com/linux/"
		src := r.file("docker.sources")
		if !strings.HasPrefix(src, want) || !strings.Contains(src, "Signed-By: /etc/apt/keyrings/docker.asc\n") || !strings.Contains(src, "Components: stable\n") {
			t.Errorf("unexpected apt source:\n%s", src)
		}
		if !strings.Contains(r.file("apt.log"), "apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin") {
			t.Errorf("unexpected apt calls:\n%s", r.file("apt.log"))
		}
	})
}

func TestScriptDockerCodenameAndArchAllowlist(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		type c struct {
			id, code string
			ok       bool
		}
		cases := []c{{"debian", "bookworm", true}, {"debian", "trixie", true}, {"ubuntu", "jammy", true}, {"ubuntu", "noble", true}, {"ubuntu", "resolute", true},
			{"debian", "noble", false}, {"ubuntu", "bookworm", false}, {"debian", "bullseye", false}, {"debian", "sid", false}, {"ubuntu", "focal", false},
			{"kali", "kali-rolling", false}, {"debian", "", false}, {"debian", "trixie; touch /pwned", false}, {"debian", "$(touch /pwned)", false}, {"debian", "../x", false}}
		var body strings.Builder
		body.WriteString("echo 10 > /stub/check-rc\ncp /etc/os-release /etc/os-release.real\n")
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		for i, k := range cases {
			fmt.Fprintf(&body, "rm -f /etc/apt/keyrings/docker.asc /etc/apt/sources.list.d/docker.sources /out/apt.log\nprintf 'ID=%%s\\nVERSION_CODENAME=%%s\\n' %s %s > /etc/os-release\n", shq(k.id), shq(k.code))
			body.WriteString(srv.step(fmt.Sprintf("c%d", i), "--install-docker"))
			fmt.Fprintf(&body, "cp /etc/apt/sources.list.d/docker.sources /out/c%d.sources 2>/dev/null; cp /out/apt.log /out/c%d.apt 2>/dev/null\n", i, i)
		}
		body.WriteString("test ! -e /pwned && echo clean > /out/pwned\n")
		r := srv.scenario(body.String()).run(t, img)
		for i, k := range cases {
			n := fmt.Sprintf("c%d", i)
			if k.ok {
				src := r.file(n + ".sources")
				if r.status(n) != 0 || !strings.Contains(src, "URIs: https://download.docker.com/linux/"+k.id+"\n") || !strings.Contains(src, "Suites: "+k.code+"\n") ||
					!strings.Contains(src, "Architectures: "+hostArch()+"\n") {
					t.Errorf("%s %s must be accepted: %s\n%s", k.id, k.code, r.text(n), src)
				}
				continue
			}
			if r.status(n) == 0 || r.has(n+".apt") || r.has(n+".sources") {
				t.Errorf("%s %q must be refused and apt must not run: %d %s", k.id, k.code, r.status(n), r.text(n))
			}
		}
		if strings.TrimSpace(r.file("pwned")) != "clean" {
			t.Error("a codename ran as a command")
		}
	})
}

func TestScriptYesNeedsInstallDocker(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		r := srv.scenario("echo 10 > /stub/check-rc\n"+
			srv.step("yes-only", "--yes")+
			// --yes does not answer the question for a person at a terminal either.
			`run yes-tty sh -c 'printf "\n" | script -qec "sh /in/install.sh --base-url `+srv.base()+` --yes" /dev/null'
`+"cp /out/apt.log /out/apt.before 2>/dev/null\n"+
			srv.step("both", "--yes", "--install-docker")).run(t, img)
		wantRefused(t, r, "yes-only", "--install-docker")
		if r.status("yes-tty") == 0 || r.has("apt.before") {
			t.Errorf("--yes alone must not install Docker: %d\n%s", r.status("yes-tty"), r.file("apt.before"))
		}
		if r.status("both") != 0 || !strings.Contains(r.file("apt.log"), "docker-ce") {
			t.Errorf("--yes --install-docker installs unattended: %s\n%s", r.text("both"), r.file("apt.log"))
		}
	})
}

func TestScriptAndGoAgreeOnFreshShellHalf(t *testing.T) {
	// The shared fixture of plan 0009 (TestScriptAndGoAgreeOnFresh is its Go half, in install_test.go): the shell
	// half runs the script on a host built from each row and reads the state it prints.
	f, err := os.Open("testdata/fresh/cases.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type row struct{ name, unit, data, user, expect string }
	var rows []row
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		c := strings.Fields(line)
		if len(c) != 5 {
			t.Fatalf("bad fixture line %q", line)
		}
		rows = append(rows, row{c[0], c[1], c[2], c[3], c[4]})
	}
	if len(rows) != 8 {
		t.Fatalf("the fixture has %d cases, want all 8", len(rows))
	}
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		var body strings.Builder
		for _, r := range rows {
			body.WriteString("rm -rf /etc/systemd/system/serverdock.service /var/lib/serverdock\nuserdel serverdock 2>/dev/null; mkdir -p /etc/systemd/system\n")
			if r.unit == "yes" {
				body.WriteString("echo x > /etc/systemd/system/serverdock.service\n")
			}
			if r.data == "yes" {
				body.WriteString("mkdir -p /var/lib/serverdock\n")
			}
			if r.user == "yes" {
				body.WriteString("useradd --system --no-create-home --home-dir /var/lib/serverdock --shell /usr/sbin/nologin serverdock\n")
			}
			body.WriteString(srv.step(r.name))
		}
		res := srv.scenario(body.String()).run(t, img)
		for _, r := range rows {
			want := "Host state: fresh"
			if r.expect == "not-fresh" {
				want = "Host state: not fresh"
			}
			out := res.text(r.name)
			if !strings.Contains(out, want) || (r.expect == "fresh" && strings.Contains(out, "Host state: not fresh")) {
				t.Errorf("%s: the fixture says %s, the script printed:\n%s", r.name, r.expect, out)
			}
		}
	})
}

func TestScriptRefusesUnstampedCopy(t *testing.T) {
	// The committed script holds placeholders, not keys: run as it is, it refuses before it does anything.
	sh := requireTool(t, "sh")
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/install.sh", readRepoFile(t, "build/install.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := runCmd(t, sh, dir+"/install.sh", "--yes")
	if err == nil || !strings.Contains(out, "was not stamped") {
		t.Fatalf("an unstamped install.sh must refuse to run: %v\n%s", err, out)
	}
}

func TestScriptIgnoresRetiredKeys(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		next := srv.variant(t, "next", releaseOpts{sign: &rel.key2}, nil)
		id1, id2 := keyIDOf(t, rel.key), keyIDOf(t, rel.key2)
		r := srv.scenario("mkdir -p /etc/serverdock/keys\nprintf '%s\\n' "+id1+" > /etc/serverdock/keys/retired\n"+
			srv.step("retired")+stepAt("next-key", next)).run(t, img)
		wantRefused(t, r, "retired", "signature does not match")
		if r.status("next-key") != 0 || !strings.Contains(r.text("next-key"), "(key "+id2+")") {
			t.Errorf("the other key must still verify: %s", r.text("next-key"))
		}
	})
}

const dockerFilesText = "/etc/apt/keyrings/docker.asc, /etc/apt/sources.list.d/docker.sources"

func TestScriptSaysSoWhenDockerWasInstalledButTheCheckStillRefuses(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		// The first check says Docker is missing (10); after Docker is installed the check refuses for another reason.
		r := srv.scenario("echo 10 > /stub/check-rc\necho 1 > /stub/check-rc-after-docker\n"+srv.step("inst", "--install-docker")).run(t, img)
		wantRefused(t, r, "inst", "ServerDock was not installed. Docker Engine was installed from Docker's apt repository ("+dockerFilesText+").")
		if strings.Contains(r.text("inst"), "Nothing was installed") {
			t.Errorf("Docker was installed, so \"Nothing was installed\" is false:\n%s", r.text("inst"))
		}
		if !strings.Contains(r.file("apt.log"), "apt-get install -y docker-ce") {
			t.Errorf("the scenario did not install Docker:\n%s", r.file("apt.log"))
		}
	})
}

func TestScriptNamesTheDockerFilesWhenAptFails(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		r := srv.scenario("echo 10 > /stub/check-rc\necho 100 > /stub/apt-rc\n"+srv.step("inst", "--install-docker")+
			"ls /etc/apt/keyrings/docker.asc /etc/apt/sources.list.d/docker.sources > /out/left 2>&1\n").run(t, img)
		wantRefused(t, r, "inst", "ServerDock was not installed", dockerFilesText, "left in place")
		if strings.Contains(r.text("inst"), "Nothing was installed") {
			t.Errorf("files were written, so \"Nothing was installed\" is false:\n%s", r.text("inst"))
		}
		if strings.Contains(r.file("left"), "No such file") {
			t.Errorf("the files the message says are left in place are gone:\n%s", r.file("left"))
		}
	})
}

func TestScriptNeverReplacesAnOlderDocker(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		// Exit 10 with a Docker present means it is older than 25 (for example Debian's docker.io 20.10).
		older := "echo 10 > /stub/check-rc\nprintf '#!/bin/sh\\nexit 0\\n' > /usr/bin/docker; chmod 0755 /usr/bin/docker\n"
		r := srv.scenario(older+srv.step("flag", "--install-docker")+srv.step("plain")+
			`run tty sh -c 'printf "y\n" | script -qec "sh /in/install.sh --base-url `+srv.base()+`" /dev/null'
`+"rm /usr/bin/docker\n"+srv.step("none", "--install-docker")).run(t, img)
		for _, n := range []string{"flag", "plain"} {
			wantRefused(t, r, n, "older than 25", "remove the distribution's", "--install-docker", "docs/install.md", "Nothing was changed")
		}
		if r.status("tty") == 0 || strings.Contains(r.text("tty"), "Install Docker Engine") {
			t.Errorf("an older Docker must never be offered a replacement: %d %s", r.status("tty"), r.text("tty"))
		}
		// With no Docker at all, --install-docker installs it, and only then.
		if r.status("none") != 0 || strings.Count(r.file("apt.log"), "apt-get install -y docker-ce") != 1 {
			t.Errorf("with no Docker installed, --install-docker must install it once: %d %s\n%s", r.status("none"), r.text("none"), r.file("apt.log"))
		}
	})
}

func TestScriptDoesNotHangOnAFileTheServiceUserControls(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		L := "/var/lib/serverdock/lifecycle.json"
		sc := srv.hostScenario(h, "mkfifo "+L+"\n"+stepAt("fifo", srv.base())+"rm -f "+L+"\n"+
			"ln -s /dev/zero "+L+"\n"+stepAt("zero", srv.base())+"rm -f "+L+"\n"+
			// A stuck systemctl must not hang it either.
			"printf '#!/bin/sh\\nexec sleep 300\\n' > /usr/bin/systemctl\n"+stepAt("systemctl", srv.base()))
		sc.timeout = 100 * time.Second
		r := sc.run(t, img)
		for _, n := range []string{"fifo", "zero", "systemctl"} {
			if r.status(n) != 0 || !strings.Contains(r.text(n), "not complete") {
				t.Errorf("%s: the script must finish and continue as a repair: %d %s", n, r.status(n), r.text(n))
			}
		}
	})
}

func TestScriptMatchesTheInstalledVersionLiterally(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		// A pending event for 0X1X0 is not one for 0.1.0: a dot in the version is not "any character".
		r := srv.hostScenario(h, "printf '{\"format\":1,\"events\":[{\"id\":\"0\",\"kind\":\"upgrade\",\"from\":\"0.0.9\",\"to\":\"0X1X0\"}]}' > /var/lib/serverdock/lifecycle.json\n"+
			srv.step("other")+
			"printf '{\"format\":1,\"events\":[{\"id\":\"0\",\"kind\":\"upgrade\",\"from\":\"0.0.9\",\"to\":\"0.1.0\"}]}' > /var/lib/serverdock/lifecycle.json\n"+
			srv.step("same")).run(t, img)
		wantRefused(t, r, "other", "is installed and complete")
		if r.status("same") != 0 || !strings.Contains(r.text("same"), "not complete") {
			t.Errorf("a pending event for this version means not complete: %d %s", r.status("same"), r.text("same"))
		}
	})
}

func TestScriptCompleteMessagePointsToTheSetupTokenFile(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		h := installedHost(t, rel)
		r := srv.hostScenario(h, srv.step("without")+"echo SECRET-TOKEN-VALUE > /var/lib/serverdock/setup-token\n"+srv.step("with")).run(t, img)
		wantRefused(t, r, "without", "is installed and complete")
		if strings.Contains(r.text("without"), "setup-token") {
			t.Errorf("no token file, so no hint: %s", r.text("without"))
		}
		wantRefused(t, r, "with", "is installed and complete", "sudo cat /var/lib/serverdock/setup-token", "https://serverdock.oday-bakkour.com/install/")
		if strings.Contains(r.text("with"), "SECRET-TOKEN-VALUE") {
			t.Error("the setup token was printed")
		}
	})
}

func TestScriptReadsTheRetiredFileLikeTheWrapper(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		srv := newRelServer(t, rel)
		id := keyIDOf(t, rel.key)
		variants := map[string]string{
			"crlf":    `printf '%s\r\n' ` + id,
			"leading": `printf ' \t%s\n' ` + id,
			"spaced":  `printf '%s \n' ` + id,
			"blanks":  `printf '\n\r\n%s\n\n' ` + id,
			// Not retired: another id, and an id inside a longer line.
			"other":  `printf '\r\n%s\n' 0123456789abcdef`,
			"longer": `printf '%sx\n' ` + id,
		}
		body := "mkdir -p /etc/serverdock/keys\n"
		for _, n := range []string{"crlf", "leading", "spaced", "blanks", "other", "longer"} {
			body += variants[n] + " > /etc/serverdock/keys/retired\n" + srv.step(n)
		}
		r := srv.scenario(body).run(t, img)
		for _, n := range []string{"crlf", "leading", "spaced", "blanks"} {
			wantRefused(t, r, n, "signature does not match")
		}
		for _, n := range []string{"other", "longer"} {
			if r.status(n) != 0 {
				t.Errorf("%s: the key is not retired and must verify: %s", n, r.text(n))
			}
		}
	})
}

// --help needs no root, no stamped keys and no network: it prints fixed text and exits 0
// (plan 0024 F5). It runs the repository's own unstamped script on this machine.
func TestScriptHelpNeedsNothing(t *testing.T) {
	for _, flag := range []string{"--help", "-h"} {
		cmd := exec.Command("sh", "../../build/install.sh", flag)
		cmd.Env = []string{}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", flag, err, out)
		}
		for _, want := range []string{"--install-docker", "--skip-check NAME", "https://serverdock.oday-bakkour.com/install/",
			"curl -fsSL --proto '=https' https://github.com/Docker-Hunterpedia/serverdock/releases/latest/download/install.sh | sudo sh"} {
			if !strings.Contains(string(out), want) {
				t.Errorf("%s: the usage lacks %q:\n%s", flag, want, out)
			}
		}
	}
	// An unknown option beside --help is still refused.
	cmd := exec.Command("sh", "../../build/install.sh", "--help", "--frobnicate")
	cmd.Env = []string{}
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "unknown option") {
		t.Errorf("--help with an unknown option must be refused: %v\n%s", err, out)
	}
}

// The download line gives the size in MB, not a raw byte count (plan 0024 F4), and --help
// in the stamped script downloads nothing.
func TestScriptSizeInMBAndHelpDownloadsNothing(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		srv := newRelServer(t, newTestRelease(t, releaseOpts{}))
		r := srv.scenario(srv.step("help", "--help")).run(t, img)
		if r.status("help") != 0 || !strings.Contains(r.text("help"), "--install-docker") || len(srv.requests()) != 0 {
			t.Errorf("--help: status %d, requests %v\n%s", r.status("help"), srv.requests(), r.text("help"))
		}
		// A new server: one release server serves one scenario.
		srv = newRelServer(t, newTestRelease(t, releaseOpts{}))
		r = srv.scenario(srv.step("ok")).run(t, img)
		if !regexp.MustCompile(`Downloading serverdock-linux-[a-z0-9]+ \([0-9]+\.[0-9] MB\)`).MatchString(r.text("ok")) {
			t.Errorf("the download line should give the size in MB:\n%s", r.text("ok"))
		}
	})
}
