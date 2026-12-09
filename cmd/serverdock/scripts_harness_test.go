package main

// The harness for plan 0009 step 7: the shell scripts (build/install.sh and the root wrapper)
// run in real Debian and Ubuntu containers against a local HTTPS release server that uses
// throwaway test keys, with a stub systemctl, apt-get and a stub in place of the serverdock
// binary. Nothing here touches the real host.
//
// The container tests need a Docker daemon and pull five images, so they are off unless
// SERVERDOCK_CONTAINER_TESTS is set (the install-scripts CI job sets it). `go test ./...`
// without Docker skips them with a message that says how to turn them on.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
	"github.com/Docker-Hunterpedia/serverdock/internal/release/releasetest"
)

const (
	containerTestsEnv  = "SERVERDOCK_CONTAINER_TESTS"  // set to run the container tests
	containerImagesEnv = "SERVERDOCK_CONTAINER_IMAGES" // optional: comma-separated subset of the images
	scriptToolsEnv     = "SERVERDOCK_SCRIPT_TOOLS"     // set (CI): a missing shellcheck, dash or gpg fails instead of skipping
)

// scriptImages are the distributions the scripts are tested on (plan 0009 step 7).
var scriptImages = []string{"debian:12", "debian:13", "ubuntu:22.04", "ubuntu:24.04", "ubuntu:26.04"}

// containerImages returns the images to run on, or skips the test.
func containerImages(t *testing.T) []string {
	t.Helper()
	if os.Getenv(containerTestsEnv) == "" {
		t.Skipf("container test skipped: set %s=1 to run it (needs a running Docker daemon; it pulls %s)", containerTestsEnv, strings.Join(scriptImages, ", "))
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatalf("%s is set but there is no docker command", containerTestsEnv)
	}
	want := scriptImages
	if v := os.Getenv(containerImagesEnv); v != "" {
		want = nil
		for _, i := range strings.Split(v, ",") {
			if i = strings.TrimSpace(i); i != "" {
				want = append(want, i)
			}
		}
	}
	return want
}

// requireTool finds a tool for a static check: it skips when the tool is missing, or fails
// in CI (SERVERDOCK_SCRIPT_TOOLS set), where a missing tool would hide a check.
func requireTool(t *testing.T, name string) string {
	t.Helper()
	p, err := exec.LookPath(name)
	if err != nil {
		if os.Getenv(scriptToolsEnv) != "" {
			t.Fatalf("%s is required (%s is set) and is not installed", name, scriptToolsEnv)
		}
		t.Skipf("%s is not installed (CI sets %s and requires it)", name, scriptToolsEnv)
	}
	return p
}

// containerSlots limits how many containers run at once.
var containerSeq atomic.Int64

var containerSlots = make(chan struct{}, 6)

var imageOnce sync.Map // base image -> *imageBuild

type imageBuild struct {
	once sync.Once
	tag  string
	err  error
}

// testImage builds (once per run) the image the scripts run in: the base distribution with the tools
// a real server has (curl, openssl, CA certificates). The images have none of them by default.
func testImage(t *testing.T, base string) string {
	t.Helper()
	dockerfile := "FROM " + base + "\n" +
		"RUN apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends curl openssl ca-certificates >/dev/null && rm -rf /var/lib/apt/lists/*\n"
	sum := sha256.Sum256([]byte(dockerfile))
	tag := "serverdock-script-test:" + strings.NewReplacer(":", "-", "/", "-").Replace(base) + "-" + hex.EncodeToString(sum[:4])
	v, _ := imageOnce.LoadOrStore(tag, &imageBuild{})
	b := v.(*imageBuild)
	b.once.Do(func() {
		if exec.Command("docker", "image", "inspect", tag).Run() == nil {
			b.tag = tag
			return
		}
		cmd := exec.Command("docker", "build", "-q", "-t", tag, "-")
		cmd.Stdin = strings.NewReader(dockerfile)
		out, err := cmd.CombinedOutput()
		if err != nil {
			b.err = fmt.Errorf("docker build for %s: %v\n%s", base, err, out)
			return
		}
		b.tag = tag
	})
	if b.err != nil {
		t.Fatal(b.err)
	}
	return b.tag
}

// forEachImage runs fn once per image, in parallel, each in its own subtest.
func forEachImage(t *testing.T, fn func(t *testing.T, image string)) {
	t.Helper()
	for _, img := range containerImages(t) {
		t.Run(strings.NewReplacer(":", "_", ".", "_").Replace(img), func(t *testing.T) {
			t.Parallel()
			fn(t, img)
		})
	}
}

