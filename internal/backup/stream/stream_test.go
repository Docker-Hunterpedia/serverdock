package stream

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var (
	testKey     = bytes.Repeat([]byte{7}, 32)
	testWrapped = []byte("wrapped-key-blob")
)

func encrypt(t *testing.T, plain []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w, err := NewWriter(&out, testKey, testWrapped)
	if err != nil {
		t.Fatal(err)
	}
	// Odd write sizes cross chunk boundaries.
	for p := plain; len(p) > 0; {
		n := min(len(p), 333_333)
		if _, err := w.Write(p[:n]); err != nil {
			t.Fatal(err)
		}
		p = p[n:]
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func decrypt(b []byte, key []byte) ([]byte, error) {
	wrapped, rest, digest, err := ReadHeader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(wrapped, testWrapped) {
		return nil, errors.New("wrapped key changed")
	}
	r, err := NewReader(rest, key, digest)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}

func TestFormatRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, ChunkSize - 1, ChunkSize, ChunkSize + 1, 3*ChunkSize + 17} {
		plain := make([]byte, size)
		rand.Read(plain)
		got, err := decrypt(encrypt(t, plain), testKey)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("size %d: %v", size, err)
		}
	}
}

// chunkOffsets returns where each chunk's length prefix starts.
func chunkOffsets(b []byte) []int {
	off := 7 + int(binary.BigEndian.Uint16(b[5:7]))
	var out []int
	for off < len(b) {
		out = append(out, off)
		off += 4 + int(binary.BigEndian.Uint32(b[off:]))
	}
	return out
}

func TestFormatRefusesTampering(t *testing.T) {
	plain := make([]byte, 2*ChunkSize+100)
	rand.Read(plain)
	ct := encrypt(t, plain)
	offs := chunkOffsets(ct) // three chunks: full, full, last (100 bytes)
	if len(offs) != 3 {
		t.Fatalf("%d chunks", len(offs))
	}
	cases := map[string][]byte{
		"truncated after a full chunk": ct[:offs[1]],
		"last chunk dropped":           ct[:offs[2]],
		"cut inside a chunk":           ct[:offs[2]+10],
		"trailing bytes":               append(append([]byte(nil), ct...), 0),
	}
	flip := append([]byte(nil), ct...)
	flip[offs[1]+50] ^= 1
	cases["flipped bit"] = flip
	swapped := append([]byte(nil), ct[:offs[0]]...)
	swapped = append(swapped, ct[offs[1]:offs[2]]...)
	swapped = append(swapped, ct[offs[0]:offs[1]]...)
	swapped = append(swapped, ct[offs[2]:]...)
	cases["reordered chunks"] = swapped
	hdr := append([]byte(nil), ct...)
	hdr[8] ^= 1 // inside the wrapped key: the header digest changes
	cases["changed header"] = hdr
	// A chunk from another backup made with the same key.
	other := encrypt(t, plain)
	other[7] = 'x'
	mixed := append(append([]byte(nil), ct[:offs[1]]...), encryptOtherHeader(t, plain)[offs[1]:]...)
	cases["chunk from another backup"] = mixed
	for name, b := range cases {
		if _, err := decrypt(b, testKey); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := decrypt(ct, bytes.Repeat([]byte{8}, 32)); !errors.Is(err, ErrTampered) {
		t.Errorf("wrong key: %v", err)
	}
	if _, _, _, err := ReadHeader(strings.NewReader("PK\x03\x04 not a backup")); !errors.Is(err, ErrFormat) {
		t.Errorf("format: %v", err)
	}
}

func encryptOtherHeader(t *testing.T, plain []byte) []byte {
	var out bytes.Buffer
	w, err := NewWriter(&out, testKey, []byte("wrapped-key-blob-of-another-one"))
	if err != nil {
		t.Fatal(err)
	}
	w.Write(plain)
	w.Close()
	// Re-head it with our header length so offsets line up: replace the header.
	b := out.Bytes()
	ourHdr, _ := header(testWrapped)
	theirLen := 7 + int(binary.BigEndian.Uint16(b[5:7]))
	return append(ourHdr, b[theirLen:]...)
}

// The SigV4 signer against the documented AWS example (GET Bucket Lifecycle, S3
// "Signature Calculations for the Authorization Header", examplebucket, 2013-05-24).
func TestSigV4DocumentedExample(t *testing.T) {
	s, err := NewS3(S3Config{Endpoint: "https://s3.amazonaws.com", Region: "us-east-1", Bucket: "examplebucket",
		AccessKey: "AKIAIOSFODNN7EXAMPLE", SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC) }
	u, _ := url.Parse("https://examplebucket.s3.amazonaws.com/?lifecycle=")
	req, _ := http.NewRequest(http.MethodGet, u.String(), nil)
	req.URL.RawQuery = "lifecycle="
	s.sign(req, hashHex(nil))
	want := "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543"
	if got := req.Header.Get("Authorization"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// fakeS3 is an in-memory S3 that checks each request carries a SigV4 header and a
// content hash that matches the body.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	uploads map[string]map[int][]byte
	n       int
	fail    string // an operation to fail with 500
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AK/") || r.Header.Get("X-Amz-Content-Sha256") != hashHex(body) {
		http.Error(w, "<Error><Code>SignatureDoesNotMatch</Code></Error>", 403)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	q := r.URL.Query()
	op := r.Method + " " + map[bool]string{true: "multipart"}[q.Has("uploadId") || q.Has("uploads")]
	if f.fail != "" && strings.Contains(op+" "+r.URL.RawQuery, f.fail) {
		http.Error(w, "<Error><Code>InternalError</Code></Error>", 500)
		return
	}
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.n++
		id := "up" + strconv.Itoa(f.n)
		f.uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == http.MethodPut && q.Has("uploadId"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", fmt.Sprintf("\"etag%d\"", n))
	case r.Method == http.MethodPost && q.Has("uploadId"):
		var c struct {
			Parts []completePart `xml:"Part"`
		}
		xml.Unmarshal(body, &c)
		parts := f.uploads[q.Get("uploadId")]
		var all []byte
		nums := make([]int, 0, len(parts))
		for n := range parts {
			nums = append(nums, n)
		}
		sort.Ints(nums)
		for i, n := range nums {
			if i < len(nums)-1 && len(parts[n]) < 5<<20 {
				http.Error(w, "<Error><Code>EntityTooSmall</Code></Error>", 400)
				return
			}
			all = append(all, parts[n]...)
		}
		f.objects[key] = all
		delete(f.uploads, q.Get("uploadId"))
		fmt.Fprint(w, "<CompleteMultipartUploadResult/>")
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		delete(f.uploads, q.Get("uploadId"))
		w.WriteHeader(204)
	case r.Method == http.MethodPut:
		f.objects[key] = body
	case r.Method == http.MethodGet:
		b, ok := f.objects[key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", 404)
			return
		}
		w.Write(b)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(204)
	}
}

