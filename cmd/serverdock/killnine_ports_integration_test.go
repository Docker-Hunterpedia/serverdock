//go:build integration

package main

// kill -9 with public ports open (plan 0043, M2): the real binary with the test hooks, the
// real Docker and the local registry. An app has a TCP and a UDP port and a Postgres is open
// to one address, each with a connection on it, and one more port is closed where the server
// has not been told yet. After SIGKILL and a fresh start: the app's ports answer by
// themselves, the database's port stays closed until its check has passed and then lets in
// the listed address only, and nothing listens that was not asked for.
//
// The ports refuse every address of this server and every Docker network, so the testhooks
// build is told one client's address (porthook_on.go).

import (
	"bufio"
	"database/sql"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/testbin"
)

// held is a client in a container whose connection stays open.
type held struct {
	t     *testing.T
	in    io.WriteCloser
	lines chan string
}

func hold(t *testing.T, container string, argv ...string) *held {
	t.Helper()
	cmd := exec.Command("docker", append([]string{"exec", "-i", container}, argv...)...)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	h := &held{t: t, in: in, lines: make(chan string, 100)}
	go func() {
		for s := bufio.NewScanner(out); s.Scan(); {
			h.lines <- s.Text()
		}
		close(h.lines)
	}()
	t.Cleanup(func() { in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return h
}

// says sends a line and waits for one that has want in it.
func (h *held) says(line, want string) {
	h.t.Helper()
	if _, err := io.WriteString(h.in, line+"\n"); err != nil {
		h.t.Fatal(line, err)
	}
	for end := time.After(20 * time.Second); ; {
		select {
		case got, ok := <-h.lines:
			if !ok {
				h.t.Fatalf("the connection ended without %q", want)
			}
			if strings.Contains(got, want) {
				return
			}
		case <-end:
			h.t.Fatalf("no %q", want)
		}
	}
}

// listening is every port the process listens on: TCP, and UDP sockets with no peer.
func listening(t *testing.T, pid int) []string {
	t.Helper()
	mine := map[string]bool{}
	fds, err := os.ReadDir("/proc/" + strconv.Itoa(pid) + "/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if to, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/fd/" + fd.Name()); err == nil {
			if inode, ok := strings.CutPrefix(to, "socket:["); ok {
				mine[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}
	var out []string
	for _, file := range []struct{ name, proto, state string }{{"tcp", "tcp", "0A"}, {"tcp6", "tcp", "0A"}, {"udp", "udp", "07"}, {"udp6", "udp", "07"}} {
		raw, err := os.ReadFile("/proc/net/" + file.name)
		if errors.Is(err, os.ErrNotExist) {
			continue // a kernel without IPv6
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != file.state || !mine[f[9]] {
				continue
			}
			_, hex, _ := strings.Cut(f[1], ":")
			port, err := strconv.ParseUint(hex, 16, 16)
			if err != nil {
				t.Fatal(line, err)
			}
			out = append(out, file.proto+":"+strconv.FormatUint(port, 10))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestKillNinePublicPorts(t *testing.T) {
	const pg = "postgres:17.6-alpine" // the version databases.create runs
	app := os.Getenv("SD_TEST_APP_IMAGE")
	if app == "" {
		t.Skip("SD_TEST_APP_IMAGE is not set")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker CLI")
	}
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// The app: the test app's image with a TCP echo on 9001 and a UDP answer on 9002.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+app+"\n"+
		`CMD ["sh", "-c", "nc -lk -p 9001 -e cat & (while true; do nc -u -l -p 9002 -e echo pong; done) & exec httpd -f -p 8080 -h /www"]`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	registry, _, _ := strings.Cut(app, "/")
	image := registry + "/sd-43k-ports:1"
	docker("build", "-q", "-t", image, dir)
	docker("push", "-q", image)
	t.Cleanup(func() { _ = exec.Command("docker", "image", "rm", "-f", image).Run() })

	// Two addresses that are not this server's: the second is on no allowlist.
	client := func(image string) (id, ip string) {
		t.Helper()
		id = docker("run", "-d", "--network", "bridge", "--entrypoint", "sleep", image, "900")
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", id).Run() })
		return id, docker("inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}", id)
	}
	gateway := docker("network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}")
	cli, cliIP := client(app)
	stranger, _ := client(app)
	psqlC, psqlIP := client(pg)
	psqlStranger, _ := client(pg)

	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, release := testbin.ReserveAddrs(t, 2)
	_, httpsPort, _ := net.SplitHostPort(srv[1])
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--allow-loopback-registry", "--app-subnet", "10.231.243.0/24", "--project-pool", "10.232.243.0/24"}
	release()
	env := []string{"SERVERDOCK_TESTHOOK_PORT_PEER=" + cliIP}
	var instance string
	t.Cleanup(func() {
		if t.Failed() && r.proc != nil {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if instance == "" {
			return
		}
		label := "label=serverdock.instance=" + instance
		for _, k := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f", "-v"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}, {{"network", "ls", "-q"}, {"network", "rm"}}} {
			out, _ := exec.Command("docker", append(k[0], "--filter", label)...).Output()
			for _, id := range strings.Fields(string(out)) {
				_ = exec.Command("docker", append(k[1], id)...).Run()
			}
		}
	})
	r.proc = testbin.Start(t, testbin.Options{Args: args, Env: env})
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+httpsPort, r.data), time.Now()

	r.must("services.create", "", map[string]any{"project": "k43p", "name": "web", "image_ref": image, "container_port": 8080, "deploy": true})
	r.must("databases.create", "", map[string]any{"project": "k43p", "name": "pg", "engine": "postgres", "deploy": true})
	r.settled()
	for _, name := range []string{"web", "pg"} {
		var status string
		r.scan(`SELECT d.status || ' ' || ifnull(d.reason, '') FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = ? ORDER BY d.number DESC LIMIT 1`, &status, name)
		if !strings.HasPrefix(status, "succeeded") {
			t.Fatalf("the deploy of %s: %s", name, status)
		}
	}
	// What listens with no public port: everything else must be one that was asked for.
	baseline := listening(t, r.proc.Cmd.Process.Pid)

	ports, releasePorts := testbin.ReserveAddrs(t, 4)
	number := func(i int) int {
		_, p, _ := net.SplitHostPort(ports[i])
		n, _ := strconv.Atoi(p)
		return n
	}
	tcp, udp, gone, db := number(0), number(1), number(2), number(3)
	releasePorts()
	for _, p := range []struct {
		proto             string
		public, container int
	}{{"tcp", tcp, 9001}, {"udp", udp, 9002}, {"tcp", gone, 9001}} {
		r.must("ports.set", "", map[string]any{"service": "k43p/web", "proto": p.proto, "public_port": p.public, "container_port": p.container, "allow": []string{cliIP}})
	}
	// The deploy is done a moment before the server has seen its container.
	r.wait("the database's container to be seen", time.Minute, func() bool {
		code, out := r.call("databases.open_access", "", map[string]any{"service": "k43p/pg", "public_port": db, "allow": []string{psqlIP}, "names": []string{gateway}})
		if code != 200 && !strings.Contains(out["error_message"].(string), "no running container") {
			t.Fatalf("databases.open_access: HTTP %d: %v", code, out["error_message"])
		}
		return code == 200
	})

	// answers is what a new connection from a client gets, "" for nothing.
	answers := func(container, proto string, port int) string {
		udpFlag := ""
		if proto == "udp" {
			udpFlag = "-u "
		}
		out, _ := exec.Command("docker", "exec", container, "sh", "-c", "echo hello | timeout 3 nc "+udpFlag+"-w 1 "+gateway+" "+strconv.Itoa(port)+" 2>/dev/null").Output()
		return strings.TrimSpace(string(out))
	}
	serves := func(when string, port int, proto, want string) {
		t.Helper()
		got := ""
		r.wait(when+": "+proto+" port "+strconv.Itoa(port), time.Minute, func() bool { got = answers(cli, proto, port); return got == want })
	}
	password, _ := r.must("services.env_reveal", "", map[string]any{"service": "k43p/pg", "name": "POSTGRES_PASSWORD"})["value"].(string)
	var dbName string
	r.scan(`SELECT db_name FROM databases`, &dbName)
	conn := []string{"env", "PGPASSWORD=" + password, "PGCONNECT_TIMEOUT=3", "psql",
		"host=" + gateway + " port=" + strconv.Itoa(db) + " user=app dbname=" + dbName + " sslmode=require", "-At"}
	query := func(container string) (string, error) {
		out, err := exec.Command("docker", append(append([]string{"exec", container}, conn...), "-c", "SELECT 'in'")...).CombinedOutput()
		return strings.TrimSpace(string(out)), err
	}
	opens := func(when string) {
		t.Helper()
		r.wait(when+": the database's port", 2*time.Minute, func() bool { out, err := query(psqlC); return err == nil && out == "in" })
	}
	// outsiders: the second address is on no list.
	outsiders := func(when string) {
		t.Helper()
		if got := answers(stranger, "tcp", tcp) + answers(stranger, "udp", udp); got != "" {
			t.Errorf("%s: an address that is not listed got %q from the app's ports", when, got)
		}
		if out, err := query(psqlStranger); err == nil {
			t.Errorf("%s: an address that is not listed reached the database: %q", when, out)
		}
	}
	listens := func(when string, numbers ...string) {
		t.Helper()
		want := slices.Clone(baseline)
		want = append(want, numbers...)
		slices.Sort(want)
		if got := listening(t, r.proc.Cmd.Process.Pid); !slices.Equal(got, want) {
			t.Errorf("%s: the server listens on %v, want %v", when, got, want)
		}
	}
	appPorts := []string{"tcp:" + strconv.Itoa(tcp), "udp:" + strconv.Itoa(udp)}
	dbPort := "tcp:" + strconv.Itoa(db)

	serves("before the kill", tcp, "tcp", "hello")
	serves("before the kill", udp, "udp", "pong")
	serves("before the kill", gone, "tcp", "hello")
	opens("before the kill")
	outsiders("before the kill")

	// A connection on each, open when the server dies.
	onTCP := hold(t, cli, "nc", gateway, strconv.Itoa(tcp))
	onTCP.says("one", "one")
	onUDP := hold(t, cli, "nc", "-u", gateway, strconv.Itoa(udp))
	onUDP.says("one", "pong")
	onDB := hold(t, psqlC, conn...)
	onDB.says("SELECT 'one';", "one")
	onGone := hold(t, cli, "nc", gateway, strconv.Itoa(gone))
	onGone.says("one", "one")

	// The database stops answering, so that the check of the next start cannot pass yet.
	var pgService int64
	r.scan(`SELECT id FROM services WHERE name = 'pg'`, &pgService)
	pgContainer := docker("ps", "-q", "--filter", "label=serverdock.instance="+instance, "--filter", "label=serverdock.service="+strconv.FormatInt(pgService, 10))
	docker("kill", "--signal", "STOP", pgContainer)
	// Docker reports the signal and the server reads its ports again: that ends before the row goes.
	time.Sleep(3 * time.Second)
	// A port closed with its row written and the forwarder not yet told.
	// Beside the running server, which the store's own lock would refuse.
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(r.data, "serverdock.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`DELETE FROM port_forwards WHERE public_port = ?`, gone)
	_ = raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	onGone.says("two", "two") // still forwarded: the server does not know yet
	if err := r.proc.Cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.proc.Wait(10 * time.Second); err != nil {
		t.Fatal(err)
	}

	r.proc = testbin.Start(t, testbin.Options{Args: args, Env: env})
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	// Nobody does anything: the app's ports come back by themselves.
	serves("after the restart", tcp, "tcp", "hello")
	serves("after the restart", udp, "udp", "pong")
	// The database has not passed its check, for as long as it does not answer.
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(500 * time.Millisecond) {
		if slices.Contains(listening(t, r.proc.Cmd.Process.Pid), dbPort) {
			t.Fatal("the database's port is open before its check has passed")
		}
	}
	listens("while the database is checked", appPorts...)
	if got := answers(cli, "tcp", gone); got != "" {
		t.Errorf("the closed port answers %q after the restart", got)
	}

	docker("kill", "--signal", "CONT", pgContainer)
	opens("after the check")
	outsiders("after the restart")
	listens("at the end", append(appPorts, dbPort)...)
	if got := answers(cli, "tcp", gone); got != "" {
		t.Errorf("the closed port answers %q", got)
	}
}
