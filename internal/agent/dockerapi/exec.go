package dockerapi

import (
	"archive/tar"
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Exec and archive upload (plan 0008): the database dump and restore run as argv
// inside the database's own container, never through a shell; a SQL restore's dump is
// streamed into its stdin, and Redis's file is copied in with the archive API. Env values passed to an exec can be secrets
// (MYSQL_PWD, REDISCLI_AUTH): they are never put in an error.

// The exec is created by ExecCreate (builder.go, plan 0007): it checks the argv and
// the environment names and keeps env values out of its errors. One path runs it:
// ExecStart (builder.go) copies its output to writers, ExecStdin also feeds its stdin,
// and both read the exit code with ExecExitCode.

// ExecExitCode waits (up to 30 s, polling every 200 ms) for the exec to stop and
// returns its exit code. It is called after the output stream ended, so the wait
// is normally one call.
func (c *Client) ExecExitCode(ctx context.Context, id string) (int, error) {
	if !isHex64(id) {
		return 0, errors.New("dockerapi: exec inspect: a full exec id is required")
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		st, body, err := c.call(ctx, c.short, http.MethodGet, "/exec/"+id+"/json", nil)
		if err != nil {
			return 0, err
		}
		if err := statusErr("exec inspect", st, body, http.StatusOK); err != nil {
			return 0, err
		}
		var v struct {
			Running  bool
			ExitCode int
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return 0, fmt.Errorf("dockerapi: exec inspect: %w", err)
		}
		if !v.Running {
			return v.ExitCode, nil
		}
		if time.Now().After(deadline) {
			return 0, errors.New("dockerapi: exec inspect: the process did not stop")
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// ExecStdin starts an exec made by ExecCreateStdin, copies stdin into the process and
// its stdout and stderr out (demultiplexed) until it ends. It dials the socket itself
// (the attach is a hijacked connection whose write side it must half-close): when
// stdin ends cleanly (io.EOF) the process sees end of input; when stdin fails, the
// connection is closed at once, so the process sees its input cut short (a restore
// tool then fails instead of taking a partial stream as complete), and that error is
// returned. The exit code comes from ExecExitCode afterwards.
func (c *Client) ExecStdin(ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer) error {
	if !isHex64(id) {
		return errors.New("dockerapi: exec start: a full exec id is required")
	}
	conn, br, err := c.hijackExec(ctx, id, false)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	src := &srcReader{r: stdin}
	in := make(chan struct{})
	go func() {
		defer close(in)
		if _, err := io.Copy(conn, src); err != nil {
			conn.Close() // cut the input short: never a clean end of input
			return
		}
		if cw, ok := conn.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	derr := DemuxSplit(stdout, stderr, br)
	conn.Close() // the process ended: stop feeding it
	<-in
	switch {
	case src.err != nil:
		return src.err // the input failed (the process saw it cut short)
	case ctx.Err() != nil:
		return ctx.Err()
	case derr != nil:
		return fmt.Errorf("dockerapi: exec stream: %w", derr)
	}
	return nil // a process that stopped reading early tells it by its exit code
}

// hijackExec starts an exec and takes over the connection: what is written to conn is the
// process's input, br reads its output. ctx bounds the start only; the caller closes conn.
func (c *Client) hijackExec(ctx context.Context, id string, tty bool) (conn net.Conn, br *bufio.Reader, err error) {
	if c.socket == "" {
		return nil, nil, errors.New("dockerapi: an exec with input needs a socket client")
	}
	prefix, err := c.negotiate(ctx)
	if err != nil {
		return nil, nil, err
	}
	d := net.Dialer{Timeout: dialTimeout}
	conn, err = d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, nil, fmt.Errorf("dockerapi: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer func() {
		stop()
		if err != nil {
			conn.Close()
		}
	}()
	body := `{"Detach":false,"Tty":` + strconv.FormatBool(tty) + `}`
	req := "POST " + prefix + "/exec/" + id + "/start HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\n\r\n" + body
	_ = conn.SetDeadline(time.Now().Add(c.short))
	if _, err = io.WriteString(conn, req); err != nil {
		return nil, nil, fmt.Errorf("dockerapi: exec start: %w", err)
	}
	br = bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("dockerapi: exec start: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return nil, nil, newAPIError("exec start", resp.StatusCode, b)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, br, nil
}

// srcReader remembers an error of the input itself (not of the connection).
type srcReader struct {
	r   io.Reader
	err error
}

func (s *srcReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

// ArchiveFile is one file to copy into a container.
type ArchiveFile struct {
	Name     string // a base name, no "/"
	Size     int64
	Mode     int64
	UID, GID int
}

// PutFile copies one file of exactly f.Size bytes from r into dir inside the
// container (running or stopped), through the archive API. The tar stream is built
// on the fly: nothing is spooled to disk.
func (c *Client) PutFile(ctx context.Context, container, dir string, f ArchiveFile, r io.Reader) error {
	if !isHex64(container) {
		return errors.New("dockerapi: put file: a full container id is required")
	}
	if f.Name == "" || strings.ContainsAny(f.Name, "/\\\x00") || f.Name == "." || f.Name == ".." || !strings.HasPrefix(dir, "/") || strings.Contains(dir, "..") {
		return errors.New("dockerapi: put file: bad name or directory")
	}
	pr, pw := io.Pipe()
	go func() {
		tw := tar.NewWriter(pw)
		err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: f.Name, Size: f.Size, Mode: f.Mode, Uid: f.UID, Gid: f.GID, ModTime: time.Now()})
		if err == nil {
			var n int64
			n, err = io.Copy(tw, io.LimitReader(r, f.Size+1))
			if err == nil && n != f.Size {
				err = fmt.Errorf("dockerapi: put file: %d bytes, expected %d", n, f.Size)
			}
		}
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
	}()
	resp, err := c.upload(ctx, http.MethodPut, "/containers/"+container+"/archive?path="+url.QueryEscape(dir), "application/x-tar", pr)
	pr.CloseWithError(errors.New("done"))
	if err != nil {
		return fmt.Errorf("dockerapi: put file: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10)) // the reply is capped at 4 KiB
	return statusErr("put file", resp.StatusCode, body, http.StatusOK)
}
