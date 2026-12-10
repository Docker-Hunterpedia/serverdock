package dockerapi

import (
	"archive/tar"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Exec and archive upload (plan 0008): the database dump and restore run as argv
// inside the database's own container, never through a shell, and the restore's file
// is copied in with the archive API. Env values passed to an exec can be secrets
// (MYSQL_PWD, REDISCLI_AUTH): they are never put in an error.

// ExecSpec is an exec create body: argv, extra environment, stdout and stderr only.
type ExecSpec struct {
	Cmd []string
	Env []string // NAME=value; may hold secrets
}

// ExecCreate creates an exec instance in a running container and returns its id.
func (c *Client) ExecCreate(ctx context.Context, container string, spec ExecSpec) (string, error) {
	if !isHex64(container) {
		return "", errors.New("dockerapi: exec create: a full container id is required")
	}
	if len(spec.Cmd) == 0 || len(spec.Cmd) > 64 {
		return "", errors.New("dockerapi: exec create: 1 to 64 arguments")
	}
	body, err := json.Marshal(struct {
		AttachStdin  bool     `json:"AttachStdin"`
		AttachStdout bool     `json:"AttachStdout"`
		AttachStderr bool     `json:"AttachStderr"`
		Tty          bool     `json:"Tty"`
		Cmd          []string `json:"Cmd"`
		Env          []string `json:"Env,omitempty"`
	}{false, true, true, false, spec.Cmd, spec.Env})
	if err != nil {
		return "", err
	}
	st, resp, err := c.call(ctx, c.short, http.MethodPost, "/containers/"+container+"/exec", body)
	if err != nil {
		return "", err
	}
	if err := statusErr("exec create", st, resp, http.StatusCreated); err != nil {
		return "", err
	}
	var out struct{ ID string }
	if err := json.Unmarshal(resp, &out); err != nil || !isHex64(out.ID) {
		return "", errors.New("dockerapi: exec create: no exec id in the reply")
	}
	return out.ID, nil
}

// ExecStream starts an exec and returns its stdout as a stream. stderr is kept, up
// to 4 KiB, for the caller's error text (Stderr after the stream ended). The stream
// ends when the process does; ExecExitCode then tells how it ended.
func (c *Client) ExecStream(ctx context.Context, id string) (*ExecOutput, error) {
	if !isHex64(id) {
		return nil, errors.New("dockerapi: exec start: a full exec id is required")
	}
	resp, err := c.stream(ctx, http.MethodPost, "/exec/"+id+"/start", []byte(`{"Detach":false,"Tty":false}`))
	if err != nil {
		return nil, err
	}
	return &ExecOutput{body: resp.Body}, nil
}

// ExecOutput demultiplexes an exec's output: Read returns stdout, stderr is kept.
type ExecOutput struct {
	body   io.ReadCloser
	left   int // bytes of the current stdout frame still to read
	stderr []byte
	err    error
}

// Read implements io.Reader (stdout only).
func (o *ExecOutput) Read(p []byte) (int, error) {
	for o.left == 0 {
		if o.err != nil {
			return 0, o.err
		}
		var hdr [8]byte
		if _, err := io.ReadFull(o.body, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				o.err = io.EOF
			} else {
				o.err = fmt.Errorf("dockerapi: exec output: %w", err)
			}
			return 0, o.err
		}
		n := int(binary.BigEndian.Uint32(hdr[4:]))
		if n > maxFrame {
			o.err = errors.New("dockerapi: exec output: frame too large")
			return 0, o.err
		}
		switch hdr[0] {
		case 1:
			o.left = n
		case 2:
			buf := make([]byte, n)
			if _, err := io.ReadFull(o.body, buf); err != nil {
				o.err = fmt.Errorf("dockerapi: exec output: %w", err)
				return 0, o.err
			}
			if room := 4096 - len(o.stderr); room > 0 {
				o.stderr = append(o.stderr, buf[:min(room, len(buf))]...)
			}
		default:
			o.err = errors.New("dockerapi: exec output: bad stream type")
			return 0, o.err
		}
	}
	k, err := o.body.Read(p[:min(len(p), o.left)])
	o.left -= k
	if err != nil && !errors.Is(err, io.EOF) {
		o.err = fmt.Errorf("dockerapi: exec output: %w", err)
		return k, o.err
	}
	if errors.Is(err, io.EOF) && o.left > 0 {
		o.err = io.ErrUnexpectedEOF
		return k, o.err
	}
	return k, nil
}

// Stderr is what the process wrote to stderr (at most 4 KiB), raw.
func (o *ExecOutput) Stderr() string { return string(o.stderr) }

// Close ends the stream.
func (o *ExecOutput) Close() error { return o.body.Close() }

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

// ExecRun runs argv to completion, discarding stdout, and returns the exit code and
// the start of stderr.
func (c *Client) ExecRun(ctx context.Context, container string, spec ExecSpec) (int, string, error) {
	id, err := c.ExecCreate(ctx, container, spec)
	if err != nil {
		return 0, "", err
	}
	out, err := c.ExecStream(ctx, id)
	if err != nil {
		return 0, "", err
	}
	_, cerr := io.Copy(io.Discard, out)
	out.Close()
	if cerr != nil {
		return 0, out.Stderr(), cerr
	}
	code, err := c.ExecExitCode(ctx, id)
	return code, out.Stderr(), err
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
	st, body, err := c.upload(ctx, http.MethodPut, "/containers/"+container+"/archive?path="+url.QueryEscape(dir), "application/x-tar", pr)
	pr.CloseWithError(errors.New("done"))
	if err != nil {
		return fmt.Errorf("dockerapi: put file: %w", err)
	}
	return statusErr("put file", st, body, http.StatusOK)
}

// upload is call with a streamed request body: bounded by ctx only (the body can be
// large), with the reply capped at 4 KiB.
func (c *Client) upload(ctx context.Context, method, path, contentType string, body io.Reader) (int, []byte, error) {
	prefix, err := c.negotiate(ctx)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+prefix+path, body)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := c.hc.Do(req)
	if err != nil {
		if ctx.Err() == nil {
			c.forget()
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode, b, nil
}
