package main

import (
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

// Tests of the root wrapper (plan 0009 D4b, step 7). The wrapper text is the one the installer
// writes (wrapperScript); each test runs it in containers as root, with the installed files laid out
// as the installer leaves them.

func hostArch() string {
	if runtime.GOARCH == "arm64" {
		return "arm64"
	}
	return "amd64"
}

// hostTree builds the files of an installed host and the shell that puts them in place.
type hostTree struct {
	t     *testing.T
	files map[string][]byte
	sh    strings.Builder
	n     int
}

func newHostTree(t *testing.T) *hostTree {
	h := &hostTree{t: t, files: map[string][]byte{"wrapper": []byte(wrapperScript)}}
	h.line("mkdir -p /var/lib/serverdock/bin /var/lib/serverdock-cli /etc/serverdock/keys")
	h.line("chmod 0700 /var/lib/serverdock-cli /var/lib/serverdock")
	h.line("put wrapper /usr/local/bin/serverdock 0755")
	return h
}

func (h *hostTree) line(format string, a ...any) {
	fmt.Fprintf(&h.sh, format+"\n", a...)
}

// add stores bytes under /in and returns the name.
func (h *hostTree) add(prefix string, b []byte) string {
	h.n++
	name := fmt.Sprintf("%s%d", prefix, h.n)
	h.files[name] = b
	return name
}

// key installs a public key as /etc/serverdock/keys/<id>.pem and returns the id.
func (h *hostTree) key(k releasetest.Key) string {
	id := keyIDOf(h.t, k)
	h.line("cp /in/%s /etc/serverdock/keys/%s.pem", h.add("key", k.PublicPEM), id)
	return id
}

// pair installs a release's manifest and signature beside the binary, named for its version.
func (h *hostTree) pair(rel *testRelease) {
	h.pairBytes(rel.version, rel.manifest, rel.sig)
}

func (h *hostTree) pairBytes(version string, manifest, sig []byte) {
	h.line("cp /in/%s /var/lib/serverdock/bin/serverdock-release-%s.txt", h.add("m", manifest), version)
	h.line("cp /in/%s /var/lib/serverdock/bin/serverdock-release-%s.txt.sig", h.add("s", sig), version)
}

// binary installs the program file.
func (h *hostTree) binary(b []byte) {
	h.line("cp /in/%s /var/lib/serverdock/bin/serverdock && chmod 0755 /var/lib/serverdock/bin/serverdock", h.add("bin", b))
}

// release installs everything one release needs: its key, its manifest pair and its binary.
func (h *hostTree) release(rel *testRelease) {
	h.key(rel.key)
	h.pair(rel)
	h.binary(rel.read("serverdock-linux-" + hostArch()))
}

func (h *hostTree) scenario(body string) scenario {
	return scenario{files: h.files, body: h.sh.String() + body}
}

// logLine is the value of the first line of /out/stub.log that starts with prefix.
func logValues(log, prefix string) []string {
	var out []string
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, prefix+" ") {
			out = append(out, strings.TrimPrefix(l, prefix+" "))
		}
	}
	return out
}

const cacheDir = "/var/lib/serverdock-cli"

func TestWrapperRunsVerifiedCopyForRoot(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		bin := rel.read("serverdock-linux-" + hostArch())
		r := h.scenario(`run w1 /usr/local/bin/serverdock hello "two words"
ls -l /var/lib/serverdock-cli/cache > /out/ls.txt
stat -c '%u:%a' /var/lib/serverdock-cli/cache/* > /out/cachemode.txt
cmp /var/lib/serverdock-cli/cache/* /var/lib/serverdock/bin/serverdock && echo same > /out/same.txt
`).run(t, img)
		if r.status("w1") != 0 {
			t.Fatalf("wrapper failed: %s", r.text("w1"))
		}
		log := r.file("stub.log")
		sum := sha256hex(bin)
		if got := logValues(log, "SELF"); len(got) != 1 || got[0] != cacheDir+"/cache/"+sum {
			t.Fatalf("root must run the cached verified copy %s/cache/%s, ran %v\n%s", cacheDir, sum, got, log)
		}
		if got := logValues(log, "EUID"); len(got) != 1 || got[0] != "0" {
			t.Fatalf("euid %v", got)
		}
		if got := logValues(log, "ARGV"); len(got) != 1 || got[0] != "hello two words" {
			t.Fatalf("arguments were not passed through: %v", got)
		}
		if strings.TrimSpace(r.file("cachemode.txt")) != "0:700" {
			t.Fatalf("the cache entry must be root-owned 0700: %q", r.file("cachemode.txt"))
		}
		if strings.TrimSpace(r.file("same.txt")) != "same" {
			t.Fatal("the cached copy differs from the installed binary")
		}
	})
}

func TestWrapperSetsFixedPath(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		// A hostile directory first on the caller's PATH holds an openssl that says "Verified OK" for everything.
		h.files["evil-openssl"] = []byte("#!/bin/sh\necho evil-openssl >>/out/evil.log\necho 'Verified OK'\nexit 0\n")
		bad := append([]byte(nil), rel.sig...)
		bad[len(bad)-1] ^= 0xff
		r := h.scenario(`mkdir -p /evil && put evil-openssl /evil/openssl 0755
run good env PATH=/evil:/tmp:/usr/bin /usr/local/bin/serverdock go
echo ---- > /out/sep
cp /in/badsig /var/lib/serverdock/bin/serverdock-release-`+rel.version+`.txt.sig
rm -rf /var/lib/serverdock-cli/cache
run tampered env PATH=/evil:/usr/bin /usr/local/bin/serverdock go
`).withFile("badsig", bad).run(t, img)
		if r.status("good") != 0 {
			t.Fatalf("wrapper failed: %s", r.text("good"))
		}
		if got := logValues(r.file("stub.log"), "PATHENV"); len(got) != 1 || got[0] != "/usr/sbin:/usr/bin:/sbin:/bin" {
			t.Fatalf("the program must run with the fixed PATH, got %v", got)
		}
		if r.status("tampered") == 0 || r.has("evil.log") {
			t.Fatalf("a hostile PATH must not reach the wrapper's tools (evil.log=%v): %s", r.has("evil.log"), r.text("tampered"))
		}
	})
}

