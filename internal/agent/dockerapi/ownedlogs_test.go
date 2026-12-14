package dockerapi

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

const (
	ownInstance = "0123456789abcdef0123456789abcdef"
	fullID      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// TestRemoteLogsRefuseUnownedContainer: a remote agent reads logs only from a
// container that carries its own instance label (plan 0031 D2, D3), and no logs
// request is sent for any other.
func TestRemoteLogsRefuseUnownedContainer(t *testing.T) {
	cases := map[string]string{
		"no labels":      `{"Id":"` + fullID + `","Config":{"Tty":false}}`,
		"empty labels":   `{"Id":"` + fullID + `","Config":{"Tty":false,"Labels":{}}}`,
		"other instance": `{"Id":"` + fullID + `","Config":{"Tty":false,"Labels":{"serverdock.instance":"ffffffffffffffffffffffffffffffff"}}}`,
		"similar key":    `{"Id":"` + fullID + `","Config":{"Tty":false,"Labels":{"serverdock.instance ":"` + ownInstance + `"}}}`,
		"upper value":    `{"Id":"` + fullID + `","Config":{"Tty":false,"Labels":{"serverdock.instance":"` + strings.ToUpper(ownInstance) + `"}}}`,
	}
	for name, inspect := range cases {
		t.Run(name, func(t *testing.T) {
			fd := &fakeDocker{inspectJSON: inspect, logsBody: frame(1, "secret\n")}
			o := NewOwnedLogs(New(startFakeDocker(t, fd)), ownInstance)
			var out bytes.Buffer
			err := o.LogsFollow(context.Background(), "web-1", 5, false, &out)
			if !errors.Is(err, agent.ErrRefusedUnowned) {
				t.Fatalf("err = %v, want refused_unowned", err)
			}
			if out.Len() != 0 {
				t.Fatalf("output leaked: %q", out.String())
			}
			select {
			case p := <-fd.logsPath:
				t.Fatalf("a logs request was sent for an unowned container: %s", p)
			default:
			}
			if err := o.Logs(context.Background(), "web-1", 5, &out); !errors.Is(err, agent.ErrRefusedUnowned) {
				t.Fatalf("follow: %v", err)
			}
		})
	}
	// An owned container is read; an empty own instance fails closed.
	own := `{"Id":"` + fullID + `","Config":{"Tty":false,"Labels":{"serverdock.instance":"` + ownInstance + `"}}}`
	fd := &fakeDocker{inspectJSON: own, logsBody: frame(1, "ok\n")}
	c := New(startFakeDocker(t, fd))
	var out bytes.Buffer
	if err := NewOwnedLogs(c, ownInstance).LogsFollow(context.Background(), "web-1", 5, false, &out); err != nil || out.String() != "ok\n" {
		t.Fatalf("owned: %q %v", out.String(), err)
	}
	if err := NewOwnedLogs(c, "").LogsFollow(context.Background(), "web-1", 5, false, &out); !errors.Is(err, agent.ErrRefusedUnowned) {
		t.Fatalf("empty instance: %v", err)
	}
}

// TestLogsUseInspectedID: the logs request names the inspect's 64-hex id, never the
// name or prefix the caller sent, so a name re-pointed between the two calls cannot
// read another container (R0031-3).
func TestLogsUseInspectedID(t *testing.T) {
	own := `{"Id":"` + fullID + `","Config":{"Tty":false,"Labels":{"serverdock.instance":"` + ownInstance + `"}}}`
	fd := &fakeDocker{inspectJSON: own, logsBody: frame(1, "x\n")}
	c := New(startFakeDocker(t, fd))
	var out bytes.Buffer
	if err := NewOwnedLogs(c, ownInstance).LogsFollow(context.Background(), "web-1", 5, false, &out); err != nil {
		t.Fatal(err)
	}
	if p := <-fd.logsPath; !strings.HasPrefix(p, "/containers/"+fullID+"/logs?") {
		t.Fatalf("logs request %q does not use the inspected id", p)
	}
	// An owned inspect with no usable id is refused rather than falling back to the name.
	fd2 := &fakeDocker{inspectJSON: `{"Id":"web-1","Config":{"Tty":false,"Labels":{"serverdock.instance":"` + ownInstance + `"}}}`, logsBody: frame(1, "x\n")}
	if err := NewOwnedLogs(New(startFakeDocker(t, fd2)), ownInstance).LogsFollow(context.Background(), "web-1", 5, false, &out); err == nil {
		t.Fatal("an inspect without a 64-hex id was accepted")
	}
	select {
	case p := <-fd2.logsPath:
		t.Fatalf("logs request sent: %s", p)
	default:
	}
}
