//go:build integration

package databases

// MySQL from outside against the real images, through the real forwarder, which passes
// its TLS through (plan 0043, D): the checks, and the client with the authority of the
// database. Clients are containers on the bridge network, which reach the forwarder at
// the network's gateway.

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/forward/ports"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/portca"
)

func TestIntegrationMySQL(t *testing.T) {
	const pw, rootPW = "long-enough-password-for-tests", "another-long-password-for-root"
	subnet, err := docker(t, "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Subnet}}")
	if err != nil {
		t.Fatal(subnet, err)
	}
	gateway, err := docker(t, "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}")
	if err != nil {
		t.Fatal(gateway, err)
	}
	for tag, image := range map[string]string{"84": "mysql:8.4.6", "97": "mysql:9.7.4"} {
		t.Run(tag, func(t *testing.T) {
			env := []string{"MYSQL_USER=app", "MYSQL_DATABASE=app", "MYSQL_PASSWORD=" + pw, "MYSQL_ROOT_PASSWORD=" + rootPW}
			name := "sd-43d3-my" + tag
			addr := start(t, "my"+tag, image, "3306", env)
			var authority string
			for end := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
				if authority, err = docker(t, "exec", name, "cat", "/var/lib/mysql/ca.pem"); err == nil {
					break
				} else if time.Now().After(end) {
					t.Fatal(authority, err)
				}
			}
			a := Access{Engine: "mysql", Addr: addr, User: "app", DBName: "app", Password: pw, RootPassword: rootPW, Authority: authority}
			if err := ready(t, a); err != nil {
				t.Fatal(err)
			}
			var d net.Dialer
			check := func() error { return CheckRefused(context.Background(), d.DialContext, a) }
			sql := func(statement string) {
				t.Helper()
				if out, err := docker(t, "exec", "-e", "MYSQL_PWD="+rootPW, name, "mysql", "-uroot", "-e", statement); err != nil {
					t.Fatal(statement, out, err)
				}
			}
			for what, c := range map[string][2]string{
				"an account without a password": {"CREATE USER 'guest'@'%'", "DROP USER 'guest'@'%'"},
				"an anonymous account":          {"CREATE USER ''@'%'", "DROP USER ''@'%'"},
			} {
				sql(c[0])
				if err := check(); !errors.Is(err, ErrNotRefused) {
					t.Error(what, err)
				}
				sql(c[1])
			}
			sql("CREATE USER 'nul'@'%'; UPDATE mysql.user SET authentication_string = NULL WHERE user = 'nul'; FLUSH PRIVILEGES")
			if err := check(); !errors.Is(err, ErrNotRefused) {
				t.Error("an account with nothing stored:", err)
			}
			sql("DROP USER 'nul'@'%'")
			// An account moved to the other method that takes a password.
			sql("ALTER USER 'app'@'%' IDENTIFIED WITH sha256_password BY '" + pw + "'")
			if err := check(); err != nil {
				t.Error("the app user with sha256_password:", err)
			}
			sql("ALTER USER 'app'@'%' IDENTIFIED WITH caching_sha2_password BY '" + pw + "'")
			// Nobody can use it, so it is no way in.
			sql("CREATE USER 'locked'@'%' ACCOUNT LOCK")
			if err := check(); err != nil {
				t.Error("a locked account:", err)
			}
			// Nobody can reach it, so it is no way in.
			sql("CREATE USER 'local'@'localhost'")
			if err := check(); err != nil {
				t.Error("after the accounts were removed:", err)
			}
			for what, change := range map[string]func(*Access){
				"another password stored": func(a *Access) { a.Password = rootPW },
				"root cannot sign in":     func(a *Access) { a.RootPassword = pw },
			} {
				other := a
				change(&other)
				if err := CheckRefused(context.Background(), d.DialContext, other); err == nil || errors.Is(err, ErrNotRefused) {
					t.Error(what, err)
				}
			}

			// What MySQL answers to some sign-ins differs from start to start.
			for i := range 8 {
				if out, err := docker(t, "restart", name); err != nil {
					t.Fatal(out, err)
				}
				ip, err := docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
				if err != nil || ip == "" {
					t.Fatal(ip, err)
				}
				addr = net.JoinHostPort(ip, "3306")
				a.Addr = addr
				if err := ready(t, a); err != nil {
					t.Fatal("after restart", i+1, err)
				}
			}

			dir := t.TempDir()
			if err := os.Chmod(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if out, err := docker(t, "cp", name+":/var/lib/mysql/ca.pem", filepath.Join(dir, "ca.pem")); err != nil {
				t.Fatal(out, err)
			}
			l, err := net.Listen("tcp", "0.0.0.0:0")
			if err != nil {
				t.Fatal(err)
			}
			port := l.Addr().(*net.TCPAddr).Port
			l.Close()
			s := ports.New(ports.Options{})
			defer s.Close()
			status, err := s.Apply([]agentops.PortForward{{Proto: "tcp", Port: port, Target: addr, Allow: []string{subnet, hostIsSeenAs(t, gateway)}, Mode: agentops.PortModeMySQL,
				Names: []string{gateway}, Verify: func(context.Context) error { return nil }}}, nil, []netip.Prefix{netip.MustParsePrefix(subnet)}, false)
			if err != nil || status[0].State != agentops.PortOpen {
				t.Fatal(status, err)
			}
			client := func(args ...string) (string, error) {
				t.Helper()
				return docker(t, append([]string{"run", "--rm", "--name", "sd-43d3-client", "-v", dir + ":/sd:ro", "-e", "MYSQL_PWD=" + pw, "--entrypoint", "mysql", image,
					"--protocol=TCP", "-h", gateway, "-P", strconv.Itoa(port), "-u", "app", "--connect-timeout=10", "-N", "-B",
					"-e", "SHOW STATUS LIKE 'Ssl_version'"}, args...)...)
			}
			if out, err := client("--ssl-mode=VERIFY_CA", "--ssl-ca=/sd/ca.pem"); err != nil {
				t.Error("with the database's authority:", out, err)
			}
			if out, err := client("--ssl-mode=DISABLED", "--get-server-public-key"); err == nil {
				t.Error("plain text reached the database:", out)
			}
			// Any other authority, this one the forwarder's own kind.
			other, err := portca.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "other.pem"), other.CertPEM(), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := client("--ssl-mode=VERIFY_CA", "--ssl-ca=/sd/other.pem"); err == nil {
				t.Error("a wrong authority was accepted:", out)
			}

			through := net.JoinHostPort(gateway, strconv.Itoa(port))
			startOfMySQL(t, through, pw)
			// A signed-in connection is idle for longer than the limit of its start.
			for _, v := range []string{"TLSv1.2", "TLSv1.3"} {
				out, err := docker(t, "run", "--rm", "--name", "sd-43d3-client", "-e", "MYSQL_PWD="+pw, "--entrypoint", "sh", image, "-c",
					`(echo "SELECT 'first';"; sleep 14; echo "SHOW STATUS LIKE 'Ssl_version';") | mysql --protocol=TCP -h `+gateway+
						` -P `+strconv.Itoa(port)+` -u app --connect-timeout=10 -N -B -n --skip-reconnect --ssl-mode=REQUIRED --tls-version=`+v)
				if err != nil || !strings.Contains(out, "Ssl_version\t"+v) {
					t.Error("an idle signed-in connection,", v, out, err)
				}
			}

			// 100 connections given up before and inside the handshake, from the address the
			// forwarder has, must not get it blocked.
			for i := range 200 {
				c, err := net.Dial("tcp", addr)
				if err != nil {
					t.Fatal(err)
				}
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				greeting, _, err := myPacket(c)
				if err != nil || greeting[0] != 10 {
					t.Fatalf("after %d broken handshakes: %q %v", i, greeting, err)
				}
				if i%2 == 0 {
					_, _ = c.Write([]byte{5, 0, 0, 1, 'h', 'e', 'l', 'l', 'o'})
					_, _, _ = myPacket(c)
				}
				c.Close()
			}
			if err := check(); err != nil {
				t.Error("after broken handshakes:", err)
			}
		})
	}
}