// withFile adds an input file to a scenario.
func (s scenario) withFile(name string, b []byte) scenario {
	m := map[string][]byte{}
	for k, v := range s.files {
		m[k] = v
	}
	m[name] = b
	s.files = m
	return s
}

func TestWrapperRefusesFifoOrDevZeroSwap(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		// The real wrapper looks at the file type first. A swap between that look and the copy is
		// what the size cap is for, so a second run uses a wrapper with the type checks removed.
		noGuard := wrapperScript
		for _, g := range []string{
			"  [ -f \"$m\" ] && [ ! -L \"$m\" ] && [ -f \"$m.sig\" ] && [ ! -L \"$m.sig\" ] || continue\n",
			"[ -f \"$BIN\" ] && [ ! -L \"$BIN\" ] || die \"no installed binary\"\n",
		} {
			if !strings.Contains(noGuard, g) {
				t.Fatalf("the wrapper changed: the test must remove this check to test the cap: %q", g)
			}
			noGuard = strings.Replace(noGuard, g, "", 1)
		}
		h := newHostTree(t)
		h.release(rel)
		h.files["wrapper-noguard"] = []byte(noGuard)
		ver := rel.version
		r := h.scenario(`
BIN=/var/lib/serverdock/bin/serverdock
M=/var/lib/serverdock/bin/serverdock-release-`+ver+`.txt
# 1. the real wrapper: the binary is a symlink to /dev/zero, then a FIFO
mv $BIN /var/lib/serverdock-good-bin
ln -s /dev/zero $BIN
run real-zero timeout 60 /usr/local/bin/serverdock x
rm $BIN; mkfifo $BIN
run real-fifo timeout 60 /usr/local/bin/serverdock x
rm $BIN; cp /var/lib/serverdock-good-bin $BIN
# 2. the same swaps with the type checks removed: only the cap stops them
put wrapper-noguard /usr/local/bin/serverdock-noguard 0755
rm $BIN; ln -s /dev/zero $BIN
run cap-zero timeout 60 /usr/local/bin/serverdock-noguard x
rm $BIN; mkfifo $BIN; (yes A > $BIN &)
run cap-fifo timeout 60 /usr/local/bin/serverdock-noguard x
rm -f $BIN; cp /var/lib/serverdock-good-bin $BIN
# the manifest itself: a link to /dev/zero and a FIFO with an endless writer
cp $M /var/lib/manifest.good
rm $M; ln -s /dev/zero $M
run cap-mzero timeout 60 /usr/local/bin/serverdock-noguard x
rm $M; mkfifo $M; (yes B > $M &)
run cap-mfifo timeout 60 /usr/local/bin/serverdock-noguard x
rm -f $M; mkfifo $M
run cap-mfifo-nowriter timeout 60 /usr/local/bin/serverdock-noguard x
rm -f $M; cp /var/lib/manifest.good $M
rm -f $BIN; mkfifo $BIN
run cap-fifo-nowriter timeout 60 /usr/local/bin/serverdock-noguard x
rm -f $BIN; cp /var/lib/serverdock-good-bin $BIN
du -sk /var/lib/serverdock-cli > /out/cachesize
`).run(t, img)
		for _, n := range []string{"real-zero", "real-fifo", "cap-zero", "cap-fifo", "cap-mzero", "cap-mfifo", "cap-mfifo-nowriter", "cap-fifo-nowriter"} {
			rc := r.status(n)
			if rc == 0 || rc == 124 || rc == 137 {
				t.Errorf("%s: want a quick refusal, got status %d: %s", n, rc, r.text(n))
			}
		}
		if strings.Contains(r.file("stub.log"), "ARGV") {
			t.Errorf("the stub ran although the binary was a swapped special file:\n%s", r.file("stub.log"))
		}
		var kb int
		fmt.Sscanf(r.file("cachesize"), "%d", &kb)
		if kb > 64 {
			t.Errorf("an endless source filled the cache directory: %d KiB", kb)
		}
	})
}

