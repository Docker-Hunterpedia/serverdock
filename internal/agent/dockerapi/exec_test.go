package dockerapi

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func execFrame(kind byte, p string) []byte {
	h := make([]byte, 8)
	h[0] = kind
	binary.BigEndian.PutUint32(h[4:], uint32(len(p)))
	return append(h, p...)
}

// stdinServer is a daemon that answers an attach with stdin: it reads stdin to its
// end and reports whether the client ended it cleanly (a half-close) or cut it.
func stdinServer(t *testing.T) (*Client, chan string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 4)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("API-Version", "1.45")
			io.WriteString(w, "OK")
			return
		}
		if r.Header.Get("Upgrade") != "tcp" {
			w.WriteHeader(400)
			return
		}
		io.Copy(io.Discard, r.Body)
		conn, brw, _ := w.(http.Hijacker).Hijack()
		defer conn.Close()
		brw.WriteString("HTTP/1.1 101 UPGRADED\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		brw.Flush()
		in, _ := io.ReadAll(brw)
		// A clean end of input: the client still reads (only its write side closed).
		if _, err := conn.Write(execFrame(1, "done")); err == nil {
			time.Sleep(50 * time.Millisecond)
		}
		got <- string(in)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return New(sock), got
}

type failAfter struct {
	data []byte
	err  error
}

func (f *failAfter) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

// ExecStdin feeds stdin and half-closes it at a clean end; on a source error it closes
// the connection (the process sees its input cut short) and returns that error.
func TestExecStdinCutsTheInputShortOnASourceError(t *testing.T) {
	c, got := stdinServer(t)
	id := strings.Repeat("a", 64)
	var out bytes.Buffer
	if err := c.ExecStdin(context.Background(), id, strings.NewReader("all of the dump"), &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if in := <-got; in != "all of the dump" || out.String() != "done" {
		t.Fatalf("stdin %q, stdout %q", in, out.String())
	}
	bad := errors.New("chunk failed authentication")
	err := c.ExecStdin(context.Background(), id, &failAfter{data: []byte("part of it"), err: bad}, io.Discard, io.Discard)
	if !errors.Is(err, bad) {
		t.Fatalf("a failed source: %v", err)
	}
	<-got
}
