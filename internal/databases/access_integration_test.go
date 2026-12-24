//go:build integration

package databases

// The refusal checks against the real images, and their own clients through the TLS that
// ends in front of them (plan 0043, D). The relay stands for the agent's forwarder.

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/portca"
)

const (
	pgImage    = "postgres:17.6-alpine"
	redisImage = "redis:7.4.5-alpine"
	mongoImage = "mongo:8.0.40"
	chImage    = "clickhouse/clickhouse-server:26.8.73-alpine"
)

func docker(t *testing.T, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// start runs a database and returns its address on the bridge network.
func start(t *testing.T, name, image, port string, env []string, cmd ...string) string {
	t.Helper()
	name = "sd-43d3-" + name
	docker(t, "rm", "-fv", name)
	args := []string{"run", "-d", "--name", name}
	for _, e := range env {
		args = append(args, "-e", e)
	}
	if out, err := docker(t, append(append(args, image), cmd...)...); err != nil {
		t.Fatal(out, err)
	}
	t.Cleanup(func() { docker(t, "rm", "-fv", name) })
	ip, err := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	if err != nil || ip == "" {
		t.Fatal(ip, err)
	}
	return net.JoinHostPort(ip, port)
}

// ready runs the checks until the database answers them one way or the other.
func ready(t *testing.T, a Access) error {
	t.Helper()
	var d net.Dialer
	var err error
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(2 * time.Second) {
		if err = CheckRefused(context.Background(), d.DialContext, a); err == nil || errors.Is(err, ErrNotRefused) {
			// The images start a first server that only listens inside: an answer is final.
			return err
		}
	}
	t.Fatal("never answered:", err)
	return nil
}

// relay ends TLS in front of target, as the forwarder does, and returns its loopback port.
func relay(t *testing.T, h portca.Handshake, target string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			raw, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer raw.Close()
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				raw.SetDeadline(time.Now().Add(10 * time.Second))
				c, err := h(ctx, raw)
				if err != nil {
					return
				}
				raw.SetDeadline(time.Time{})
				db, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer db.Close()
				go func() { io.Copy(db, c); db.Close() }()
				io.Copy(c, db)
				c.Close()
			}()
		}
	}()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