// scenario is one run of a shell script body inside a container.
type scenario struct {
	files map[string][]byte // placed under /in (read-only), executable
	body  string            // shell, run after the prelude
	user  string            // docker --user; empty means root
	flags []string          // more docker run flags
	// timeout of the whole container run (default 3 minutes).
	timeout time.Duration
}

// scenarioResult is what a scenario left behind in /out.
type scenarioResult struct {
	t      *testing.T
	out    string
	rc     int
	stdout string
	stderr string
}

const scenarioPrelude = `set +e
umask 022
mkdir -p /out /stub
if [ "$(id -u)" = 0 ]; then
  cp /in/ca.pem /usr/local/share/ca-certificates/sd-test-ca.crt 2>/dev/null && update-ca-certificates >/dev/null 2>&1
fi
trap 'chmod -R a+rwX /out 2>/dev/null' EXIT
# run NAME CMD...: runs CMD with no input and keeps its output and status in /out.
run() { _n=$1; shift; "$@" >"/out/$_n.out" 2>"/out/$_n.err" </dev/null; echo $? >"/out/$_n.rc"; }
# put SRC DST MODE: install a file from /in.
put() { mkdir -p "$(dirname "$2")"; cp "/in/$1" "$2" && chmod "$3" "$2"; }
# Stand-ins for what a real host has and the container lacks.
mkdir -p /run/systemd/system
put systemctl /usr/bin/systemctl 0755
put apt-get-stub /usr/bin/apt-get 0755
`

