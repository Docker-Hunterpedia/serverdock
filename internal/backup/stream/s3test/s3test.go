// Package s3test is an in-memory S3 for tests of the backup code (plan 0008). It is
// imported only by tests.
package s3test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Fake is an S3 bucket in memory. It checks that every request carries a SigV4
// Authorization header and a payload hash that matches its body.
type Fake struct {
	mu      sync.Mutex
	Objects map[string][]byte
	uploads map[string]map[int][]byte
	upKeys  map[string]string // upload id -> key
	n       int
	// Corrupt, if set, flips one byte of every object served by GET.
	Corrupt bool
	// Grow, if set, appends that many bytes to every object served by GET (an object larger than what was sent).
	Grow int
	// DeleteStatus makes a DELETE of a key answer with that HTTP status and an S3 error
	// (403 and 409 are what an object lock or a restricted key sends); the object stays.
	DeleteStatus map[string]int
	// Deleted lists the keys a DELETE removed or was refused for, in order.
	Deleted []string
	// HeadStatus makes a HEAD of a key answer with that HTTP status (a 500 or a 403).
	HeadStatus map[string]int
	// Heads lists the keys a HEAD asked for, in order.
	Heads []string
	// MaxPart is the largest part or single body received.
	MaxPart int
}

// Lock and Unlock let a test change Objects while the server may be serving.
func (f *Fake) Lock()   { f.mu.Lock() }
func (f *Fake) Unlock() { f.mu.Unlock() }

// New returns an empty bucket.
func New() *Fake {
	return &Fake{Objects: map[string][]byte{}, uploads: map[string]map[int][]byte{}, upKeys: map[string]string{}}
}

// Object returns a copy of an object.
func (f *Fake) Object(key string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.Objects[key]...)
}

// Keys lists the stored keys.
func (f *Fake) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for k := range f.Objects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Pending is the number of multipart uploads started and not completed or aborted.
func (f *Fake) Pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.uploads)
}

func hashHex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	f.MaxPart = max(f.MaxPart, len(body))
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=") || r.Header.Get("X-Amz-Content-Sha256") != hashHex(body) {
		http.Error(w, "<Error><Code>SignatureDoesNotMatch</Code></Error>", 403)
		return
	}
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/") // path style: /bucket/key
	q := r.URL.Query()
	switch {
	case r.Method == http.MethodPost && q.Has("uploads"):
		f.n++
		id := "up" + strconv.Itoa(f.n)
		f.uploads[id] = map[int][]byte{}
		f.upKeys[id] = key
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", id)
	case r.Method == http.MethodPut && q.Has("uploadId"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", fmt.Sprintf("\"etag%d\"", n))
	case r.Method == http.MethodPost && q.Has("uploadId"):
		var c struct {
			Parts []struct{ PartNumber int } `xml:"Part"`
		}
		_ = xml.Unmarshal(body, &c)
		parts := f.uploads[q.Get("uploadId")]
		var all []byte
		for _, p := range c.Parts {
			all = append(all, parts[p.PartNumber]...)
		}
		f.Objects[key] = all
		delete(f.uploads, q.Get("uploadId"))
		fmt.Fprint(w, "<CompleteMultipartUploadResult/>")
	case r.Method == http.MethodGet && q.Has("uploads"):
		fmt.Fprint(w, "<ListMultipartUploadsResult>")
		for id, k := range f.upKeys {
			if _, open := f.uploads[id]; open && strings.HasPrefix(k, q.Get("prefix")) {
				fmt.Fprintf(w, "<Upload><Key>%s</Key><UploadId>%s</UploadId></Upload>", k, id)
			}
		}
		fmt.Fprint(w, "</ListMultipartUploadsResult>")
	case r.Method == http.MethodDelete && q.Has("uploadId"):
		delete(f.uploads, q.Get("uploadId"))
		w.WriteHeader(204)
	case r.Method == http.MethodPut:
		f.Objects[key] = body
	case r.Method == http.MethodHead:
		f.Heads = append(f.Heads, key)
		if st := f.HeadStatus[key]; st != 0 {
			w.WriteHeader(st)
			return
		}
		if _, ok := f.Objects[key]; !ok {
			w.WriteHeader(404)
		}
	case r.Method == http.MethodGet:
		b, ok := f.Objects[key]
		if !ok {
			http.Error(w, "<Error><Code>NoSuchKey</Code></Error>", 404)
			return
		}
		if f.Corrupt && len(b) > 100 {
			b = append([]byte(nil), b...)
			b[len(b)-30] ^= 1
		}
		if f.Grow > 0 {
			b = append(append([]byte(nil), b...), make([]byte, f.Grow)...)
		}
		w.Write(b)
	case r.Method == http.MethodDelete:
		f.Deleted = append(f.Deleted, key)
		if st := f.DeleteStatus[key]; st != 0 {
			http.Error(w, "<Error><Code>AccessDenied</Code></Error>", st)
			return
		}
		delete(f.Objects, key)
		w.WriteHeader(204)
	default:
		http.Error(w, "<Error><Code>NotImplemented</Code></Error>", 501)
	}
}