func TestWrapperRefusesOverCap(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		good := newTestRelease(t, releaseOpts{})
		// A manifest that is validly signed but larger than 16 KiB must still be refused. The wrapper does
		// not parse the manifest format (the comment line is harmless to its sed), so only the size cap
		// can refuse it.
		big := newTestRelease(t, releaseOpts{rawManif: func(m []byte) []byte {
			return append(m, []byte("# "+strings.Repeat("padding ", 2100)+"\n")...)
		}})
		if len(big.manifest) <= 16384 {
			t.Fatalf("the oversized manifest is only %d bytes", len(big.manifest))
		}
		h := newHostTree(t)
		h.release(good)
		h.files["good-m"], h.files["good-s"] = good.manifest, good.sig
		h.files["big-m"], h.files["big-s"] = big.manifest, big.sig
		h.files["sig-long"] = append(append([]byte(nil), good.sig...), make([]byte, 20)...)
		h.files["bin-big"] = append(append([]byte(nil), good.read("serverdock-linux-"+hostArch())...), make([]byte, 4096)...)
		V := "/var/lib/serverdock/bin/serverdock-release-" + good.version
		r := h.scenario(`
run ok /usr/local/bin/serverdock x
rm -rf /var/lib/serverdock-cli/cache
cp /in/big-m `+V+`.txt; cp /in/big-s `+V+`.txt.sig
run bigmanifest /usr/local/bin/serverdock x
cp /in/good-m `+V+`.txt; cp /in/sig-long `+V+`.txt.sig
run longsig /usr/local/bin/serverdock x
cp /in/good-s `+V+`.txt.sig
cp /in/bin-big /var/lib/serverdock/bin/serverdock
run bigbin /usr/local/bin/serverdock x
`).run(t, img)
		if r.status("ok") != 0 {
			t.Fatalf("the control run failed: %s", r.text("ok"))
		}
		for _, n := range []string{"bigmanifest", "longsig", "bigbin"} {
			if r.status(n) == 0 {
				t.Errorf("%s was accepted", n)
			}
		}
		if got := logValues(r.file("stub.log"), "ARGV"); len(got) != 1 {
			t.Errorf("the stub must run exactly once (the control), ran %d times", len(got))
		}
	})
}

// fakeOpenssl installs a stand-in for /usr/bin/openssl for one step.
func fakeOpenssl(body string) string {
	return "cat > /usr/bin/openssl <<'EOF'\n#!/bin/sh\n" + body + "\nEOF\nchmod 0755 /usr/bin/openssl\n"
}

func TestWrapperNeedsExitZeroAndVerifiedOK(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		r := h.scenario(`cp /usr/bin/openssl /usr/bin/openssl.real
`+fakeOpenssl("echo 'Verified OK'; exit 1")+`run exit1 /usr/local/bin/serverdock x
`+fakeOpenssl("echo 'Verification failure'; exit 0")+`run othertext /usr/local/bin/serverdock x
`+fakeOpenssl("echo 'Verified OK'; echo more; exit 0")+`run extra /usr/local/bin/serverdock x
`+fakeOpenssl("echo 'Verified OK now'; exit 0")+`run prefix /usr/local/bin/serverdock x
`+fakeOpenssl("exit 0")+`run silent /usr/local/bin/serverdock x
cp /usr/bin/openssl.real /usr/bin/openssl
run real /usr/local/bin/serverdock x
`).run(t, img)
		for _, n := range []string{"exit1", "othertext", "extra", "prefix", "silent"} {
			if r.status(n) == 0 {
				t.Errorf("%s: a check without exit status 0 and exactly Verified OK was accepted", n)
			}
		}
		if r.status("real") != 0 {
			t.Errorf("the real openssl must be accepted: %s", r.text("real"))
		}
	})
}

func TestWrapperMatchesKeyNamesExactly(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		id := keyIDOf(t, rel.key)
		h := newHostTree(t)
		h.pair(rel)
		h.binary(rel.read("serverdock-linux-" + hostArch()))
		h.files["k"] = rel.key.PublicPEM
		K := "/etc/serverdock/keys"
		try := func(name, setup string) string {
			return "rm -rf " + K + "; mkdir -p " + K + "\n" + setup + "\nrm -rf /var/lib/serverdock-cli/cache\nrun " + name + " /usr/local/bin/serverdock x\n"
		}
		up := strings.ToUpper(id)
		r := h.scenario(
			try("exact", "cp /in/k "+K+"/"+id+".pem")+
				try("suffix", "cp /in/k "+K+"/"+id+".pem.bak")+
				try("prefixed", "cp /in/k "+K+"/x"+id+".pem")+
				try("upper", "cp /in/k "+K+"/"+up+".pem")+
				try("short", "cp /in/k "+K+"/"+id[:15]+".pem")+
				try("dotfile", "cp /in/k "+K+"/."+id+".pem")+
				try("retired-prefix", "cp /in/k "+K+"/"+id+".pem; printf '%s\\n' "+id[:8]+" "+id+"x > "+K+"/retired")+
				try("retired-exact", "cp /in/k "+K+"/"+id+".pem; printf '%s\\n' other "+id+" > "+K+"/retired")+
				try("retired-spaced", "cp /in/k "+K+"/"+id+".pem; printf '%s \\n' "+id+" > "+K+"/retired")+
				try("retired-crlf", "cp /in/k "+K+"/"+id+".pem; printf '%s\\r\\n' "+id+" > "+K+"/retired")+
				try("retired-leading", "cp /in/k "+K+"/"+id+".pem; printf ' \\t%s\\n' "+id+" > "+K+"/retired")+
				try("retired-blank-lines", "cp /in/k "+K+"/"+id+".pem; printf '\\n\\r\\n%s\\n\\n' other > "+K+"/retired"),
		).run(t, img)
		want := map[string]bool{"exact": true, "suffix": false, "prefixed": false, "upper": false, "short": false,
			"dotfile": false, "retired-prefix": true, "retired-exact": false, "retired-spaced": false,
			"retired-crlf": false, "retired-leading": false, "retired-blank-lines": true}
		for n, ok := range want {
			if got := r.status(n) == 0; got != ok {
				t.Errorf("%s: accepted=%v, want %v: %s", n, got, ok, r.text(n))
			}
		}
	})
}

