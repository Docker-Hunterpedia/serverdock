package targets

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream/s3test"
)

func plainDial(bool) stream.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, addr)
	}
}

// subject is one target and what a test can see behind it.
type subject struct {
	t stream.Target
	// files lists what is stored, by key, unfinished uploads included.
	files func() []string
	// unmount takes the storage away: nothing can be told about a copy then.
	unmount func()
}

func subjects() map[string]func(t *testing.T) subject {
	return map[string]func(t *testing.T) subject{
		"s3": func(t *testing.T) subject {
			fake := s3test.New()
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)
			s, err := stream.NewS3(stream.S3Config{Endpoint: srv.URL, Region: "r", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true, AllowHTTP: true}, plainDial(false))
			if err != nil {
				t.Fatal(err)
			}
			return subject{t: s, files: fake.Keys, unmount: srv.Close}
		},
	}
}

const key = "serverdock/shop-db/20261224T000000Z-manual-0011.sdbk"

func put(t *testing.T, target stream.Target, k string, data []byte) {
	t.Helper()
	up, err := target.NewUpload(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	for len(data) > 0 {
		n := min(100_000, len(data))
		if _, err := up.Write(data[:n]); err != nil {
			t.Fatal(err)
		}
		data = data[n:]
	}
	if err := up.Close(); err != nil {
		t.Fatal(err)
	}
}

// Every kind of target behaves the same.
func TestTargets(t *testing.T) {
	ctx := context.Background()
	for name, make_ := range subjects() {
		t.Run(name, func(t *testing.T) {
			s := make_(t)
			data := make([]byte, 3<<20+17)
			_, _ = rand.Read(data)
			if found, err := s.t.HeadObject(ctx, key); name != "sftp" && (found || err != nil) {
				t.Fatalf("missing: %v %v", found, err)
			}
			if _, _, err := s.t.GetObject(ctx, key); err == nil {
				t.Fatal("a missing copy was opened")
			}
			put(t, s.t, key, data)
			if found, err := s.t.HeadObject(ctx, key); !found || err != nil {
				t.Fatalf("there: %v %v", found, err)
			}
			r, size, err := s.t.GetObject(ctx, key)
			if err != nil {
				t.Fatal(err)
			}
			got, err := io.ReadAll(r)
			_ = r.Close()
			if err != nil || !bytes.Equal(got, data) || size != -1 && size != int64(len(data)) {
				t.Fatalf("read: %d of %d bytes, size %d, %v", len(got), len(data), size, err)
			}
			// An aborted upload leaves nothing.
			other := strings.Replace(key, "0011", "0022", 1)
			up, err := s.t.NewUpload(ctx, other)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = up.Write(data)
			up.Abort()
			if found, err := s.t.HeadObject(ctx, other); found || err != nil {
				t.Fatalf("aborted: %v %v", found, err)
			}
			if f := s.files(); len(f) != 1 || f[0] != key {
				t.Fatalf("stored: %q", f)
			}
			for range 2 { // a missing one is not an error
				if err := s.t.DeleteObject(ctx, key); err != nil {
					t.Fatal(err)
				}
			}
			if found, err := s.t.HeadObject(ctx, key); found || err != nil {
				t.Fatalf("deleted: %v %v", found, err)
			}
			if n, err := s.t.AbortIncomplete(ctx, key); n != 0 || err != nil {
				t.Fatalf("nothing left: %d %v", n, err)
			}
			put(t, s.t, key, data[:10])
			s.unmount()
			if found, err := s.t.HeadObject(ctx, key); err == nil {
				t.Fatalf("a storage that is away said found=%v", found)
			}
			if _, _, err := s.t.GetObject(ctx, key); err == nil {
				t.Fatal("a storage that is away was read")
			}
		})
	}
}

