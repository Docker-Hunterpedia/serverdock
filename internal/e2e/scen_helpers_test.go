package e2e

import (
	"archive/tar"
	"compress/gzip"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ---- parsers (tested in helpers_pure_test.go) ----

// extractCopyCommand cuts the documented copy command out of an update printout: the line "umask 077" and the
// two lines after it (the ssh line ends in a backslash). Nothing in it is changed here.
func extractCopyCommand(printout string) (string, error) {
	lines := strings.Split(printout, "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == "umask 077" && i+2 < len(lines) {
			cmd := strings.Join(lines[i:i+3], "\n")
			if strings.Contains(cmd, "--exclude=./bin") && strings.Contains(cmd, "age") {
				return cmd, nil
			}
		}
	}
	return "", errors.New("the printout has no copy command")
}

var scoreRe = regexp.MustCompile(`Overall exposure level for [^:]+: ([0-9]+(?:\.[0-9]+)?)`)

func parseAnalyzeScore(out string) (float64, bool) {
	m := scoreRe.FindStringSubmatch(out)
	if m == nil {
		return 0, false
	}
	v, err := strconv.ParseFloat(m[1], 64)
	return v, err == nil
}

// parseBaseline reads "runner score" lines; # starts a comment.
func parseBaseline(text string) map[string]float64 {
	out := map[string]float64{}
	for _, l := range strings.Split(text, "\n") {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		if v, err := strconv.ParseFloat(f[1], 64); err == nil {
			out[f[0]] = v
		}
	}
	return out
}

// tarGzContents reads every regular file of a .tar.gz into memory (a support bundle is small).
func tarGzContents(path string) (map[string][]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(zr)
	out := map[string][]byte{}
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if hd.Typeflag != tar.TypeReg {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 64<<20))
		if err != nil {
			return nil, err
		}
		out[hd.Name] = b
	}
}

// ---- the test app and the server's flags ----

// prepareApp starts a local registry on 127.0.0.1:5000 and pushes the test app image to it (as the CI jobs that
// deploy for real do). The server then runs with --allow-loopback-registry.
func (h *host) prepareApp() {
	h.t.Helper()
	if h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "docker", "inspect", "sd-registry").Code != 0 {
		h.must(h.run(opts{Timeout: 10 * time.Minute}, "sudo", "-n", "docker", "run", "-d", "--name", "sd-registry", "--restart=always", "-p", "127.0.0.1:5000:5000", regImage), "starting the local registry")
	}
	h.waitFor("the local registry", time.Minute, time.Second, func() bool {
		return h.run(opts{Silent: true, Timeout: 10 * time.Second}, "curl", "-fsS", "http://127.0.0.1:5000/v2/").Code == 0
	})
	h.must(h.run(opts{Timeout: 10 * time.Minute}, "sudo", "-n", "docker", "build", "-t", appImage, filepath.Join(h.set.Dir, "testapp")), "building the test app image")
	h.must(h.run(opts{Timeout: 10 * time.Minute}, "sudo", "-n", "docker", "push", appImage), "pushing the test app image")
}

const appFlags = "--tls-issuer internal --allow-loopback-registry"

// setServerEnv changes /etc/serverdock/server.env the way an operator does (edit, then restart). The file keeps its
// owner and mode: it is rewritten in place.
func (h *host) setServerEnv(flags string) {
	h.t.Helper()
	content := "# ServerDock server flags. Edited by the end-to-end scenario.\nSERVERDOCK_FLAGS=" + flags + "\n"
	h.must(h.run(opts{Stdin: content}, "sudo", "-n", "sh", "-c", "cat > "+serverEnv), "writing server.env")
}

func (h *host) restartAndWait() {
	h.t.Helper()
	h.must(h.sudo("systemctl", "restart", "serverdock"), "systemctl restart serverdock")
	time.Sleep(2 * time.Second)
	h.waitReady(3 * time.Minute)
}

// startViaCLI stops the service and starts it the way an operator does, with `sudo serverdock start`, which waits
// for this start's outcome. It returns the command's result; a caller that expects another outcome than a start
// to READY looks at the result itself.
func (h *host) startViaCLI() result {
	h.t.Helper()
	h.must(h.sudo("systemctl", "stop", "serverdock"), "systemctl stop serverdock")
	return h.sd("start")
}

// restartViaCLI is startViaCLI for a start that must succeed (exit 0, "ServerDock is running.").
func (h *host) restartViaCLI() result {
	h.t.Helper()
	r := h.must(h.startViaCLI(), "sudo serverdock start")
	h.expectText(r, "serverdock start", "ServerDock is running")
	return r
}