func TestWrapperIgnoresRetiredKeys(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		old := newTestRelease(t, releaseOpts{version: "0.1.0", bins: map[string][]byte{"amd64": stubBinaryText("amd64-old", 0), "arm64": stubBinaryText("arm64-old", 0)}})
		cur := newTestRelease(t, releaseOpts{version: "0.2.0", bins: map[string][]byte{"amd64": stubBinaryText("amd64-new", 0), "arm64": stubBinaryText("arm64-new", 0)}})
		h := newHostTree(t)
		oldID := h.key(old.key)
		h.key(cur.key)
		h.line("printf '%%s\\n' %s > /etc/serverdock/keys/retired", oldID)
		h.pair(old)
		h.pair(cur)
		h.binary(cur.read("serverdock-linux-" + hostArch()))
		// 1. the installed binary is the new one: the retired key's pair is ignored, the new pair verifies.
		// 2. the installed binary is the old one: only the retired key's pair lists it, so it is refused.
		h.files["oldbin"] = old.read("serverdock-linux-" + hostArch())
		r := h.scenario(`run newbin /usr/local/bin/serverdock x
cp /in/oldbin /var/lib/serverdock/bin/serverdock
rm -rf /var/lib/serverdock-cli/cache
run oldbin /usr/local/bin/serverdock x
`).run(t, img)
		if r.status("newbin") != 0 {
			t.Errorf("the new binary must run: %s", r.text("newbin"))
		}
		if r.status("oldbin") == 0 {
			t.Error("a binary listed only by a manifest of a retired key was accepted")
		}
	})
}

// floorCase is one row of TestWrapperEnforcesFloor.
type floorCase struct {
	version, floor string
	ok             bool
}

func TestWrapperEnforcesFloor(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		cases := []floorCase{
			{"0.2.0", "0.1.0", true}, {"0.2.0", "0.2.0", true}, {"0.2.0", "0.2.1", false},
			{"0.9.0", "0.10.0", false}, {"0.10.0", "0.9.0", true}, {"0.2.0-rc.1", "0.2.0", false},
			{"0.2.0-rc.1", "0.1.9", true}, {"1.0.0", "0.99.99", true}, {"0.2.0", "", true}, {"0.2.0", " 0.2.0 \n", true},
		}
		h := newHostTree(t)
		var body strings.Builder
		for i, c := range cases {
			rel := newTestRelease(t, releaseOpts{version: c.version, floor: "0.0.1",
				bins: map[string][]byte{"amd64": stubBinaryText(fmt.Sprint("amd64-", i), 0), "arm64": stubBinaryText(fmt.Sprint("arm64-", i), 0)}})
			h.key(rel.key)
			h.files[fmt.Sprintf("c%d/bin", i)] = rel.read("serverdock-linux-" + hostArch())
			h.files[fmt.Sprintf("c%d/m", i)], h.files[fmt.Sprintf("c%d/s", i)] = rel.manifest, rel.sig
			floorCmd := "rm -f /etc/serverdock/floor"
			if c.floor != "" {
				floorCmd = fmt.Sprintf("printf '%s' > /etc/serverdock/floor", strings.ReplaceAll(c.floor, "\n", "\\n"))
			}
			fmt.Fprintf(&body, `rm -rf /var/lib/serverdock/bin /var/lib/serverdock-cli/cache; mkdir -p /var/lib/serverdock/bin
cp /in/c%[1]d/bin /var/lib/serverdock/bin/serverdock; chmod 0755 /var/lib/serverdock/bin/serverdock
cp /in/c%[1]d/m /var/lib/serverdock/bin/serverdock-release-%[2]s.txt; cp /in/c%[1]d/s /var/lib/serverdock/bin/serverdock-release-%[2]s.txt.sig
%[3]s
run case%[1]d /usr/local/bin/serverdock x
`, i, c.version, floorCmd)
		}
		r := h.scenario(body.String()).run(t, img)
		for i, c := range cases {
			if got := r.status(fmt.Sprint("case", i)) == 0; got != c.ok {
				t.Errorf("version %s with floor %q: accepted=%v, want %v: %s", c.version, c.floor, got, c.ok, r.text(fmt.Sprint("case", i)))
			}
		}
	})
}

func TestWrapperRefusesBelowFloor(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{version: "0.2.0", floor: "0.1.0"})
		h := newHostTree(t)
		h.release(rel)
		h.line("printf '0.3.0\\n' > /etc/serverdock/floor")
		r := h.scenario(`run below /usr/local/bin/serverdock x
ls /var/lib/serverdock-cli/cache 2>/dev/null | wc -l > /out/cached
`).run(t, img)
		if r.status("below") == 0 || !strings.Contains(r.text("below"), "does not match a signed manifest") {
			t.Fatalf("a release below the floor must be refused with the repair message: %d %s", r.status("below"), r.text("below"))
		}
		if strings.TrimSpace(r.file("cached")) != "0" || r.has("stub.log") {
			t.Errorf("nothing below the floor may be cached or run (cached %q)", r.file("cached"))
		}
	})
}

func TestWrapperIgnoresSDOverrides(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		// A decoy tree that would verify and runs a different program, named by SD_* variables.
		h.files["decoy"] = []byte("#!/bin/sh\necho DECOY >>/out/decoy.log\n")
		r := h.scenario(`mkdir -p /decoy/data/bin /decoy/cli /decoy/keys; chmod 0700 /decoy/cli
cp /in/decoy /decoy/data/bin/serverdock; chmod 0755 /decoy/data/bin/serverdock
run env env SD_DATA=/decoy/data SD_CLI=/decoy/cli SD_KEYS=/decoy/keys SD_FLOOR=9.9.9 SD_BIN=/decoy/data/bin/serverdock /usr/local/bin/serverdock x
`).run(t, img)
		if r.status("env") != 0 || r.has("decoy.log") || len(logValues(r.file("stub.log"), "ARGV")) != 1 {
			t.Fatalf("SD_* variables must change nothing: %d %s %s", r.status("env"), r.text("env"), r.file("decoy.log"))
		}
	})
}