func (s scenario) run(t *testing.T, image string) *scenarioResult {
	t.Helper()
	tag := testImage(t, image)
	tmp := t.TempDir()
	in, out := filepath.Join(tmp, "in"), filepath.Join(tmp, "out")
	// Every mode is set with Chmod, never left to the process umask: earlier in-process tests leave the
	// umask at 077, and a container user other than root (--user 1000:1000) must still read /in.
	chmod := func(p string, m os.FileMode) {
		if err := os.Chmod(p, m); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{tmp, in, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		chmod(d, 0o755)
	}
	chmod(out, 0o777)
	files := map[string][]byte{"systemctl": []byte(stubSystemctl), "apt-get-stub": []byte(stubAptGet), "ca.pem": nil}
	for k, v := range s.files {
		files[k] = v
	}
	files["run.sh"] = []byte(scenarioPrelude + s.body + "\n")
	for name, b := range files {
		p := filepath.Join(in, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		chmod(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
		// Scripts (anything that starts with a shebang) are 0755, data files 0644.
		if bytes.HasPrefix(b, []byte("#!")) || name == "run.sh" {
			chmod(p, 0o755)
		} else {
			chmod(p, 0o644)
		}
	}
	timeout := s.timeout
	if timeout == 0 {
		timeout = 3 * time.Minute
	}
	name := fmt.Sprintf("sdscript-%d-%d", os.Getpid(), containerSeq.Add(1))
	args := []string{"run", "--rm", "--name", name, "--network", "host", "-v", in + ":/in:ro", "-v", out + ":/out"}
	if s.user != "" {
		args = append(args, "--user", s.user)
	}
	args = append(args, s.flags...)
	args = append(args, tag, "sh", "/in/run.sh")
	containerSlots <- struct{}{}
	defer func() { <-containerSlots }()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var so, se bytes.Buffer
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	rc := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else {
			rc = -1
		}
	}
	if ctx.Err() != nil {
		exec.Command("docker", "rm", "-f", name).Run()
		t.Fatalf("the container run timed out after %s\nstdout:\n%s\nstderr:\n%s", timeout, so.String(), se.String())
	}
	return &scenarioResult{t: t, out: out, rc: rc, stdout: so.String(), stderr: se.String()}
}

// file returns a file the scenario left in /out ("" when there is none).
func (r *scenarioResult) file(name string) string {
	b, err := os.ReadFile(filepath.Join(r.out, name))
	if err != nil {
		return ""
	}
	return string(b)
}

func (r *scenarioResult) has(name string) bool {
	_, err := os.Stat(filepath.Join(r.out, name))
	return err == nil
}

// status is the exit status of a step started with run().
func (r *scenarioResult) status(name string) int {
	r.t.Helper()
	s := strings.TrimSpace(r.file(name + ".rc"))
	if s == "" {
		r.t.Fatalf("step %q left no status (the scenario stopped early)\nstdout:\n%s\nstderr:\n%s", name, r.stdout, r.stderr)
	}
	var n int
	fmt.Sscanf(s, "%d", &n)
	return n
}

// text is a step's stdout and stderr together.
func (r *scenarioResult) text(name string) string { return r.file(name+".out") + r.file(name+".err") }

// ---------------------------------------------------------------------------
// Stand-ins

const stubSystemctl = `#!/bin/sh
# Test stand-in for systemctl: is-enabled and is-active answer from files; everything else is logged.
echo "systemctl $*" >>/out/systemctl.log
case "$1" in
is-enabled) [ -f /stub/enabled ] ;;
is-active) [ -f /stub/active ] ;;
*) exit 0 ;;
esac
`

const stubAptGet = `#!/bin/sh
echo "apt-get $*" >>/out/apt.log
exit "$(cat /stub/apt-rc 2>/dev/null || echo 0)"
`

// stubBinaryText is what the tests install in place of the serverdock binary. Its behaviour comes
// from files in /stub (knobs), so one signed binary serves many scenarios.
func stubBinaryText(arch string, padding int) []byte {
	s := `#!/bin/sh
# test stand-in for the serverdock binary (` + arch + `)
mkdir -p /out
{ echo "ARGV $*"; echo "SELF $0"; echo "EUID $(id -u)"; echo "PATHENV $PATH"; } >>/out/stub.log
knob() { cat "/stub/$1" 2>/dev/null || echo "$2"; }
case "$1" in
version)
	printf '{\n  "format": 1,\n  "version": "%s",\n  "floor": "0.1.0"\n}\n' "$(knob version 0.1.0)"
	exit "$(knob version-rc 0)" ;;
verify-manifest) exit "$(knob verify-rc 0)" ;;
install)
	if [ "$2" = --check ]; then
		[ -f /etc/apt/keyrings/docker.asc ] && exit "$(knob check-rc-after-docker 0)"
		exit "$(knob check-rc 0)"
	fi
	stage=; prev=
	for a in "$@"; do [ "$prev" = --stage ] && stage=$a; prev=$a; done
	{
		echo "INSTALL stage=$stage"
		echo "STAGEINFO $(stat -c '%u:%a' "$stage" 2>/dev/null)"
		echo "STAGELS $(ls -A "$stage" 2>/dev/null | tr '\n' ' ')"
		echo "STDIN $(readlink /proc/self/fd/0)"
	} >>/out/stub.log
	case $stage in /var/lib/.serverdock-install.*) rm -rf "$stage" ;; esac
	exit "$(knob install-rc 0)" ;;
*) exit 0 ;;
esac
exit 0
`
	if padding > 0 {
		s += "#" + strings.Repeat("x", padding) + "\n"
	}
	return []byte(s)
}

// ---------------------------------------------------------------------------
// A signed release made with throwaway keys

type releaseOpts struct {
	version   string
	floor     string
	padding   int               // bytes added to each stub binary
	bins      map[string][]byte // arch -> binary; default the stub
	installSh []byte            // the install.sh the manifest lists (any bytes)
	dockerAsc []byte            // default build/docker.asc
	sign      *releasetest.Key  // default the first key
	keys      *testRelease      // use the keys of this release (so the same stamped script trusts it)
	rawManif  func(m []byte) []byte
}

// testRelease is a release directory with a signed manifest.
type testRelease struct {
	t        *testing.T
	dir      string
	version  string
	floor    string
	key      releasetest.Key // the current key
	key2     releasetest.Key // the next key
	manifest []byte
	sig      []byte
}

func readRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newTestRelease(t *testing.T, o releaseOpts) *testRelease {
	t.Helper()
	if o.version == "" {
		o.version = "0.1.0"
	}
	if o.floor == "" {
		o.floor = "0.1.0"
	}
	r := &testRelease{t: t, dir: t.TempDir(), version: o.version, floor: o.floor, key: releasetest.NewKey(t), key2: releasetest.NewKey(t)}
	if o.keys != nil {
		r.key, r.key2 = o.keys.key, o.keys.key2
	}
	for _, arch := range []string{"amd64", "arm64"} {
		b := o.bins[arch]
		if b == nil {
			b = stubBinaryText(arch, o.padding)
		}
		r.write("serverdock-linux-"+arch, b)
	}
	if o.installSh == nil {
		o.installSh = []byte("#!/bin/sh\n# the release's own install.sh (the tests run the stamped copy)\n")
	}
	if o.dockerAsc == nil {
		o.dockerAsc = readRepoFile(t, "build/docker.asc")
	}
	r.write("install.sh", o.installSh)
	r.write("docker.asc", o.dockerAsc)
	m, err := release.Generate(o.version, o.floor, r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if o.rawManif != nil {
		m = o.rawManif(m)
	}
	signer := r.key
	if o.sign != nil {
		signer = *o.sign
	}
	r.manifest, r.sig = m, signer.Sign(t, m)
	r.write("serverdock-release.txt", r.manifest)
	r.write("serverdock-release.txt.sig", r.sig)
	return r
}

func (r *testRelease) write(name string, b []byte) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), b, 0o755); err != nil {
		r.t.Fatal(err)
	}
}

