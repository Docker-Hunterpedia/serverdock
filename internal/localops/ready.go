package localops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// readyTimeout bounds one question. The deploy's health gate asks again.
const readyTimeout = 15 * time.Second

// ready asks once whether a database answers on its container's own network address: during
// a first start the images run a temporary server that answers only locally. No question
// carries a password, and what a program prints is never passed on.
func (d *handlers) ready(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a agentops.DBReadyArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	info, err := d.Docker.ContainerInspect(ctx, a.Container)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return nil, &agent.OpError{Code: agent.CodeNotFound, Msg: "not found"}
	}
	if err != nil {
		return nil, &agent.OpError{Code: agent.CodeDocker, Msg: "the container could not be inspected"}
	}
	if info.ID != a.Container || info.LabelsDropped || info.Labels[agentops.LabelManaged] != "1" ||
		info.Labels[agentops.LabelInstance] != d.Instance || info.Labels[agentops.LabelService] != strconv.FormatInt(a.Service, 10) {
		return nil, &agent.OpError{Code: agent.CodeRefusedUnowned, Msg: "the container is not this service's ServerDock container"}
	}
	if !info.State.Running {
		return agentops.DBReadyResult{Detail: "the database is not running"}, nil
	}
	ip, err := netip.ParseAddr(info.Networks[agentops.NetworkName(d.Instance)].IPAddress)
	if err != nil {
		return agentops.DBReadyResult{Detail: "the database has no address yet"}, nil
	}
	switch ready, refused := d.answers(ctx, a.Engine, a.Container, ip.String()); {
	case ready:
		return agentops.DBReadyResult{Ready: true}, nil
	case refused:
		return agentops.DBReadyResult{Refused: true, Detail: "the database does not accept the password of its variables. If the password was changed, " +
			"change it in the database too; if the first start was cut short, the user was never made: delete the database and create it again"}, nil
	}
	return agentops.DBReadyResult{Detail: "the database does not answer on the network yet"}, nil
}

// mongoSignIn signs in with the container's own variables: a MongoDB whose first start was
// cut short answers a ping and has no user.
const mongoSignIn = `const c = connect("mongodb://%s/admin"); c.auth(process.env.MONGO_INITDB_ROOT_USERNAME, process.env.MONGO_INITDB_ROOT_PASSWORD); print(c.runCommand({ping:1}).ok)`

func (d *handlers) answers(ctx context.Context, engine, id, ip string) (ready, refused bool) {
	if engine == "mongodb" {
		// mongosh is a heavy process: it starts only once the port is open.
		conn, err := d.Dial(ctx, "tcp", net.JoinHostPort(ip, "27017"))
		if err != nil {
			return false, false
		}
		conn.Close()
		code, out := d.exec(ctx, id, "mongosh", "--quiet", "--nodb", "--eval", fmt.Sprintf(mongoSignIn, net.JoinHostPort(ip, "27017")))
		return code == 0 && strings.TrimSpace(out) == "1", code > 0 && strings.Contains(out, "Authentication failed")
	}
	return d.up(ctx, engine, id, ip), false
}

// up is the question of the engines that need no sign-in to be judged, and of ClickHouse.
func (d *handlers) up(ctx context.Context, engine, id, ip string) bool {
	switch engine {
	case "postgres":
		code, _ := d.exec(ctx, id, "pg_isready", "-h", ip, "-t", "3")
		return code == 0
	case "mysql":
		// It exits 0 for a server that refuses the sign-in, too: that server answers.
		code, _ := d.exec(ctx, id, "mysqladmin", "ping", "-h", ip, "--connect-timeout=3")
		return code == 0
	case "redis":
		code, out := d.exec(ctx, id, "redis-cli", "-h", ip, "ping")
		return code >= 0 && (strings.TrimSpace(out) == "PONG" || strings.Contains(out, "NOAUTH"))
	case "clickhouse":
		if !d.ping(ctx, "http://"+net.JoinHostPort(ip, "8123")+"/ping") {
			return false
		}
		// The image is not asked to make the database (it would put the password on a
		// command line), so it is made here. The client signs in with the container's own
		// variables.
		code, _ := d.exec(ctx, id, "clickhouse-client", "-q", "CREATE DATABASE IF NOT EXISTS app")
		return code == 0
	}
	return false
}

// exec runs argv in the container. The code is -1 when it could not be run; stdout and stderr
// are cut at 512 bytes each and read only for the answer.
func (d *handlers) exec(ctx context.Context, id string, argv ...string) (int, string) {
	exec, err := d.Docker.ExecCreate(ctx, id, argv, nil)
	if err != nil {
		return -1, ""
	}
	out, errOut := &head{}, &head{}
	code, err := d.Docker.ExecStart(ctx, exec, out, errOut)
	if err != nil {
		return -1, ""
	}
	return code, out.String() + errOut.String()
}

// head keeps the first 512 bytes.
type head struct{ bytes.Buffer }

func (h *head) Write(p []byte) (int, error) {
	if room := 512 - h.Len(); room > 0 {
		h.Buffer.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (d *handlers) ping(ctx context.Context, url string) bool {
	// No proxy, no redirect and no kept connection: one question to the container itself.
	c := &http.Client{
		Transport:     &http.Transport{DialContext: d.Dial, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false
	}
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	return res.StatusCode == http.StatusOK
}