func TestIntegrationRefusalsAndTLSClients(t *testing.T) {
	const pw = "long-enough-password-for-tests"
	ca, err := portca.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{
		"ca.pem": string(ca.CertPEM()),
		"client.xml": "<config><openSSL><client><caConfig>/sd/ca.pem</caConfig><loadDefaultCAFile>false</loadDefaultCAFile>" +
			"<verificationMode>strict</verificationMode><invalidCertificateHandler><name>RejectCertificateHandler</name></invalidCertificateHandler></client></openSSL></config>",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	client := func(image, env string, cmd ...string) (string, error) {
		t.Helper()
		return docker(t, append([]string{"run", "--rm", "--name", "sd-43d3-client", "--network", "host", "-v", dir + ":/sd:ro", "-e", env, "--entrypoint", cmd[0], image}, cmd[1:]...)...)
	}
	// shown is the connection string the panel shows, as ports.list builds it, with the
	// password and the CA file put in.
	shown := func(engine, port string) string {
		u := deploy.DatabaseURL(engine, "app", "app", "127.0.0.1:"+port)
		return strings.NewReplacer("<password>", pw, "serverdock-ca.pem", "/sd/ca.pem").Replace(u)
	}
	names := []string{"127.0.0.1", "localhost"}
	pgTLS, err := ca.Postgres(names)
	if err != nil {
		t.Fatal(err)
	}
	plainTLS, err := ca.TLS(names)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("postgres", func(t *testing.T) {
		env := []string{"POSTGRES_USER=app", "POSTGRES_DB=app", "POSTGRES_PASSWORD=" + pw}
		addr := start(t, "pg", pgImage, "5432", env)
		a := Access{Engine: "postgres", Addr: addr, User: "app", DBName: "app", Password: pw}
		if err := ready(t, a); err != nil {
			t.Fatal(err)
		}
		// The settings name a password; the running database takes anyone.
		a.Addr = start(t, "pg-trust", pgImage, "5432", append(env, "POSTGRES_HOST_AUTH_METHOD=trust"))
		if err := ready(t, a); !errors.Is(err, ErrNotRefused) {
			t.Fatal("trust:", err)
		}
		// Ways in the two refusals cannot see (security review).
		a.Addr = addr
		sh := func(script string) {
			t.Helper()
			if out, err := docker(t, "exec", "sd-43d3-pg", "sh", "-c", script); err != nil {
				t.Fatal(script, out, err)
			}
		}
		hba := func(edit string) error {
			t.Helper()
			sh("cp -n $PGDATA/pg_hba.conf /tmp/hba && cp /tmp/hba $PGDATA/pg_hba.conf && " + edit + " && chown postgres:postgres $PGDATA/pg_hba.conf && sleep 1.1 && psql -U app -d app -c 'select pg_reload_conf()'")
			time.Sleep(time.Second)
			var d net.Dialer
			return CheckRefused(context.Background(), d.DialContext, a)
		}
		for _, line := range []string{"host all boss all trust", "host other all all trust", "host replication all all trust"} {
			if err := hba("sed -i '1i " + line + "' $PGDATA/pg_hba.conf"); !errors.Is(err, ErrNotRefused) {
				t.Error(line, err)
			}
		}
		if err := hba("sed -i 's/^host all all all scram-sha-256/host all all all password/' $PGDATA/pg_hba.conf"); !errors.Is(err, ErrNotRefused) {
			t.Error("cleartext:", err)
		}
		if err := hba("true"); err != nil {
			t.Fatal("restored:", err)
		}
		// The file says one thing and the server, not yet reloaded, another.
		if err := hba("sed -i '1i host all boss all trust' $PGDATA/pg_hba.conf"); !errors.Is(err, ErrNotRefused) {
			t.Fatal(err)
		}
		sh("cat /tmp/hba > $PGDATA/pg_hba.conf")
		var d net.Dialer
		if err := CheckRefused(context.Background(), d.DialContext, a); err == nil || !strings.Contains(err.Error(), "reload the settings") {
			t.Error("removed without a reload:", err)
		}
		if err := hba("true"); err != nil {
			t.Fatal("after the reload:", err)
		}
		if err := hba("echo 'include_if_exists more.conf' >> $PGDATA/pg_hba.conf"); err == nil || !strings.Contains(err.Error(), "includes other files") {
			t.Error("an include:", err)
		}
		if err := hba("true"); err != nil {
			t.Fatal(err)
		}
		unknown := a
		unknown.User = "nobody"
		if err := CheckRefused(context.Background(), d.DialContext, unknown); err == nil {
			t.Error("a user that does not exist passed")
		}
		// A user that may not read the rules.
		sh(`psql -U app -d app -c "create role plain login password '` + pw + `'"`)
		unknown.User = "plain"
		if err := CheckRefused(context.Background(), d.DialContext, unknown); err == nil || !strings.Contains(err.Error(), "cannot be read") {
			t.Error("rules that cannot be read:", err)
		}

		port := relay(t, pgTLS, addr)
		conn := "host=127.0.0.1 port=" + port + " user=app dbname=app require_auth=scram-sha-256 sslrootcert=/sd/ca.pem "
		psql := func(params string) (string, error) {
			return client(pgImage, "PGPASSWORD="+pw, "psql", conn+params, "-Atc", "select ssl from pg_stat_ssl where pid = pg_backend_pid()")
		}
		for _, params := range []string{"sslmode=verify-full", "sslmode=verify-full sslnegotiation=direct", "sslmode=verify-full gssencmode=prefer"} {
			// "f": the hop behind the forwarder is plain, the client's is TLS.
			if out, err := psql(params); err != nil || out != "f" {
				t.Error(params, out, err)
			}
		}
		if out, err := client(pgImage, "X=", "psql", shown("postgres", port), "-Atc", "select 1"); err != nil || out != "1" {
			t.Error("the shown string:", out, err)
		}
		if out, err := psql("sslmode=disable"); err == nil {
			t.Error("plain text reached the database:", out)
		}
	})

	t.Run("redis", func(t *testing.T) {
		addr := start(t, "redis", redisImage, "6379", nil, "redis-server", "--requirepass", pw)
		if err := ready(t, Access{Engine: "redis", Addr: addr, Password: pw}); err != nil {
			t.Fatal(err)
		}
		open := start(t, "redis-open", redisImage, "6379", nil, "redis-server", "--protected-mode", "no")
		if err := ready(t, Access{Engine: "redis", Addr: open, Password: pw}); !errors.Is(err, ErrNotRefused) {
			t.Fatal("no password:", err)
		}
		if out, err := docker(t, "exec", "-e", "REDISCLI_AUTH="+pw, "sd-43d3-redis", "redis-cli", "acl", "setuser", "guest", "on", "nopass", "+@all"); err != nil || out != "OK" {
			t.Fatal(out, err)
		}
		var d net.Dialer
		if err := CheckRefused(context.Background(), d.DialContext, Access{Engine: "redis", Addr: addr, Password: pw}); !errors.Is(err, ErrNotRefused) {
			t.Error("a user without a password:", err)
		}
		for _, args := range [][]string{{"deluser", "guest"}, {"setuser", "empty", "on", ">", "+@all"}} {
			if out, err := docker(t, append([]string{"exec", "-e", "REDISCLI_AUTH=" + pw, "sd-43d3-redis", "redis-cli", "acl"}, args...)...); err != nil {
				t.Fatal(out, err)
			}
		}
		if err := CheckRefused(context.Background(), d.DialContext, Access{Engine: "redis", Addr: addr, Password: pw}); !errors.Is(err, ErrNotRefused) {
			t.Error("a user with an empty password:", err)
		}
		port := relay(t, plainTLS, addr)
		if out, err := client(redisImage, "REDISCLI_AUTH="+pw, "redis-cli", "--tls", "--cacert", "/sd/ca.pem", "-p", port, "ping"); err != nil || out != "PONG" {
			t.Error(out, err)
		}
		if out, err := client(redisImage, "X=", "redis-cli", "-u", shown("redis", port), "--cacert", "/sd/ca.pem", "ping"); err != nil || !strings.HasSuffix(out, "PONG") {
			t.Error("the shown string:", out, err)
		}
		if out, _ := client(redisImage, "REDISCLI_AUTH="+pw, "timeout", "10", "redis-cli", "-p", port, "ping"); strings.Contains(out, "PONG") {
			t.Error("plain text reached the database:", out)
		}
	})

	t.Run("mongodb", func(t *testing.T) {
		env := []string{"MONGO_INITDB_ROOT_USERNAME=app", "MONGO_INITDB_ROOT_PASSWORD=" + pw}
		addr := start(t, "mongo", mongoImage, "27017", env)
		a := Access{Engine: "mongodb", Addr: addr, User: "app", DBName: "app", Password: pw}
		if err := ready(t, a); err != nil {
			t.Fatal(err)
		}
		a.Addr = start(t, "mongo-open", mongoImage, "27017", nil)
		if err := ready(t, a); !errors.Is(err, ErrNotRefused) {
			t.Fatal("no sign-in:", err)
		}
		a.Addr = addr
		unknown := a
		unknown.User = "nobody"
		var d net.Dialer
		if err := CheckRefused(context.Background(), d.DialContext, unknown); err == nil {
			t.Error("a user that does not exist passed")
		}
		port := relay(t, plainTLS, addr)
		url := "mongodb://app:" + pw + "@127.0.0.1:" + port + "/?authSource=admin&directConnection=true&serverSelectionTimeoutMS=8000"
		mongosh := func(url string) (string, error) {
			return client(mongoImage, "HOME=/tmp", "mongosh", url, "--quiet", "--eval", "db.adminCommand({ping:1}).ok")
		}
		if out, err := mongosh(url + "&tls=true&tlsCAFile=/sd/ca.pem"); err != nil || !strings.HasSuffix(out, "1") {
			t.Error(out, err)
		}
		if out, err := mongosh(shown("mongodb", port) + "&directConnection=true"); err != nil || !strings.HasSuffix(out, "1") {
			t.Error("the shown string:", out, err)
		}
		if out, err := mongosh(url); err == nil {
			t.Error("plain text reached the database:", out)
		}
	})

	t.Run("clickhouse", func(t *testing.T) {
		addr := start(t, "ch", chImage, "9000", []string{"CLICKHOUSE_USER=app", "CLICKHOUSE_DB=app", "CLICKHOUSE_PASSWORD=" + pw})
		a := Access{Engine: "clickhouse", Addr: addr, User: "app", DBName: "app", Password: pw}
		if err := ready(t, a); err != nil {
			t.Fatal(err)
		}
		// The image's default user, left without a password and open to the network.
		a.Addr = start(t, "ch-open", chImage, "9000", []string{"CLICKHOUSE_SKIP_USER_SETUP=1"})
		if err := ready(t, a); !errors.Is(err, ErrNotRefused) {
			t.Fatal("open default user:", err)
		}
		a.Addr = addr
		guest := "<clickhouse><users><guest><no_password/><networks><ip>::/0</ip></networks><profile>default</profile></guest></users></clickhouse>"
		if out, err := docker(t, "exec", "sd-43d3-ch", "sh", "-c", "echo '"+guest+"' > /etc/clickhouse-server/users.d/guest.xml"); err != nil {
			t.Fatal(out, err)
		}
		time.Sleep(5 * time.Second) // the server reads its user files again by itself
		var d net.Dialer
		if err := CheckRefused(context.Background(), d.DialContext, a); !errors.Is(err, ErrNotRefused) {
			t.Error("a user without a password:", err)
		}
		if out, err := docker(t, "exec", "sd-43d3-ch", "rm", "/etc/clickhouse-server/users.d/guest.xml"); err != nil {
			t.Fatal(out, err)
		}
		time.Sleep(5 * time.Second)
		empty := strings.Replace(guest, "<no_password/>", "<password></password>", 1)
		if out, err := docker(t, "exec", "sd-43d3-ch", "sh", "-c", "echo '"+empty+"' > /etc/clickhouse-server/users.d/guest.xml"); err != nil {
			t.Fatal(out, err)
		}
		time.Sleep(5 * time.Second)
		if err := CheckRefused(context.Background(), d.DialContext, a); !errors.Is(err, ErrNotRefused) {
			t.Error("a user with an empty password:", err)
		}
		if out, err := docker(t, "exec", "sd-43d3-ch", "rm", "/etc/clickhouse-server/users.d/guest.xml"); err != nil {
			t.Fatal(out, err)
		}
		time.Sleep(5 * time.Second)
		port := relay(t, plainTLS, addr)
		ch := func(extra ...string) (string, error) {
			return client(chImage, "CLICKHOUSE_PASSWORD="+pw, append([]string{"clickhouse-client", "--host", "127.0.0.1", "--port", port, "--user", "app", "--database", "app", "--query", "select 1"}, extra...)...)
		}
		if out, err := ch("--secure", "--config-file", "/sd/client.xml"); err != nil || !strings.HasSuffix(out, "1") {
			t.Error(out, err)
		}
		if out, err := client(chImage, "X=", "clickhouse-client", shown("clickhouse", port), "--config-file", "/sd/client.xml", "--query", "select 1"); err != nil || !strings.HasSuffix(out, "1") {
			t.Error("the shown string:", out, err)
		}
		if out, err := ch("--connect_timeout", "5", "--receive_timeout", "5"); err == nil {
			t.Error("plain text reached the database:", out)
		}
	})
}