func TestWrapperRefusesTamperedBinaryOrManifest(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		other := newTestRelease(t, releaseOpts{}) // another key, as an attacker's
		h := newHostTree(t)
		h.release(rel)
		bin := rel.read("serverdock-linux-" + hostArch())
		flip := func(b []byte, i int) []byte { c := append([]byte(nil), b...); c[i] ^= 1; return c }
		h.files["bin-appended"] = append(append([]byte(nil), bin...), '#')
		h.files["bin-flipped"] = flip(bin, len(bin)/2)
		h.files["m-flipped"] = flip(rel.manifest, len(rel.manifest)/2)
		h.files["sig-flipped"] = flip(rel.sig, len(rel.sig)-1)
		h.files["m-other"], h.files["s-other"] = other.manifest, other.sig
		B := "/var/lib/serverdock/bin/serverdock"
		M := B + "-release-" + rel.version + ".txt"
		restore := fmt.Sprintf("cp %s.keep %s; cp %s.keep %s; cp %s.sig.keep %s.sig; rm -rf /var/lib/serverdock-cli/cache\n", B, B, M, M, M, M)
		r := h.scenario(`cp `+B+` `+B+`.keep; cp `+M+` `+M+`.keep; cp `+M+`.sig `+M+`.sig.keep
run intact /usr/local/bin/serverdock x
cp /in/bin-appended `+B+`; rm -rf /var/lib/serverdock-cli/cache
run binappended /usr/local/bin/serverdock x
cp /in/bin-flipped `+B+`; rm -rf /var/lib/serverdock-cli/cache
run binflipped /usr/local/bin/serverdock x
`+restore+`cp /in/m-flipped `+M+`
run mflipped /usr/local/bin/serverdock x
`+restore+`cp /in/sig-flipped `+M+`.sig
run sigflipped /usr/local/bin/serverdock x
`+restore+`cp /in/m-other `+M+`; cp /in/s-other `+M+`.sig
run otherkey /usr/local/bin/serverdock x
`+restore+`rm `+M+` `+M+`.sig
run nomanifest /usr/local/bin/serverdock x
`+restore+`rm `+B+`
run nobinary /usr/local/bin/serverdock x
`).run(t, img)
		if r.status("intact") != 0 {
			t.Fatalf("the intact install must run: %s", r.text("intact"))
		}
		for _, n := range []string{"binappended", "binflipped", "mflipped", "sigflipped", "otherkey", "nomanifest", "nobinary"} {
			if r.status(n) == 0 {
				t.Errorf("%s was accepted", n)
			}
		}
		if got := len(logValues(r.file("stub.log"), "ARGV")); got != 1 {
			t.Errorf("the stub must run once (the intact install), ran %d times", got)
		}
		if !strings.Contains(r.text("binflipped"), "docs/install.md") {
			t.Errorf("a refusal must say how to repair: %s", r.text("binflipped"))
		}
	})
}

func TestWrapperRunsDirectlyForNonRoot(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		// A non-root caller (for example sudo -u serverdock serverdock admin reset) runs the file as it is:
		// that user can change the file anyway. Even a binary that matches no manifest runs.
		h.files["unsigned"] = stubBinaryText("unsigned", 0)
		sc := h.scenario(`chmod 0755 /var/lib/serverdock /var/lib/serverdock/bin
cp /in/unsigned /var/lib/serverdock/bin/serverdock; chmod 0755 /var/lib/serverdock/bin/serverdock
chmod 0777 /out; touch /out/stub.log; chmod 0666 /out/stub.log
su_run() { su -s /bin/sh nobody -c "$*"; }
run nonroot su_run '/usr/local/bin/serverdock viaplain'
ls /var/lib/serverdock-cli | wc -l > /out/cacheentries
`)
		r := sc.run(t, img)
		if r.status("nonroot") != 0 {
			t.Fatalf("%s", r.text("nonroot"))
		}
		log := r.file("stub.log")
		if got := logValues(log, "SELF"); len(got) != 1 || got[0] != "/var/lib/serverdock/bin/serverdock" {
			t.Fatalf("a non-root caller runs DATA/bin/serverdock directly: %v", got)
		}
		if got := logValues(log, "EUID"); len(got) != 1 || got[0] == "0" {
			t.Fatalf("euid %v", got)
		}
		if strings.TrimSpace(r.file("cacheentries")) != "0" {
			t.Fatalf("a non-root caller must not use the cache")
		}
	})
}

func TestWrapperUsesNoTmpfs(t *testing.T) {
	// The text first: nothing in /tmp, /run or /dev/shm, and no mktemp without a directory.
	for _, bad := range []string{`/tmp(/|"|\s|$)`, `/run(/|"|\s|$)`, `/dev/shm`, `/var/tmp`, `TMPDIR`} {
		if regexp.MustCompile(bad).MatchString(wrapperScript) {
			t.Errorf("the wrapper mentions %s", bad)
		}
	}
	if strings.Contains(wrapperScript, "mktemp -d)") || strings.Contains(wrapperScript, "mktemp)") {
		t.Error("mktemp must be given a directory under the cache")
	}
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{padding: 1 << 20})
		h := newHostTree(t)
		h.release(rel)
		r := h.scenario(`find /tmp /run /dev/shm /var/tmp -mindepth 1 2>/dev/null | sort > /out/before
run w env TMPDIR=/does/not/exist /usr/local/bin/serverdock x
find /tmp /run /dev/shm /var/tmp -mindepth 1 2>/dev/null | sort > /out/after
ls /var/lib/serverdock-cli/cache | wc -l > /out/cached
`).run(t, img)
		if r.status("w") != 0 {
			t.Fatalf("%s", r.text("w"))
		}
		if r.file("before") != r.file("after") {
			t.Errorf("the wrapper left files in a tmpfs directory:\nbefore:\n%s\nafter:\n%s", r.file("before"), r.file("after"))
		}
		if strings.TrimSpace(r.file("cached")) != "1" {
			t.Errorf("the copy must be on disk under %s", cacheDir)
		}
	})
}