// firstAdmin signs the first administrator up with the setup token (read from its file, never printed).
func (h *host) firstAdmin() (*panel, *account) {
	h.t.Helper()
	tok := h.setupToken()
	acc := &account{}
	p := newPanel(acc)
	if req, err := p.setupRequired(); err != nil || !req {
		h.t.Fatalf("the panel does not ask for setup: %v %v", req, err)
	}
	if err := p.setup(tok); err != nil {
		h.t.Fatalf("first sign-up: %v", err)
	}
	h.registerSecrets(p, acc)
	return p, acc
}

// registerSecrets makes the password, the TOTP seed and the recovery codes of a sign-up secrets that must never be
// printed, logged or put in a bundle.
func (h *host) registerSecrets(p *panel, acc *account) {
	h.addSecret("admin password", acc.Pass)
	h.addSecret("TOTP seed", acc.Secret)
	for i, c := range p.recovery {
		h.addSecret(fmt.Sprintf("recovery code %d", i+1), c)
	}
}

// appWithDomain deploys the test app (published on hostPort) and gives it a domain on the internal issuer.
func (h *host) appWithDomain(p *panel, name string, hostPort int, domain string) {
	h.t.Helper()
	ref, err := p.createApp(name, hostPort, "/", true)
	if err != nil {
		h.t.Fatal(err)
	}
	if err := p.waitDeploy(ref, 5*time.Minute); err != nil {
		h.t.Fatal(err)
	}
	if err := p.addDomain(name, domain); err != nil {
		h.t.Fatalf("domains.add: %v", err)
	}
	h.waitFor("a certificate from the internal issuer for "+domain, time.Minute, 3*time.Second, func() bool {
		var l struct {
			Domains []struct{ Name, Issuer string } `json:"domains"`
		}
		if err := p.action("domains.list", nil, &l); err != nil {
			return false
		}
		for _, d := range l.Domains {
			if d.Name == domain && d.Issuer != "" {
				return true
			}
		}
		return false
	})
}

// publicPortGet asks the app on its public_port. That port is served by the proxy inside the ServerDock process, so it
// answers only while ServerDock runs.
func publicPortGet(port int) func() error {
	return httpGetOK(shortClient(), fmt.Sprintf("http://127.0.0.1:%d/cgi-bin/id", port), "", appMarker)
}

// containerGet asks the container straight at its address on the app network (port 8080): no ServerDock and no
// Docker-published port is in the path.
func containerGet(ip string) func() error {
	return httpGetOK(shortClient(), "http://"+ip+":8080/cgi-bin/id", "", appMarker)
}

// domainGet asks for the app by its domain through the proxy on :443. The connection is verified: the certificate
// must be for `domain` and chain to one of the CA files of DATA (Caddy's internal root, DATA/pki's CA), read as root.
func (h *host) domainGet(domain string) func() error {
	h.t.Helper()
	pool := x509.NewCertPool()
	n := 0
	for _, f := range []string{dataDir + "/caddy/pki/authorities/local/root.crt", dataDir + "/pki/ca.crt"} {
		if pemBytes := h.readRoot(f); pemBytes != "" && pool.AppendCertsFromPEM([]byte(pemBytes)) {
			n++
		}
	}
	if n == 0 {
		h.t.Fatalf("no CA certificate under %s/caddy/pki or %s/pki to verify the domain's certificate with", dataDir, dataDir)
	}
	c := &http.Client{Timeout: 2 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{ServerName: domain, RootCAs: pool, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true}}
	return httpGetOK(c, "https://127.0.0.1/cgi-bin/id", domain, appMarker)
}

// waitServing waits until a probe answers.
func (h *host) waitServing(what string, limit time.Duration, probe func() error) {
	h.t.Helper()
	h.waitFor(what, limit, time.Second, func() bool { return probe() == nil })
}

// processRSSkB is the resident memory of a process in kB, read as root.
func (h *host) processRSSkB(pid int) int {
	r := h.run(opts{Silent: true, Timeout: time.Minute}, "sudo", "-n", "sh", "-c", fmt.Sprintf("grep -m1 '^VmRSS:' /proc/%d/status", pid))
	f := strings.Fields(r.Out)
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

// runWithPTY runs a command with a pseudo terminal as its controlling terminal (util-linux `script`) and feeds
// `input` to it after `delay`. It is for the prompts that read /dev/tty (uninstall --purge asks for the host name).
func (h *host) runWithPTY(cmdline, input string, delay time.Duration) result {
	script := fmt.Sprintf("{ sleep %d; printf '%%s\\n' %s; sleep 1; } | script -qec %s /dev/null", int(delay.Seconds()), shq(input), shq(cmdline))
	return h.run(opts{Timeout: 20 * time.Minute}, "sh", "-c", script)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
