//go:build integration

package main

// Database access as a person uses it (plan 0043, D): databases.create, open_access, a
// client from outside with the connection string the panel shows, close_access. On one
// machine a client is a container on the default bridge, which every build refuses; a
// testhooks build takes the bridge off that list, and the list of allowed addresses still
// decides.

import (
	"context"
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

func TestIntegrationDatabaseAccessFromOutside(t *testing.T) {
	if os.Getenv("SD_TEST_DATABASES") == "" {
		t.Skip("SD_TEST_DATABASES is not set (needs the images of the five database engines)")
	}
	docker := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gateway := docker("network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}")

	base := testbin.ShortDir(t)
	r := &dbRig{t: t, data: filepath.Join(base, "data")}
	// What the clients read, apart from the server's own private directory: the CA file, and
	// how ClickHouse's client is given it.
	files := testbin.ShortDir(t)
	if err := os.Chmod(files, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(r.data, 0o700); err != nil {
		t.Fatal(err)
	}
	file := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(files, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file("client.xml", "<config><openSSL><client><caConfig>/sd/ca.pem</caConfig><loadDefaultCAFile>false</loadDefaultCAFile>"+
		"<verificationMode>strict</verificationMode><invalidCertificateHandler><name>RejectCertificateHandler</name></invalidCertificateHandler></client></openSSL></config>")

	srv, release := testbin.ReserveAddrs(t, 2)
	args := []string{"server", "--data", r.data, "--control-socket", filepath.Join(base, "cp.sock"), "--listen", srv[0], "--https-listen", srv[1],
		"--docker-socket", "/var/run/docker.sock", "--app-subnet", "10.231.244.0/24", "--project-pool", "10.232.244.0/24"}
	release()
	r.proc = testbin.Start(t, testbin.Options{Args: args, Env: []string{"SERVERDOCK_TESTHOOK_PORT_PEER=" + gateway}})
	var instance string
	var clients []string
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", r.proc.Logs())
		}
		if len(clients) > 0 {
			_ = exec.Command("docker", append([]string{"rm", "-f", "-v"}, clients...)...).Run()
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
	if err := r.proc.WaitLog("control plane listening", 30*time.Second); err != nil {
		t.Fatal(err)
	}
	r.scan(`SELECT value FROM meta WHERE key = 'install_id'`, &instance)
	_, httpsPort, _ := strings.Cut(srv[1], ":")
	r.admin, r.authed = newAdminSession(t, "127.0.0.1:"+httpsPort, r.data), time.Now()

	for _, e := range []struct {
		engine, image, passVar string
		// argv is the client's command line for the shown connection string.
		argv          func(url string, port int) []string
		answer        string // what a signed-in client prints
		wrongPassword string // what the database says to a wrong one
	}{
		{"postgres", "postgres:17.6-alpine", "POSTGRES_PASSWORD",
			func(url string, _ int) []string { return []string{"psql", url, "-Atc", "select 1"} },
			"1", "password authentication failed"},
		{"mysql", "mysql:8.4.6", "MYSQL_PASSWORD",
			func(url string, port int) []string {
				// The client takes no URL: its options are the ones the string names.
				password, _, _ := strings.Cut(strings.TrimPrefix(url, "mysql://app:"), "@")
				return []string{"env", "MYSQL_PWD=" + password, "mysql", "--protocol=TCP", "-h", gateway, "-P", strconv.Itoa(port), "-u", "app",
					"--ssl-mode=VERIFY_CA", "--ssl-ca=/sd/ca.pem", "--connect-timeout=10", "-N", "-B", "-e", "select 1", "app"}
			},
			"1", "Access denied"},
		{"redis", "redis:7.4.5-alpine", "REDIS_PASSWORD",
			func(url string, _ int) []string {
				return []string{"timeout", "20", "redis-cli", "-u", url, "--cacert", "/sd/ca.pem", "ping"}
			},
			"PONG", "WRONGPASS"},
		{"mongodb", "mongo:8.0.40", "MONGO_INITDB_ROOT_PASSWORD",
			func(url string, _ int) []string {
				return []string{"env", "HOME=/tmp", "mongosh", url, "--quiet", "--eval", "db.adminCommand({ping:1}).ok"}
			},
			"1", "Authentication failed"},
		{"clickhouse", "clickhouse/clickhouse-server:26.8.73-alpine", "CLICKHOUSE_PASSWORD",
			func(url string, _ int) []string {
				return []string{"clickhouse-client", url, "--config-file", "/sd/client.xml", "--connect_timeout", "10", "--query", "select 1"}
			},
			"1", "Authentication failed"},
	} {
		ok := t.Run(e.engine, func(t *testing.T) {
			r.t = t
			ref := "k43o/" + e.engine
			client := docker("run", "-d", "--network", "bridge", "-v", files+":/sd:ro", "--entrypoint", "sleep", e.image, "900")
			clients = append(clients, client)
			clientIP := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", client)

			r.must("databases.create", "", map[string]any{"project": "k43o", "name": e.engine, "engine": e.engine, "deploy": true})
			r.settled()
			var status string
			r.scan(`SELECT d.status || ' ' || ifnull(d.reason, '') FROM deploys d JOIN services s ON s.id = d.service_id WHERE s.name = ? ORDER BY d.number DESC LIMIT 1`, &status, e.engine)
			if !strings.HasPrefix(status, "succeeded") {
				t.Fatalf("the deploy of %s: %s", ref, status)
			}

			addrs, releasePort := testbin.ReserveAddrs(t, 1)
			_, digits, _ := strings.Cut(addrs[0], ":")
			port, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatal(err)
			}
			releasePort()
			// A first start can take a while to answer, and the deploy is done a moment
			// before the server has seen its container.
			open := map[string]any{"service": ref, "public_port": port, "allow": []string{clientIP}, "names": []string{gateway}}
			r.wait(ref+" to be opened", 3*time.Minute, func() bool {
				code, out := r.call("databases.open_access", "", open)
				if code == 200 {
					return true
				}
				why, _ := out["error_message"].(string)
				if !strings.Contains(why, "no running container") && !strings.Contains(why, "could not be checked") {
					t.Fatalf("databases.open_access: HTTP %d: %s", code, why)
				}
				t.Log(why)
				return false
			})

			// What a person takes from the panel: the string, the password and the CA.
			password, _ := r.must("services.env_reveal", "", map[string]any{"service": ref, "name": e.passVar})["value"].(string)
			ca, _ := r.must("databases.access_ca", "", map[string]any{"service": ref})["pem"].(string)
			file("ca.pem", ca)
			var shown string
			list, _ := r.must("ports.list", "", map[string]any{"service": ref})["ports"].([]any)
			for _, p := range list {
				db, _ := p.(map[string]any)["database"].(map[string]any)
				shown, _ = db["url"].(string)
			}
			if password == "" || !strings.Contains(shown, gateway+":"+digits) || !strings.Contains(shown, "<password>") {
				t.Fatalf("the connection string %q", shown)
			}
			connect := func(password string) (string, error) {
				url := strings.NewReplacer("<password>", password, "serverdock-mysql-ca.pem", "/sd/ca.pem", "serverdock-ca.pem", "/sd/ca.pem").Replace(shown)
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				out, err := exec.CommandContext(ctx, "docker", append([]string{"exec", client}, e.argv(url, port)...)...).CombinedOutput()
				return strings.TrimSpace(string(out)), err
			}
			signsIn := func(when string) {
				t.Helper()
				var out string
				var err error
				for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
					out, err = connect(password)
					lines := strings.Split(out, "\n")
					if err == nil && lines[len(lines)-1] == e.answer {
						return
					}
					if time.Now().After(end) {
						t.Fatalf("%s: the right password: %v: %s", when, err, out)
					}
				}
			}
			signsIn("opened")
			out, _ := connect("not-the-password-of-this-database")
			if !strings.Contains(out, e.wrongPassword) || slices.Contains(strings.Split(out, "\n"), e.answer) {
				t.Errorf("a wrong password: %s", out)
			}
			// A new version of the database keeps its access.
			if e.engine == "postgres" {
				r.must("services.deploy", "", map[string]any{"service": ref})
				r.settled()
				signsIn("after a deploy")
			}

			r.must("databases.close_access", "", map[string]any{"service": ref})
			if out, err := connect(password); err == nil && slices.Contains(strings.Split(out, "\n"), e.answer) {
				t.Errorf("closed, and the client still signs in: %s", out)
			}
			if got := listening(t, r.proc.Cmd.Process.Pid); slices.Contains(got, "tcp:"+digits) {
				t.Errorf("closed, and the server still listens: %v", got)
			}
			// One database at a time fits the machine.
			r.must("services.delete", ref, map[string]any{"service": ref})
			r.settled()
			docker("rm", "-f", "-v", client)
		})
		r.t = t
		if !ok {
			break
		}
	}
}