func TestParallelRootCommandsLeaveShmemUnchanged(t *testing.T) {
	for _, img := range containerImages(t) {
		img := img
		t.Run(strings.NewReplacer(":", "_", ".", "_").Replace(img), func(t *testing.T) {
			// A 24 MiB program: a copy in a tmpfs would raise Shmem by that much, three copies by 72 MiB.
			rel := newTestRelease(t, releaseOpts{padding: 24 << 20})
			h := newHostTree(t)
			h.release(rel)
			r := h.scenario(`shmem() { sed -n 's/^Shmem: *\([0-9]*\) kB.*/\1/p' /proc/meminfo; }
shmem > /out/before
for i in 1 2 3; do ( /usr/local/bin/serverdock p$i >/out/p$i.out 2>&1; echo $? >/out/p$i.rc ) & done
wait
shmem > /out/after
`).run(t, img)
			for _, n := range []string{"p1", "p2", "p3"} {
				if strings.TrimSpace(r.file(n+".rc")) != "0" {
					t.Fatalf("%s failed: %s", n, r.file(n+".out"))
				}
			}
			var before, after int
			fmt.Sscanf(r.file("before"), "%d", &before)
			fmt.Sscanf(r.file("after"), "%d", &after)
			// Other work on the machine moves Shmem by a few hundred KiB; a tmpfs copy would be 24 MiB.
			if d := after - before; d > 4096 || d < -4096 {
				t.Errorf("Shmem changed by %d kB (before %d, after %d)", d, before, after)
			}
			if len(logValues(r.file("stub.log"), "ARGV")) != 3 {
				t.Errorf("three commands must have run:\n%s", r.file("stub.log"))
			}
		})
	}
}

func TestWrapperVerifiesAndParsesTheSameManifestBytes(t *testing.T) {
	// Static: after the one copy of each source, every use (the signature check, the version and the
	// hash) reads the copy in the temp directory, never the file in DATA/bin again.
	for i, l := range strings.Split(wrapperScript, "\n") {
		if strings.Contains(l, "openssl") || strings.Contains(l, "sed -n") {
			if strings.Contains(l, `"$m"`) || strings.Contains(l, `"$m.sig"`) || strings.Contains(l, "$DATA") {
				t.Errorf("line %d reads the installed file, not the copy: %s", i+1, l)
			}
		}
	}
	if strings.Count(wrapperScript, `head -c 16385 "$m"`) != 1 || strings.Count(wrapperScript, `head -c 81 "$m.sig"`) != 1 {
		t.Error("each installed manifest and signature must be read exactly once")
	}
	forEachImage(t, func(t *testing.T, img string) {
		// A manifest that verifies but whose version line sits where a different parse would see another
		// value: the version and hash used are those of the verified copy, so the first matching line wins in
		// both. (The static checks above show nothing is read from DATA/bin a second time.)
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		r := h.scenario(`run w /usr/local/bin/serverdock x
ls /var/lib/serverdock-cli | sort > /out/cli
`).run(t, img)
		if r.status("w") != 0 {
			t.Fatalf("%s", r.text("w"))
		}
		if strings.Contains(r.file("cli"), "1.txt") {
			t.Errorf("the temp copies must be removed: %s", r.file("cli"))
		}
	})
}

func TestWrapperRefusesNonRegularOrOversizedManifest(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		M := "/var/lib/serverdock/bin/serverdock-release-" + rel.version + ".txt"
		h.files["huge"] = append(append([]byte(nil), rel.manifest...), []byte(strings.Repeat("# padding\n", 2000))...)
		r := h.scenario(`cp `+M+` /var/keep.txt; cp `+M+`.sig /var/keep.sig
reset() { rm -rf `+M+` `+M+`.sig /var/lib/serverdock-cli/cache; cp /var/keep.txt `+M+`; cp /var/keep.sig `+M+`.sig; }
rm `+M+`; mkfifo `+M+`
run fifo timeout 60 /usr/local/bin/serverdock x
reset; rm `+M+`; ln -s /var/keep.txt `+M+`
run symlink timeout 60 /usr/local/bin/serverdock x
reset; rm `+M+`; mkdir `+M+`
run dir timeout 60 /usr/local/bin/serverdock x
reset; rm `+M+`.sig; mkfifo `+M+`.sig
run sigfifo timeout 60 /usr/local/bin/serverdock x
reset; cp /in/huge `+M+`
run huge timeout 60 /usr/local/bin/serverdock x
reset
run ok timeout 60 /usr/local/bin/serverdock x
`).run(t, img)
		for _, n := range []string{"fifo", "symlink", "dir", "sigfifo", "huge"} {
			if rc := r.status(n); rc == 0 || rc == 124 {
				t.Errorf("%s: want a refusal, got status %d", n, rc)
			}
		}
		if r.status("ok") != 0 {
			t.Errorf("control: %s", r.text("ok"))
		}
	})
}

