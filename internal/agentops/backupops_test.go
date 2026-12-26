package agentops

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
)

type execCall struct {
	Container string
	Cmd, Env  []string
}

func dockerFrame(kind byte, p []byte) []byte {
	h := make([]byte, 8)
	h[0] = kind
	binary.BigEndian.PutUint32(h[4:], uint32(len(p)))
	return append(h, p...)
}

func (f *fakeDocker) putArchive(dir string, body []byte) {
	tr := tar.NewReader(bytes.NewReader(body))
	f.putDirs = append(f.putDirs, dir)
	for {
		h, err := tr.Next()
		if err != nil {
			return
		}
		b, _ := io.ReadAll(tr)
		f.puts = append(f.puts, *h)
		f.archives[dir+"/"+h.Name] = b
	}
}

const s3Secret = "agent-side-S3-secret-sentinel"

func backupRig(t *testing.T, mods ...func(*Deps)) (*rig, *s3test.Fake, BackupArgs) {
	t.Helper()
	bucket := s3test.New()
	srv := httptest.NewServer(bucket)
	t.Cleanup(srv.Close)
	r := newRig(t, func(d *Deps) {
		d.S3Dial = func(bool) stream.DialFunc {
			return func(ctx context.Context, n, a string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, n, a)
			}
		}
		for _, m := range mods {
			m(d)
		}
	})
	c := r.fd.add(&fakeContainer{Name: "sd-shop-db-d1-a1", Labels: ours(nil)})
	key := bytes.Repeat([]byte{9}, 32)
	args := BackupArgs{Container: c.ID, Service: 7, Key: "p/serverdock/shop-db/x.sdbk",
		Target:  TargetArgs{Kind: TargetS3, S3: Hide(S3Target{Endpoint: srv.URL, Region: "us-east-1", Bucket: "b", AccessKey: "AK", SecretKey: s3Secret, PathStyle: true, AllowHTTP: true})},
		DataKey: base64.StdEncoding.EncodeToString(key), Wrapped: base64.StdEncoding.EncodeToString([]byte("sealed-by-master-key")),
		Dump: DumpSpec{Engine: "postgres", Cmd: []string{"pg_dump", "-Fc", "-U", "app", "-d", "app"}, Env: []string{"PGPASSWORD=db-secret-value"}}}
	return r, bucket, args
}

// One backup end to end on the agent side: exec, gzip, the format and a multipart
// upload; then verify, a corrupted copy refused, and a restore that copies the dump
// into the container, runs the restore argv and removes the file.
func TestBackupOpsRoundTrip(t *testing.T) {
	r, bucket, args := backupRig(t)
	ctx := context.Background()
	dump := []byte(strings.Repeat("PGDMP custom format bytes ", 30000)) // under the fake's 1 MiB body cap
	r.fd.execOut = dump
	res, err := r.cl.BackupRun(ctx, args)
	if err != nil {
		t.Fatal(err)
	}
	if res.RawBytes != int64(len(dump)) || res.DumpBytes == 0 || res.StoredBytes != int64(len(bucket.Object(args.Key))) {
		t.Fatalf("%+v", res)
	}
	stored := bucket.Object(args.Key)
	if bytes.Contains(stored, []byte("PGDMP")) || !bytes.HasPrefix(stored, []byte("SDBK")) {
		t.Fatal("the object is not encrypted")
	}
	ex := r.fd.execs[0]
	if strings.Join(ex.Cmd, " ") != "pg_dump -Fc -U app -d app" || ex.Env[0] != "PGPASSWORD=db-secret-value" {
		t.Fatalf("%+v", ex)
	}

	v := args
	v.Wrapped, v.Dump.Cmd, v.Dump.Env = "", nil, nil
	v.DumpBytes, v.DumpSHA256, v.RawBytes = res.DumpBytes, res.DumpSHA256, res.RawBytes
	if _, err := r.cl.BackupVerify(ctx, v); err != nil {
		t.Fatalf("verify: %v", err)
	}
	bad := v
	bad.DumpSHA256 = strings.Repeat("0", 64)
	if _, err := r.cl.BackupVerify(ctx, bad); err == nil || !strings.Contains(err.Error(), "not the one that was uploaded") {
		t.Fatalf("wrong digest: %v", err)
	}
	bucket.Corrupt = true
	if _, err := r.cl.BackupVerify(ctx, v); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatalf("corrupted: %v", err)
	}
	bucket.Corrupt = false

	rs := v
	rs.Dump = DumpSpec{Engine: "postgres", Cmd: []string{"pg_restore", "--clean", "--single-transaction", "--exit-on-error", "-U", "app", "-d", "app"}}
	r.fd.execOut = nil
	if _, err := r.cl.BackupRestore(ctx, rs); err != nil {
		t.Fatalf("restore: %v", err)
	}
	// The dump went through the restore command's stdin; no file was copied in.
	if n := len(r.fd.execStdin); n != 1 || !bytes.Equal(r.fd.execStdin[0], dump) {
		t.Fatalf("the restore's stdin got %d streams", n)
	}
	if len(r.fd.archives) != 0 {
		t.Fatalf("a file was copied into the container: %v", r.fd.archives)
	}
	last := r.fd.execs[len(r.fd.execs)-1]
	if strings.Join(last.Cmd, " ") != "pg_restore --clean --single-transaction --exit-on-error -U app -d app" {
		t.Fatalf("%+v", last)
	}
	// A damaged object is refused, and no restore command ever saw a clean end of input
	// (here the first chunk fails, before the command starts; a later failure cuts the
	// input short: dockerapi TestExecStdinCutsTheInputShortOnASourceError).
	bucket.Corrupt = true
	if _, err := r.cl.BackupRestore(ctx, rs); err == nil {
		t.Fatal("a damaged backup was restored")
	}
	bucket.Corrupt = false
	if len(r.fd.execStdin) != 1 {
		t.Fatalf("the damaged stream was ended cleanly (%d clean streams)", len(r.fd.execStdin))
	}
}

