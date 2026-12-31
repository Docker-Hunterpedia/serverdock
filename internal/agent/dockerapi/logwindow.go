package dockerapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"strconv"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// Reading about a past time (plan 0047). Docker counts `tail` back from now, not from
// `until` (measured on 29.10.1), so both together can give nothing: with Until no tail is
// sent, the output is read from Since, and the last lines are kept here.

var (
	_ agent.WindowLogSource = (*Client)(nil)
	_ agent.WindowLogSource = (*OwnedLogs)(nil)
)

// logWindowWait is a variable so that a test can shorten it.
var logWindowWait = agent.LogWindowWait

// maxWindowLine is above what a reader drops as too long (64 KiB), so that a cut line is
// still counted as one.
const maxWindowLine = 65 << 10

// LogsWindow reads the log about a past time, never following (agent.WindowLogSource).
func (c *Client) LogsWindow(ctx context.Context, id string, tail int, win agent.LogWindow, w io.Writer) error {
	return c.logsWindow(ctx, id, tail, win, "", w)
}

// LogsWindow is Client.LogsWindow for this agent's own containers only.
func (o *OwnedLogs) LogsWindow(ctx context.Context, id string, tail int, win agent.LogWindow, w io.Writer) error {
	if o.instance == "" {
		return agent.ErrRefusedUnowned
	}
	return o.c.logsWindow(ctx, id, tail, win, o.instance, w)
}

func (c *Client) logsWindow(ctx context.Context, id string, tail int, win agent.LogWindow, owner string, w io.Writer) error {
	if tail < agent.MinTail || tail > agent.MaxTail {
		return errors.New("dockerapi: tail out of range")
	}
	q := url.Values{"follow": {"0"}, "stdout": {"1"}, "stderr": {"1"}}
	if win.Timestamps {
		q.Set("timestamps", "1")
	}
	since := win.Since
	if win.Until == 0 {
		q.Set("tail", strconv.Itoa(tail))
		if since > 0 {
			q.Set("since", strconv.FormatInt(since, 10))
		}
		return c.readLogs(ctx, id, owner, q, w)
	}
	if since == 0 {
		since = max(win.Until-int64(agent.LogWindowSpan/time.Second), 1)
	}
	q.Set("since", strconv.FormatInt(since, 10))
	q.Set("until", strconv.FormatInt(win.Until, 10))
	wctx, cancel := context.WithTimeout(ctx, logWindowWait)
	defer cancel()
	var last lastLines
	err := c.readLogs(wctx, id, owner, q, &last)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// The last lines before Until were not reached, and others must not pass for them.
	if errors.Is(wctx.Err(), context.DeadlineExceeded) {
		return agent.ErrLogWindowFull
	}
	if err != nil {
		return err
	}
	return last.flush(w)
}

// lastLines keeps the last agent.LogWindowLines lines written to it, at most
// agent.LogWindowBytes of them.
type lastLines struct {
	lines [][]byte
	size  int
	part  []byte
	open  bool // the app had not finished its last line, which is left out
}

func (l *lastLines) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		end := i + 1
		if i < 0 {
			end = len(p)
		}
		if room := maxWindowLine - len(l.part); room > 0 {
			l.part = append(l.part, p[:min(room, end)]...)
		}
		p = p[end:]
		if i >= 0 {
			l.add()
		}
	}
	return n, nil
}

func (l *lastLines) add() {
	line := l.part
	l.part = nil
	if len(line) == 0 {
		return
	}
	if line[len(line)-1] != '\n' {
		line = append(line, '\n') // a cut or unfinished line stays a line
	}
	l.lines = append(l.lines, line)
	l.size += len(line)
	for len(l.lines) > agent.LogWindowLines || l.size > agent.LogWindowBytes {
		l.size -= len(l.lines[0])
		l.lines[0] = nil
		l.lines = l.lines[1:]
	}
}

func (l *lastLines) flush(w io.Writer) error {
	l.add()
	for _, line := range l.lines {
		if _, err := w.Write(line); err != nil {
			return err
		}
	}
	if l.open {
		_, err := io.WriteString(w, agent.LogWindowOpenLine+"\n")
		return err
	}
	return nil
}