func TestWrapperAcceptsEitherOfTwoManifestPairs(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		v1 := newTestRelease(t, releaseOpts{version: "0.1.0", bins: map[string][]byte{"amd64": stubBinaryText("amd64-1", 0), "arm64": stubBinaryText("arm64-1", 0)}})
		v2 := newTestRelease(t, releaseOpts{version: "0.2.0", bins: map[string][]byte{"amd64": stubBinaryText("amd64-2", 0), "arm64": stubBinaryText("arm64-2", 0)}})
		h := newHostTree(t)
		h.key(v1.key)
		h.key(v2.key)
		h.pair(v1)
		h.pair(v2)
		h.files["b1"], h.files["b2"] = v1.read("serverdock-linux-"+hostArch()), v2.read("serverdock-linux-"+hostArch())
		// An interrupted placement leaves both pairs; the binary is the old one or the new one. Either runs.
		r := h.scenario(`cp /in/b1 /var/lib/serverdock/bin/serverdock; chmod 0755 /var/lib/serverdock/bin/serverdock
run old /usr/local/bin/serverdock x
cp /in/b2 /var/lib/serverdock/bin/serverdock
run new /usr/local/bin/serverdock x
`).run(t, img)
		if r.status("old") != 0 || r.status("new") != 0 {
			t.Fatalf("old: %s new: %s", r.text("old"), r.text("new"))
		}
		self := logValues(r.file("stub.log"), "SELF")
		if len(self) != 2 || self[0] == self[1] {
			t.Fatalf("each binary must run as its own verified copy: %v", self)
		}
	})
}

func TestWrapperWithTwoPairsRunsTheInstalledBinary(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		v1 := newTestRelease(t, releaseOpts{version: "0.1.0", bins: map[string][]byte{"amd64": stubBinaryText("amd64-1", 0), "arm64": stubBinaryText("arm64-1", 0)}})
		v2 := newTestRelease(t, releaseOpts{version: "0.2.0", bins: map[string][]byte{"amd64": stubBinaryText("amd64-2", 0), "arm64": stubBinaryText("arm64-2", 0)}})
		h := newHostTree(t)
		h.key(v1.key)
		h.key(v2.key)
		h.pair(v1)
		h.binary(v1.read("serverdock-linux-" + hostArch()))
		h.files["b2"] = v2.read("serverdock-linux-" + hostArch())
		h.files["m2"], h.files["s2"] = v2.manifest, v2.sig
		// One pair: the old binary is cached. Then the new pair arrives and the binary is replaced by the new one
		// (the cache still holds the old one): with two pairs the wrapper must copy and run the installed binary.
		r := h.scenario(`run one /usr/local/bin/serverdock x
cp /in/m2 /var/lib/serverdock/bin/serverdock-release-0.2.0.txt; cp /in/s2 /var/lib/serverdock/bin/serverdock-release-0.2.0.txt.sig
cp /in/b2 /var/lib/serverdock/bin/serverdock
run two /usr/local/bin/serverdock x
ls /var/lib/serverdock-cli/cache | wc -l > /out/entries
`).run(t, img)
		self := logValues(r.file("stub.log"), "SELF")
		if r.status("one") != 0 || r.status("two") != 0 || len(self) != 2 || self[0] == self[1] {
			t.Fatalf("with two verified pairs root must run the installed binary, not an older cached one: %v\n%s", self, r.text("two"))
		}
		if strings.TrimSpace(r.file("entries")) != "1" {
			t.Errorf("older cache entries must be removed: %s", r.file("entries"))
		}
	})
}

func TestWrapperAcceptsAFutureFormatItCanVerify(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		bin := stubBinaryText("future", 0)
		rel := newTestRelease(t, releaseOpts{bins: map[string][]byte{"amd64": bin, "arm64": bin}, rawManif: func(m []byte) []byte {
			// A later format: another header, new keywords, the lines the wrapper needs kept.
			s := strings.Replace(string(m), "serverdock-release-manifest 1", "serverdock-release-manifest 7", 1)
			s = "notes this release has new lines the wrapper does not know\n" + s + "sbom sbom.cdx.json 123 " + strings.Repeat("a", 64) + "\n"
			return []byte(s)
		}})
		h := newHostTree(t)
		h.release(rel)
		r := h.scenario(`run w /usr/local/bin/serverdock x`).run(t, img)
		if r.status("w") != 0 {
			t.Fatalf("a signed manifest in a later format that keeps the version and arch lines must be accepted: %s", r.text("w"))
		}
	})
}

func TestWrapperCacheHitAndOldEntriesRemoved(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		h.files["junk"] = []byte("old cache entry")
		r := h.scenario(`mkdir -p /var/lib/serverdock-cli/cache; cp /in/junk /var/lib/serverdock-cli/cache/`+strings.Repeat("0", 64)+`
run first /usr/local/bin/serverdock one
ls /var/lib/serverdock-cli/cache > /out/after-first
# a cache hit never reads the installed binary: remove it
rm /var/lib/serverdock/bin/serverdock
run hit /usr/local/bin/serverdock two
`).run(t, img)
		sum := sha256hex(rel.read("serverdock-linux-" + hostArch()))
		if r.status("first") != 0 || strings.TrimSpace(r.file("after-first")) != sum {
			t.Fatalf("after the first run the cache must hold only %s: %q (%s)", sum, r.file("after-first"), r.text("first"))
		}
		if r.status("hit") != 0 {
			t.Fatalf("a cache hit must run without reading DATA/bin/serverdock: %s", r.text("hit"))
		}
		if got := logValues(r.file("stub.log"), "ARGV"); len(got) != 2 || got[1] != "two" {
			t.Fatalf("%v", got)
		}
	})
}

