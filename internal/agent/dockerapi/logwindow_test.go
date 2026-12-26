package dockerapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

func TestLogsWindow(t *testing.T) {
	var body string
	var hang bool
	c, e := startEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/json") {
			io.WriteString(w, `{"Id":"`+id64+`","Config":{"Tty":true}}`)
			return
		}
		io.WriteString(w, body)
		if hang {
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	})
	read := func(win agent.LogWindow) (string, url.Values, error) {
		var out bytes.Buffer
		err := c.LogsWindow(context.Background(), id64, 30, win, &out)
		q, _ := url.ParseQuery(e.last().Query)
		return out.String(), q, err
	}

	// Without until, Docker's own tail and since do.
	body = "x\n"
	got, q, err := read(agent.LogWindow{Since: 100, Timestamps: true})
	if err != nil || got != "x\n" || q.Get("tail") != "30" || q.Get("since") != "100" || q.Get("timestamps") != "1" || q.Has("until") || q.Get("follow") != "0" {
		t.Fatalf("%q %v %v", got, q, err)
	}

	// With until no tail is sent, since is 15 minutes before it, and the last 1,000 lines are kept.
	var b strings.Builder
	for i := range agent.LogWindowLines + 5 {
		b.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	body = b.String() + "unfinished"
	got, q, err = read(agent.LogWindow{Until: 5000})
	if err != nil || q.Has("tail") || q.Get("since") != "4100" || q.Get("until") != "5000" || q.Has("timestamps") {
		t.Fatalf("%v %v", q, err)
	}
	if lines := strings.Split(strings.TrimSuffix(got, "\n"), "\n"); len(lines) != agent.LogWindowLines || lines[0] != "line 6" || lines[len(lines)-1] != "unfinished" {
		t.Fatalf("%d lines, %q to %q", len(lines), lines[0], lines[len(lines)-1])
	}

	// At most 1 MiB; a very long line is cut, but stays longer than a reader accepts.
	body = strings.Repeat(strings.Repeat("y", 200<<10)+"\n", 30)
	got, _, err = read(agent.LogWindow{Since: 7, Until: 5000})
	if err != nil || len(got) > agent.LogWindowBytes || len(got) < 900<<10 {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	if first, _, _ := strings.Cut(got, "\n"); len(first) != maxWindowLine {
		t.Fatalf("a line of %d bytes", len(first))
	}

	// Until not reached in time: nothing, not the lines that were read.
	old := logWindowWait
	logWindowWait = 300 * time.Millisecond
	defer func() { logWindowWait = old }()
	body, hang = "early\n", true
	got, _, err = read(agent.LogWindow{Until: 5000})
	if !errors.Is(err, agent.ErrLogWindowFull) || got != "" {
		t.Fatalf("%q %v", got, err)
	}
}