func (r *testRelease) read(name string) []byte {
	r.t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		r.t.Fatal(err)
	}
	return b
}

// keyID is the id of one of the release's keys, as the wrapper names key files.
func keyIDOf(t *testing.T, k releasetest.Key) string {
	t.Helper()
	pub, err := release.ParsePublicKey(k.PublicPEM)
	if err != nil {
		t.Fatal(err)
	}
	id, err := release.KeyID(pub)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// stampedScript is build/install.sh stamped with this release's two keys and floor.
func (r *testRelease) stampedScript() []byte {
	r.t.Helper()
	return stampWith(r.t, r.key, r.key2, r.floor)
}

func stampWith(t *testing.T, k1, k2 releasetest.Key, floor string) []byte {
	t.Helper()
	out, err := release.StampInstaller(readRepoFile(t, "build/install.sh"), k1.PublicPEM, k2.PublicPEM, floor)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// ---------------------------------------------------------------------------
// The local HTTPS release server

type relServer struct {
	*httptest.Server
	main  *testRelease
	caPEM []byte
	mu    sync.Mutex
	paths []string
	rels  map[string]*serverRelease   // by prefix ("" is the main release)
	extra map[string]http.HandlerFunc // exact URL path -> handler, before the release files
}

// serverRelease is a release served under a path prefix, at /<prefix>/latest/download/ and
// /<prefix>/download/v<version>/ (and the versions in aliases).
type serverRelease struct {
	rel     *testRelease
	aliases []string
}

// newRelServer serves rel at /latest/download/ and /download/v<version>/, the layout of a GitHub release
// (plan 0009 D22), over HTTPS with a certificate from a throwaway CA for 127.0.0.1 and localhost. More
// releases can be added under a path prefix (the script's --base-url then ends in that prefix).
func newRelServer(t *testing.T, rel *testRelease) *relServer {
	t.Helper()
	s := &relServer{main: rel, rels: map[string]*serverRelease{"": {rel: rel}}, extra: map[string]http.HandlerFunc{}}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "serverdock script test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	leafKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leafTmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")}, DNSNames: []string{"localhost"}}
	leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	s.caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.Server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}}
	s.Server.StartTLS()
	t.Cleanup(s.Server.Close)
	return s
}

// add serves another release under /<prefix>/...; aliases are more versions it is served for.
func (s *relServer) add(prefix string, rel *testRelease, aliases ...string) {
	s.mu.Lock()
	s.rels[prefix] = &serverRelease{rel: rel, aliases: aliases}
	s.mu.Unlock()
}

func (s *relServer) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.paths = append(s.paths, r.URL.Path)
	h := s.extra[r.URL.Path]
	s.mu.Unlock()
	if h != nil {
		h(w, r)
		return
	}
	name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	s.mu.Lock()
	defer s.mu.Unlock()
	for prefix, sr := range s.rels {
		root := ""
		if prefix != "" {
			root = "/" + prefix
		}
		ok := r.URL.Path == root+"/latest/download/"+name || r.URL.Path == root+"/download/v"+sr.rel.version+"/"+name
		for _, a := range sr.aliases {
			ok = ok || r.URL.Path == root+"/download/v"+a+"/"+name
		}
		if !ok || name == "" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(sr.rel.dir, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		w.Write(b)
		return
	}
	http.NotFound(w, r)
}

// handle replaces the answer for one exact URL path (for example "/p1/latest/download/serverdock-release.txt").
func (s *relServer) handle(path string, h http.HandlerFunc) {
	s.mu.Lock()
	s.extra[path] = h
	s.mu.Unlock()
}

// requests lists the paths asked for so far.
func (s *relServer) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

// asked reports whether a request path under prefix ended with this file name.
func (s *relServer) asked(prefix, name string) bool {
	root := ""
	if prefix != "" {
		root = "/" + prefix
	}
	for _, p := range s.requests() {
		if strings.HasPrefix(p, root+"/") && strings.HasSuffix(p, "/"+name) {
			return true
		}
	}
	return false
}

// base is the --base-url for the main release; baseFor(prefix) for one added under a prefix.
func (s *relServer) base() string { return s.URL }

func (s *relServer) baseFor(prefix string) string {
	if prefix == "" {
		return s.URL
	}
	return s.URL + "/" + prefix
}

// files returns the standard scenario input for a script run: the stamped script and the CA.
func (s *relServer) files() map[string][]byte {
	return map[string][]byte{"install.sh": s.main.stampedScript(), "ca.pem": s.caPEM}
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// runCmd runs a command on this machine (static checks only) and returns its combined output.
func runCmd(t *testing.T, name string, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

// runCmdEnv is runCmd with extra environment variables.
func runCmdEnv(t *testing.T, env []string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