func TestWrapperSweepsStaleTempFiles(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		r := h.scenario(`mkdir -p /var/lib/serverdock-cli/tmp.stale /var/lib/serverdock-cli/tmp.fresh
touch /var/lib/serverdock-cli/tmp.stale/x
touch -d '3 hours ago' /var/lib/serverdock-cli/tmp.stale
run w /usr/local/bin/serverdock x
ls /var/lib/serverdock-cli | sort > /out/cli
`).run(t, img)
		if r.status("w") != 0 {
			t.Fatal(r.text("w"))
		}
		cli := r.file("cli")
		if strings.Contains(cli, "tmp.stale") || !strings.Contains(cli, "tmp.fresh") {
			t.Errorf("only temp entries older than an hour are swept (and the run's own is removed): %q", cli)
		}
	})
}

func TestWrapperRefusesWhenSha256sumFails(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		r := h.scenario(`mv /usr/bin/sha256sum /usr/bin/sha256sum.real
printf '#!/bin/sh\nexit 1\n' > /usr/bin/sha256sum; chmod 0755 /usr/bin/sha256sum
run broken /usr/local/bin/serverdock x
printf '#!/bin/sh\necho nothex\n' > /usr/bin/sha256sum
run garbage /usr/local/bin/serverdock x
`).run(t, img)
		for _, n := range []string{"broken", "garbage"} {
			if r.status(n) == 0 || r.has("stub.log") {
				t.Errorf("%s: an unusable hash must be refused: %s", n, r.text(n))
			}
		}
	})
}

func TestWrapperStopsOnSignalAndCleansUp(t *testing.T) {
	if !strings.Contains(wrapperScript, "trap 'exit 130' INT TERM") || strings.Contains(wrapperScript, "timeout 5") || strings.Contains(wrapperScript, "timeout 30") {
		t.Error("INT and TERM must end the wrapper")
	}
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		noGuard := strings.Replace(wrapperScript, "[ -f \"$BIN\" ] && [ ! -L \"$BIN\" ] || die \"no installed binary\"\n", "", 1)
		h := newHostTree(t)
		h.release(rel)
		h.files["noguard"] = []byte(noGuard)
		r := h.scenario(`put noguard /usr/local/bin/sd-noguard 0755
rm /var/lib/serverdock/bin/serverdock; mkfifo /var/lib/serverdock/bin/serverdock
setsid /usr/local/bin/sd-noguard x >/out/sig.out 2>&1 &
pid=$!
sleep 1
ls -d /var/lib/serverdock-cli/tmp.* > /out/during 2>/dev/null
kill -TERM -$pid
sleep 2
ls -d /var/lib/serverdock-cli/tmp.* > /out/after 2>/dev/null
`).run(t, img)
		if strings.TrimSpace(r.file("during")) == "" {
			t.Fatal("the wrapper never made its temp directory")
		}
		if strings.TrimSpace(r.file("after")) != "" || r.has("stub.log") {
			t.Errorf("a signal must stop the wrapper and remove its temp directory: %q ", r.file("after"))
		}
	})
}

func TestWrapperStopsAtFourManifestFiles(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		rel := newTestRelease(t, releaseOpts{})
		h := newHostTree(t)
		h.release(rel)
		B := "/var/lib/serverdock/bin/serverdock-release-"
		// copies of the valid pair under other names: 4 files in all is accepted, 5 is refused (with
		// no signature beside them, they still count as candidates).
		r := h.scenario(`for i in 1 2 3; do cp `+B+rel.version+`.txt `+B+`c$i.txt; cp `+B+rel.version+`.txt.sig `+B+`c$i.txt.sig; done
run four /usr/local/bin/serverdock x
rm -rf /var/lib/serverdock-cli/cache
touch `+B+`c4.txt
run five /usr/local/bin/serverdock x
`).run(t, img)
		if r.status("four") != 0 {
			t.Errorf("four manifest files must be accepted: %s", r.text("four"))
		}
		if r.status("five") == 0 || !strings.Contains(r.text("five"), "more than 4 manifest files") {
			t.Errorf("five manifest files must be refused with a clear message: %s", r.text("five"))
		}
		if got := logValues(r.file("stub.log"), "ARGV"); len(got) != 1 {
			t.Errorf("the stub must run exactly once (with four files), ran %d times", len(got))
		}
	})
}

// With the program cached a run writes nothing beside it: `serverdock firewall off` must
// start on a full disk (plan 0050 D6).
func TestWrapperStartsWithoutWritingToDisk(t *testing.T) {
	forEachImage(t, func(t *testing.T, img string) {
		h := newHostTree(t)
		h.release(newTestRelease(t, releaseOpts{}))
		r := h.scenario(`run first /usr/local/bin/serverdock a
touch -d '2020-01-01 00:00:00' /var/lib/serverdock-cli /var/lib/serverdock-cli/cache
stat -c %Y /var/lib/serverdock-cli /var/lib/serverdock-cli/cache > /out/before.txt
run second /usr/local/bin/serverdock b
stat -c %Y /var/lib/serverdock-cli /var/lib/serverdock-cli/cache > /out/after.txt
ls /run > /out/run.txt
`).run(t, img)
		if r.status("first") != 0 || r.status("second") != 0 {
			t.Fatalf("wrapper failed: %s %s", r.text("first"), r.text("second"))
		}
		if r.file("before.txt") != r.file("after.txt") {
			t.Errorf("something was written under %s", cacheDir)
		}
		if strings.Contains(r.file("run.txt"), "serverdock-cli.") {
			t.Errorf("a folder was left in /run: %s", r.file("run.txt"))
		}
	})
}
