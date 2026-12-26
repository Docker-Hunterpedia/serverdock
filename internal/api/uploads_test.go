package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
)

func uploadServer(t *testing.T, stall, total time.Duration) (*fixture, *uploads.Store, string, *httptest.Server) {
	t.Helper()
	f := newFixture(t, true)
	dir := filepath.Join(t.TempDir(), "uploads")
	ups := uploads.New(uploads.Config{Dir: dir, Free: func(string) (uint64, error) { return 1 << 40, nil },
		InUse: func(context.Context) (map[string]bool, error) { return nil, nil }})
	cfg := f.srv.cfg
	cfg.Uploads, cfg.UploadStall, cfg.UploadTotal = ups, stall, total
	srv := httptest.NewTLSServer(New(cfg).Handler())
	t.Cleanup(srv.Close)
	return f, ups, dir, srv
}

func oneFile(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "Dockerfile", Mode: 0o644, Size: 4})
	_, _ = tw.Write([]byte("FROM"))
	_ = tw.Close()
	_ = gz.Close()
	return b.Bytes()
}

func put(t *testing.T, srv *httptest.Server, token, id string, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequest("PUT", srv.URL+"/api/v1/uploads/"+id, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := srv.Client().Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// ownerOf is the store's owner of a fixture token, as the route derives it.
func ownerOf(t *testing.T, f *fixture, name string) uploads.Owner {
	t.Helper()
	c, err := f.as.VerifyToken(context.Background(), f.tokens[name])
	if err != nil {
		t.Fatal(err)
	}
	return uploads.Owner{Kind: "token", ID: strconv.FormatInt(c.ID, 10)}
}

func TestTheUploadRouteTakesTheArchiveOfTheIdsOwnerOnly(t *testing.T) {
	f, ups, dir, srv := uploadServer(t, time.Minute, time.Minute)
	body := oneFile(t)
	id, _, err := ups.Begin(context.Background(), ownerOf(t, f, "token admin"), 1, int64(len(body)), 4)
	if err != nil {
		t.Fatal(err)
	}
	// Another credential and an unknown id are the same 404.
	for who, c := range map[string][2]string{"another token": {f.tokens["token write"], id}, "an unknown id": {f.tokens["token admin"], strings.Repeat("0", 32)}} {
		if code, msg := put(t, srv, c[0], c[1], bytes.NewReader(body)); code != 404 {
			t.Errorf("%s: %d %s", who, code, msg)
		}
	}
	code, msg := put(t, srv, f.tokens["token admin"], id, bytes.NewReader(body))
	if code != 200 || !strings.Contains(msg, `"sha256"`) {
		t.Fatalf("%d %s", code, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, id+".tar")); err != nil {
		t.Fatal(err)
	}
	if code, msg := put(t, srv, f.tokens["token admin"], id, bytes.NewReader(body)); code != 409 {
		t.Errorf("twice: %d %s", code, msg)
	}
	// A refusal says why.
	bad := []byte("not an archive")
	id, _, err = ups.Begin(context.Background(), ownerOf(t, f, "token admin"), 2, int64(len(bad)), 4)
	if err != nil {
		t.Fatal(err)
	}
	if code, msg := put(t, srv, f.tokens["token admin"], id, bytes.NewReader(bad)); code != 400 || !strings.Contains(msg, "upload_refused") {
		t.Errorf("%d %s", code, msg)
	}
}

// A sender that stops is cut off, and so is one that trickles past the total; nothing of
// either stays.
func TestAStalledUploadIsCutOff(t *testing.T) {
	for name, c := range map[string]struct {
		stall, total, every time.Duration
	}{
		"silence": {200 * time.Millisecond, time.Minute, 0},
		"trickle": {time.Minute, 300 * time.Millisecond, 50 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			f, ups, dir, srv := uploadServer(t, c.stall, c.total)
			body := oneFile(t)
			id, _, err := ups.Begin(context.Background(), ownerOf(t, f, "token admin"), 1, int64(len(body)), 4)
			if err != nil {
				t.Fatal(err)
			}
			pr, pw := io.Pipe()
			defer pw.Close()
			go func() {
				for i := 0; i < len(body); i++ {
					if _, err := pw.Write(body[i : i+1]); err != nil {
						return
					}
					if c.every == 0 {
						return // and then silence
					}
					time.Sleep(c.every)
				}
			}()
			done := make(chan int, 1)
			go func() {
				code, _ := put(t, srv, f.tokens["token admin"], id, pr)
				done <- code
			}()
			select {
			case code := <-done:
				if code == 200 {
					t.Fatal("taken")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting")
			}
			deadline := time.Now().Add(5 * time.Second)
			for {
				left, _ := os.ReadDir(dir)
				if len(left) == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("left %v", left)
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

// The route of the actions gives a one-app token its limit, and the API description is not
// for it.
func TestTheRESTLayerCarriesTheOneAppLimit(t *testing.T) {
	f, _, _, srv := uploadServer(t, time.Minute, time.Minute)
	c, err := f.as.VerifyToken(context.Background(), f.tokens["token write"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.W.Exec(`UPDATE api_tokens SET upload_only = 1 WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	get := func(path string) int {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+f.tokens["token write"])
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := get("/api/v1/openapi.json"); code != 403 {
		t.Errorf("openapi: %d", code)
	}
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/actions/services.list", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+f.tokens["token write"])
	req.Header.Set("Content-Type", "application/json")
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 403 {
		t.Errorf("services.list: %d", res.StatusCode)
	}
}

// The real server caps request bodies at 1 MiB, but not an upload's.
func TestAnUploadIsNotCutAtTheServersBodyCap(t *testing.T) {
	h := http.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		fmt.Fprint(w, n)
	}))
	// Through Serve, as the server runs it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	// Go keeps a refused request's connection for half a second, and looks at it twice a second.
	go func() { served <- Serve(ctx, ln, h, 10*time.Second) }()
	defer func() {
		stop()
		if err := <-served; err != nil {
			t.Error(err)
		}
	}()
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"PUT", "/api/v1/uploads/abc", 200},
		{"POST", "/api/v1/uploads/abc", 413},
		{"POST", "/api/v1/actions/services.list", 413},
		{"PUT", "/api/v1/actions/services.list", 413},
	} {
		req, _ := http.NewRequest(c.method, "http://"+ln.Addr().String()+c.path, bytes.NewReader(make([]byte, MaxBodyBytes+1)))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, res.StatusCode, c.want)
		}
	}
}