func TestBackupRunRefusals(t *testing.T) {
	r, bucket, args := backupRig(t)
	ctx := context.Background()
	// Another service's container is never dumped.
	other := r.fd.add(&fakeContainer{Name: "sd-shop-x-d1-a1", Labels: ours(map[string]string{LabelService: "8"})})
	a := args
	a.Container = other.ID
	if _, err := r.cl.BackupRun(ctx, a); !IsCode(err, agent.CodeRefusedUnowned) {
		t.Fatalf("other service: %v", err)
	}
	// A failed dump is an error with its stderr; the upload is aborted (no object).
	r.fd.execOut, r.fd.execStderr, r.fd.execCode = []byte("partial"), "pg_dump: error: connection failed", 1
	_, err := r.cl.BackupRun(ctx, args)
	if err == nil || !strings.Contains(err.Error(), "exit 1") || !strings.Contains(err.Error(), "connection failed") {
		t.Fatalf("%v", err)
	}
	if len(bucket.Keys()) != 0 {
		t.Fatalf("an object was left: %v", bucket.Keys())
	}
	// A command that was killed says why that usually happens.
	r.fd.execStderr, r.fd.execCode = "", 137
	if _, err := r.cl.BackupRun(ctx, args); err == nil || !strings.Contains(err.Error(), "exit 137, killed, probably at its memory limit") {
		t.Fatalf("%v", err)
	}
	// Hostile args are refused before anything runs.
	for name, mutate := range map[string]func(*BackupArgs){
		"key with ..":  func(a *BackupArgs) { a.Key = "a/../b" },
		"short key":    func(a *BackupArgs) { a.DataKey = base64.StdEncoding.EncodeToString([]byte("short")) },
		"engine":       func(a *BackupArgs) { a.Dump.Engine = "mongo" },
		"container id": func(a *BackupArgs) { a.Container = "abc" },
	} {
		a := args
		mutate(&a)
		if _, err := r.cl.BackupRun(ctx, a); !IsCode(err, agent.CodeInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Without an S3 dialer (backups off) the op is refused.
	r2 := newRig(t)
	c := r2.fd.add(&fakeContainer{Name: "sd-shop-db-d1-a1", Labels: ours(nil)})
	a = args
	a.Container = c.ID
	if _, err := r2.cl.BackupRun(ctx, a); !IsCode(err, agent.CodePolicy) {
		t.Fatalf("no dialer: %v", err)
	}
	// The args never print a secret.
	if s := fmt.Sprintf("%v %+v %#v %s", args, args, args, args); strings.Contains(s, s3Secret) || strings.Contains(s, "db-secret-value") || strings.Contains(s, args.DataKey) {
		t.Fatalf("%s", s)
	}
}