func newFake(t *testing.T) (*fakeS3, *S3) {
	t.Helper()
	f := &fakeS3{objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	s, err := NewS3(S3Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: "bucket", AccessKey: "AK", SecretKey: "SK-sentinel", PathStyle: true, AllowHTTP: true},
		func(ctx context.Context, network, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		})
	if err != nil {
		t.Fatal(err)
	}
	return f, s
}

// A backup goes through the format into a multipart upload of 8 MiB parts and comes
// back intact.
func TestMultipartRoundTrip(t *testing.T) {
	f, s := newFake(t)
	ctx := context.Background()
	plain := make([]byte, 20<<20)
	rand.Read(plain)
	up, err := s.NewUpload(ctx, "db/2026/x.sdbk")
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWriter(up, testKey, testWrapped)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(w, bytes.NewReader(plain)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := up.Close(); err != nil {
		t.Fatal(err)
	}
	if len(f.objects["db/2026/x.sdbk"]) == 0 || len(f.uploads) != 0 {
		t.Fatal("not stored")
	}
	body, _, err := s.GetObject(ctx, "db/2026/x.sdbk")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(body)
	body.Close()
	got, err := decrypt(b, testKey)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("%v", err)
	}
	if err := s.DeleteObject(ctx, "db/2026/x.sdbk"); err != nil || len(f.objects) != 0 {
		t.Fatalf("delete: %v", err)
	}
	// A small object (one part below 5 MiB) is fine too.
	up, _ = s.NewUpload(ctx, "small")
	up.Write([]byte("hello"))
	if err := up.Close(); err != nil || string(f.objects["small"]) != "hello" {
		t.Fatalf("small: %v", err)
	}
}

// A failed part aborts cleanly and the error names the operation and the S3 code,
// never the secret key.
func TestS3ErrorsAreShortAndSecretFree(t *testing.T) {
	f, s := newFake(t)
	f.fail = "partNumber=2"
	up, err := s.NewUpload(context.Background(), "k")
	if err != nil {
		t.Fatal(err)
	}
	_, err = up.Write(make([]byte, 2*PartSize))
	if err == nil || !strings.Contains(err.Error(), "upload part: HTTP 500 (InternalError)") || strings.Contains(err.Error(), "SK-sentinel") {
		t.Fatalf("%v", err)
	}
	up.Abort()
	if len(f.uploads) != 0 {
		t.Fatal("not aborted")
	}
	if _, _, err := s.GetObject(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "NoSuchKey") {
		t.Fatalf("%v", err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v %s", s.cfg, s.cfg, s.cfg, s.cfg), "SK-sentinel") {
		t.Fatal("the config prints its secret")
	}
}

func TestS3ConfigRules(t *testing.T) {
	base := S3Config{Region: "r", Bucket: "b", AccessKey: "a", SecretKey: "s"}
	for ep, ok := range map[string]bool{
		"https://s3.example.com": true, "https://s3.example.com:9000": true, "http://minio.lan:9000": false,
		"ftp://x": false, "https://user:pw@x": false, "https://x/path": false, "https://x?q=1": false, "": false,
	} {
		c := base
		c.Endpoint = ep
		if _, err := NewS3(c, nil); (err == nil) != ok {
			t.Errorf("%q: %v", ep, err)
		}
	}
	c := base
	c.Endpoint, c.AllowHTTP = "http://minio.lan:9000", true
	if _, err := NewS3(c, nil); err != nil {
		t.Errorf("allow_http: %v", err)
	}
}

// A redirect is never followed (it could send the signed request elsewhere).
func TestS3DoesNotFollowRedirects(t *testing.T) {
	hits := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	s, _ := NewS3(S3Config{Endpoint: srv.URL, Region: "r", Bucket: "b", AccessKey: "a", SecretKey: "s", PathStyle: true, AllowHTTP: true},
		func(ctx context.Context, n, a string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, n, a)
		})
	if _, _, err := s.GetObject(context.Background(), "k"); err == nil || hits != 0 {
		t.Fatalf("followed: %v %d", err, hits)
	}
}
