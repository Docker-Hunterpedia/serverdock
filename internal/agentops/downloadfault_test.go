package agentops

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
)

// The ways a download goes wrong: s is the storage, obj what it holds.
var downloadFaults = map[string]func(w http.ResponseWriter, obj []byte){
	"ends early": func(w http.ResponseWriter, obj []byte) {
		w.Header().Set("Content-Length", strconv.Itoa(len(obj)))
		_, _ = w.Write(obj[:len(obj)/2])
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	},
	"the connection is reset in the middle": func(w http.ResponseWriter, obj []byte) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			panic(err)
		}
		_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: " + strconv.Itoa(len(obj)) + "\r\n\r\n")
		_, _ = buf.Write(obj[:len(obj)/2])
		_ = buf.Flush()
		_ = conn.(*net.TCPConn).SetLinger(0)
		_ = conn.Close()
	},
	"a length that is too short": func(w http.ResponseWriter, obj []byte) {
		w.Header().Set("Content-Length", strconv.Itoa(len(obj)-7))
		_, _ = w.Write(obj[:len(obj)-7])
	},
	"more than the object": func(w http.ResponseWriter, obj []byte) {
		_, _ = w.Write(obj)
		_, _ = w.Write([]byte("<Error>extra</Error>"))
	},
	"an error page with status 200": func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><h1>502 Bad Gateway</h1></body></html>")
	},
	"an S3 error document with status 200": func(w http.ResponseWriter, _ []byte) {
		_, _ = io.WriteString(w, `<?xml version="1.0"?><Error><Code>InternalError</Code></Error>`)
	},
	"nothing with status 200": func(http.ResponseWriter, []byte) {},
}

// brokenTarget is a target without a length of its own (a folder, SFTP) whose read fails.
type brokenTarget struct {
	*memTarget
	err error // nil: the read ends early and cleanly
}

func (b brokenTarget) GetObject(_ context.Context, key string) (io.ReadCloser, int64, error) {
	obj := b.objects[key]
	var r io.Reader = bytes.NewReader(obj[:len(obj)/2])
	if b.err != nil {
		r = io.MultiReader(r, readerFunc(func([]byte) (int, error) { return 0, b.err }))
	}
	return io.NopCloser(r), int64(len(obj)), nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A download that ends early, fails in the middle, has a wrong length or is an error page with
// status 200 is never a success: not for the read-back of a backup, not for a restore of any
// engine and not for a restore test. No restore command sees a clean end of its input.
func TestAFailedDownloadIsNeverASuccess(t *testing.T) {
	var fault func(http.ResponseWriter, []byte)
	var other stream.Target // a target of another kind, when set
	mem := &memTarget{objects: map[string][]byte{}}
	r, bucket, args := backupRig(t, func(d *Deps) {
		d.OpenTarget = func(a TargetArgs) (stream.Target, error) {
			if other != nil {
				return other, nil
			}
			c := a.S3.Get()
			return stream.NewS3(c.config(), d.S3Dial(c.AllowPrivate))
		}
	})
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.RawQuery == "" && fault != nil {
			fault(w, bucket.Object(args.Key))
			return
		}
		bucket.ServeHTTP(w, req)
	}))
	defer proxy.Close()
	s3 := args.Target.S3.Get()
	s3.Endpoint = proxy.URL
	args.Target.S3 = Hide(s3)

	ctx := context.Background()
	dump := make([]byte, 300<<10) // does not compress: half the object is in the middle of the data
	_, _ = rand.Read(dump)
	r.fd.execOut = dump
	res, err := r.cl.BackupRun(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	r.fd.execOut = nil
	r.fd.execReply = func(cmd []string) (string, int) {
		if cmd[0] == "df" { // ClickHouse asks for room before it takes the file
			return "Filesystem 1024-blocks Used Available Capacity Mounted\n/dev/x 1 1 900000000 1% /var\n", 0
		}
		return "", 0
	}
	args.Wrapped, args.Dump.Cmd, args.Dump.Env = "", nil, nil
	args.DumpBytes, args.DumpSHA256, args.RawBytes = res.DumpBytes, res.DumpSHA256, res.RawBytes

	engines := []string{"postgres", "mysql", "redis", "mongodb", "clickhouse"}
	run := func(name string) {
		if _, err := r.cl.BackupVerify(ctx, args); err == nil {
			t.Errorf("%s: the read-back passed", name)
		}
		for _, engine := range engines {
			a := args
			a.Dump = DumpSpec{Engine: engine, Cmd: []string{"restore-it"}}
			clean := len(r.fd.execStdin)
			execs := len(r.fd.execs)
			_, err := r.cl.BackupRestore(ctx, a)
			if err == nil {
				t.Errorf("%s: a restore of %s succeeded", name, engine)
			}
			var oe *agent.OpError
			if err != nil && !errors.As(err, &oe) {
				t.Errorf("%s: %s: %v", name, engine, err)
			}
			if len(r.fd.execStdin) != clean {
				t.Errorf("%s: the restore of %s got a clean end of input", name, engine)
			}
			for _, x := range r.fd.execs[execs:] {
				if engine == "clickhouse" && len(x.Cmd) > 0 && x.Cmd[0] == "restore-it" {
					t.Errorf("%s: the ClickHouse restore command ran", name)
				}
			}
		}
	}
	for name, f := range downloadFaults {
		fault = f
		run(name)
	}
	// The same object through targets whose reads fail or end early.
	mem.objects[args.Key] = bucket.Object(args.Key)
	fault = nil
	for name, broken := range map[string]brokenTarget{"a short read": {memTarget: mem}, "a read error": {memTarget: mem, err: errors.New("input/output error")}} {
		other = broken
		run(name)
		other = nil
	}
	// And without a fault each of them is a success, so the faults above are what failed them.
	if _, err := r.cl.BackupVerify(ctx, args); err != nil {
		t.Fatal(err)
	}
	for _, engine := range engines {
		a := args
		a.Dump = DumpSpec{Engine: engine, Cmd: []string{"restore-it"}}
		if _, err := r.cl.BackupRestore(ctx, a); err != nil {
			t.Errorf("a whole download, %s: %v", engine, err)
		}
	}
}

// The same for the load of a restore test.
func TestARestoreTestOfAFailedDownloadFails(t *testing.T) {
	for _, engine := range []string{"postgres", "mysql", "redis", "mongodb"} {
		t.Run(engine, func(t *testing.T) {
			var fault func(http.ResponseWriter, []byte)
			r, bucket, args := backupRig(t)
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.RawQuery == "" && fault != nil {
					fault(w, bucket.Object(args.Key))
					return
				}
				bucket.ServeHTTP(w, req)
			}))
			defer proxy.Close()
			s3 := args.Target.S3.Get()
			s3.Endpoint = proxy.URL
			args.Target.S3 = Hide(s3)
			dump := make([]byte, 100<<10)
			_, _ = rand.Read(dump)
			load := testBackup(t, r, args, engine, dump)
			ready := map[string]string{"redis": "PONG", "mongodb": "1"}[engine]
			r.fd.execReply = func([]string) (string, int) { return ready, 0 }
			for name, f := range downloadFaults {
				id, err := r.cl.RestoreTestStart(context.Background(), startArgs(engine))
				if err != nil {
					t.Fatal(err)
				}
				load.Container, fault = id, f
				if err := r.cl.RestoreTestLoad(context.Background(), RestoreTestLoadArgs{DB: restoreTestDB(engine), Backup: load}); err == nil {
					t.Errorf("%s: the test's load succeeded", name)
				}
				fault = nil
				if _, err := r.cl.RestoreTestEnd(context.Background(), 4); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
