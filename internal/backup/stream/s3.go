package stream

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// S3 is a minimal S3 client (ADR 0015): SigV4 on net/http, six operations, every
// payload hashed and signed, no redirects followed. The transport's dialer is the
// caller's (netpolicy-checked); Config holds the only secret, SecretKey.
type S3 struct {
	cfg S3Config
	hc  *http.Client
	now func() time.Time
	// partSize is set by Expect; 0: PartSize.
	partSize int
}

// S3Config is one target.
type S3Config struct {
	Endpoint  string // https://host[:port]; http only when AllowHTTP
	Region    string
	Bucket    string
	AccessKey string
	SecretKey string // secret
	PathStyle bool   // https://host/bucket/key instead of https://bucket.host/key
	AllowHTTP bool
}

// String never shows the secret key.
func (c S3Config) String() string {
	return fmt.Sprintf("s3{%s %s bucket=%s path_style=%v}", c.Endpoint, c.Region, c.Bucket, c.PathStyle)
}

// GoString and Format keep the secret out of %#v and %v.
func (c S3Config) GoString() string           { return c.String() }
func (c S3Config) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, c.String()) }

// DialFunc dials one connection; production passes a netpolicy-checked dialer.
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// ErrS3 is a failed S3 request. Its text carries the operation, the HTTP status and
// the S3 error code only, never a signature, a key or the response body beyond the code.
var ErrS3 = errors.New("s3")

// StatusError is an ErrS3 for a non-2xx answer: the HTTP status and the S3 error code.
// errors.Is(err, ErrS3) holds.
type StatusError struct {
	Op     string
	Status int
	Code   string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s: %s: HTTP %d (%s)", ErrS3, e.Op, e.Status, e.Code)
}

// Is makes a StatusError an ErrS3.
func (e *StatusError) Is(target error) bool { return target == ErrS3 }

// Refused reports an answer that says "you may not": a 403, or a 409 or 400 from an
// object lock or retention rule. The bucket will not change its mind on a retry.
func (e *StatusError) Refused() bool {
	return e.Status == http.StatusForbidden || e.Status == http.StatusConflict ||
		(e.Status == http.StatusBadRequest && strings.Contains(e.Code, "Lock"))
}

// NewS3 checks the config and returns a client that dials with dial.
func NewS3(cfg S3Config, dial DialFunc) (*S3, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the endpoint must look like https://host[:port]")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !cfg.AllowHTTP {
			return nil, errors.New("the endpoint must use https (allow_http is for a local test or LAN endpoint)")
		}
	default:
		return nil, errors.New("the endpoint must use https")
	}
	if cfg.Region == "" || cfg.Bucket == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("region, bucket, access key and secret key are required")
	}
	cfg.Endpoint = u.Scheme + "://" + u.Host
	tr := &http.Transport{
		DialContext:           dial,
		ForceAttemptHTTP2:     true,
		MaxIdleConnsPerHost:   1,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		Proxy:                 nil, // never through a proxy from the environment
	}
	hc := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &S3{cfg: cfg, hc: hc, now: time.Now}, nil
}

// Close drops idle connections (a client is made per job, so nothing stays open).
func (s *S3) Close() { s.hc.CloseIdleConnections() }

func (s *S3) objectURL(key string, q url.Values) *url.URL {
	u, _ := url.Parse(s.cfg.Endpoint)
	esc := escapePath(key)
	if s.cfg.PathStyle {
		u.Path = "/" + s.cfg.Bucket + "/" + key
		u.RawPath = "/" + escapePath(s.cfg.Bucket) + "/" + esc
	} else {
		u.Host = s.cfg.Bucket + "." + u.Host
		u.Path = "/" + key
		u.RawPath = "/" + esc
	}
	if q != nil {
		u.RawQuery = canonicalQuery(q)
	}
	return u
}

// escapePath is the SigV4 URI encoding of an object key: every byte except
// unreserved characters and "/" is percent-encoded.
func escapePath(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.' || c == '~' || c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func canonicalQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vs := append([]string(nil), q[k]...)
		sort.Strings(vs)
		for _, v := range vs {
			parts = append(parts, escapeQuery(k)+"="+escapeQuery(v))
		}
	}
	return strings.Join(parts, "&")
}

func escapeQuery(s string) string { return strings.ReplaceAll(escapePath(s), "/", "%2F") }

func hashHex(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func hmacSHA(key []byte, s string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(s))
	return m.Sum(nil)
}

// sign adds the SigV4 headers to req for a payload whose SHA-256 is payloadHash.
func (s *S3) sign(req *http.Request, payloadHash string) {
	t := s.now().UTC()
	amzDate := t.Format("20060102T150405Z")
	day := t.Format("20060102")
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("Host", req.URL.Host)
	signed := []string{"host", "x-amz-content-sha256", "x-amz-date"}
	var canonHeaders strings.Builder
	for _, h := range signed {
		v := req.URL.Host
		if h != "host" {
			v = req.Header.Get(h)
		}
		canonHeaders.WriteString(h + ":" + strings.TrimSpace(v) + "\n")
	}
	path := req.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	canon := strings.Join([]string{req.Method, path, req.URL.RawQuery, canonHeaders.String(), strings.Join(signed, ";"), payloadHash}, "\n")
	scope := day + "/" + s.cfg.Region + "/s3/aws4_request"
	toSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + hashHex([]byte(canon))
	k := hmacSHA([]byte("AWS4"+s.cfg.SecretKey), day)
	k = hmacSHA(k, s.cfg.Region)
	k = hmacSHA(k, "s3")
	k = hmacSHA(k, "aws4_request")
	sig := hex.EncodeToString(hmacSHA(k, toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.cfg.AccessKey+"/"+scope+", SignedHeaders="+strings.Join(signed, ";")+", Signature="+sig)
}

// do sends a signed request with body (nil for none) and returns the response for
// a 2xx status; anything else is an ErrS3 with the code only.
func (s *S3) do(ctx context.Context, op, method string, u *url.URL, body []byte) (*http.Response, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rdr)
	if err != nil {
		return nil, err
	}
	req.URL = u
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	s.sign(req, hashHex(body))
	resp, err := s.hc.Do(req)
	if err != nil {
		return nil, &NetError{Op: op, Cause: err}
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	var e struct {
		Code string `xml:"Code"`
	}
	_ = xml.Unmarshal(b, &e)
	code := cleanCode(e.Code)
	if code == "" {
		code = "no error code"
	}
	return nil, &StatusError{Op: op, Status: resp.StatusCode, Code: code}
}

func cleanCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return b.String()
}

// NetError is an ErrS3 whose request got no answer. Its text can name hosts and addresses;
// Cause lets a caller say what happened without them.
type NetError struct {
	Op    string
	Cause error
}

func (e *NetError) Error() string { return fmt.Sprintf("%s: %s: %s", ErrS3, e.Op, netText(e.Cause)) }

// Is makes a NetError an ErrS3.
func (e *NetError) Is(target error) bool { return target == ErrS3 }

// netText is a short description of a transport error with no URL in it (the URL
// names the bucket and key, which are not secret, but keep the text short).
func netText(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	s := err.Error()
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}

// PutObject uploads a small object in one request (at most 5 MiB).
func (s *S3) PutObject(ctx context.Context, key string, body []byte) error {
	if len(body) > 5<<20 {
		return errors.New("s3: PutObject is for objects up to 5 MiB")
	}
	resp, err := s.do(ctx, "put object", http.MethodPut, s.objectURL(key, nil), body)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// DeleteObject removes an object (a missing one is not an error, as in S3).
func (s *S3) DeleteObject(ctx context.Context, key string) error {
	resp, err := s.do(ctx, "delete object", http.MethodDelete, s.objectURL(key, nil), nil)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

// HeadObject reports whether an object exists: 200 is found, 404 is not found, and
// anything else (a 403, a 500, a network error) is an error, so a broken network never
// reads as "gone".
func (s *S3) HeadObject(ctx context.Context, key string) (bool, error) {
	resp, err := s.do(ctx, "head object", http.MethodHead, s.objectURL(key, nil), nil)
	if err != nil {
		var se *StatusError
		if errors.As(err, &se) && se.Status == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	resp.Body.Close()
	return true, nil
}

// GetObject streams an object. The caller closes the body.
func (s *S3) GetObject(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	resp, err := s.do(ctx, "get object", http.MethodGet, s.objectURL(key, nil), nil)
	if err != nil {
		return nil, 0, err
	}
	return resp.Body, resp.ContentLength, nil
}

func (s *S3) createMultipart(ctx context.Context, key string) (string, error) {
	resp, err := s.do(ctx, "create multipart upload", http.MethodPost, s.objectURL(key, url.Values{"uploads": {""}}), nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var r struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&r); err != nil || r.UploadID == "" {
		return "", fmt.Errorf("%w: create multipart upload: no upload id in the reply", ErrS3)
	}
	return r.UploadID, nil
}

// PartTimeout bounds one part's upload: an 8 MiB body that cannot be written in this
// time (a stalled connection) fails the upload instead of holding the job.
const PartTimeout = 5 * time.Minute

func (s *S3) uploadPart(ctx context.Context, key, id string, n int, body []byte) (string, error) {
	q := url.Values{"partNumber": {strconv.Itoa(n)}, "uploadId": {id}}
	ctx, cancel := context.WithTimeout(ctx, PartTimeout)
	defer cancel()
	resp, err := s.do(ctx, "upload part", http.MethodPut, s.objectURL(key, q), body)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	etag := resp.Header.Get("ETag")
	if etag == "" {
		return "", fmt.Errorf("%w: upload part: no ETag in the reply", ErrS3)
	}
	return etag, nil
}

type completePart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

func (s *S3) complete(ctx context.Context, key, id string, parts []completePart) error {
	body, err := xml.Marshal(struct {
		XMLName xml.Name       `xml:"CompleteMultipartUpload"`
		Parts   []completePart `xml:"Part"`
	}{Parts: parts})
	if err != nil {
		return err
	}
	resp, err := s.do(ctx, "complete multipart upload", http.MethodPost, s.objectURL(key, url.Values{"uploadId": {id}}), body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// S3 can answer 200 with an error document in the body.
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if bytes.Contains(b, []byte("<Error>")) {
		var e struct {
			Code string `xml:"Code"`
		}
		_ = xml.Unmarshal(b, &e)
		return fmt.Errorf("%w: complete multipart upload: %s", ErrS3, cleanCode(e.Code))
	}
	return nil
}

func (s *S3) abort(ctx context.Context, key, id string) {
	if resp, err := s.do(ctx, "abort multipart upload", http.MethodDelete, s.objectURL(key, url.Values{"uploadId": {id}}), nil); err == nil {
		resp.Body.Close()
	}
}

// AbortIncomplete aborts the multipart uploads under prefix that were never completed
// (a backup cut off by a restart leaves its parts stored, and billed, until then). It
// looks at the first 1,000 the bucket lists and returns how many it aborted. A bucket
// lifecycle rule (AbortIncompleteMultipartUpload) is the backstop (ADR 0015).
func (s *S3) AbortIncomplete(ctx context.Context, prefix string) (int, error) {
	if prefix == "" {
		return 0, errors.New("s3: AbortIncomplete needs a prefix")
	}
	resp, err := s.do(ctx, "list multipart uploads", http.MethodGet, s.objectURL("", url.Values{"uploads": {""}, "prefix": {prefix}}), nil)
	if err != nil {
		return 0, err
	}
	var r struct {
		Uploads []struct {
			Key      string `xml:"Key"`
			UploadID string `xml:"UploadId"`
		} `xml:"Upload"`
	}
	err = xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r)
	resp.Body.Close()
	if err != nil {
		return 0, fmt.Errorf("%w: list multipart uploads: the reply could not be read", ErrS3)
	}
	n := 0
	for _, u := range r.Uploads {
		if !strings.HasPrefix(u.Key, prefix) || u.UploadID == "" {
			continue
		}
		s.abort(ctx, u.Key, u.UploadID)
		n++
	}
	return n, nil
}

// PartSize is the multipart part size: one part is in memory at a time (ADR 0015,
// the 8 MiB buffer bound).
const PartSize = 8 << 20

// A copy expected above LargeFrom is sent in LargePartSize parts, so that the 10,000 parts
// an upload may have reach 160 GB instead of 80 (plan 0042). All parts of one upload have
// the same size: some services require that.
const (
	LargeFrom     = 70 << 30
	LargePartSize = 16 << 20
	maxParts      = 10000
	// MaxCopy is the largest copy an S3 target takes (as stored, after compression).
	MaxCopy = maxParts * LargePartSize
)

// SizeWarning is what to say before the start of a copy of raw bytes that may not get
// smaller (a volume); "" below the limit. It is a warning, never a refusal.
func SizeWarning(raw int64) string {
	if raw <= MaxCopy {
		return ""
	}
	return "An S3 target takes up to 160 GB per copy. This one is larger before compression and fails if it does not get small enough."
}

// Expect sets the part size of the uploads that follow from the size one is expected to
// have. A target that is not S3 has no parts and is left alone.
func Expect(t Target, estimate int64) {
	if s, ok := t.(*S3); ok && estimate > LargeFrom {
		s.partSize = LargePartSize
	}
}

// Upload is a multipart upload as an io.WriteCloser: it buffers one part, sends it
// when full, and completes on Close. Abort cancels it.
type Upload struct {
	s     *S3
	ctx   context.Context
	key   string
	id    string
	buf   []byte
	parts []completePart
	size  int64
	err   error
}

// NewUpload starts a multipart upload of key.
func (s *S3) NewUpload(ctx context.Context, key string) (ObjectWriter, error) {
	id, err := s.createMultipart(ctx, key)
	if err != nil {
		return nil, err
	}
	return &Upload{s: s, ctx: ctx, key: key, id: id, buf: make([]byte, 0, max(s.partSize, PartSize))}, nil
}

// Write implements io.Writer.
func (u *Upload) Write(p []byte) (int, error) {
	if u.err != nil {
		return 0, u.err
	}
	total := len(p)
	for len(p) > 0 {
		take := min(cap(u.buf)-len(u.buf), len(p))
		u.buf = append(u.buf, p[:take]...)
		p = p[take:]
		if len(u.buf) == cap(u.buf) {
			if err := u.send(); err != nil {
				return total - len(p), err
			}
		}
	}
	return total, nil
}

func (u *Upload) send() error {
	n := len(u.parts) + 1
	if n > maxParts {
		u.err = fmt.Errorf("s3: the backup is larger than 10,000 parts (%d GB)", int64(cap(u.buf))*maxParts/1_000_000_000)
		return u.err
	}
	etag, err := u.s.uploadPart(u.ctx, u.key, u.id, n, u.buf)
	if err != nil {
		u.err = err
		return err
	}
	u.parts = append(u.parts, completePart{PartNumber: n, ETag: etag})
	u.size += int64(len(u.buf))
	u.buf = u.buf[:0]
	return nil
}

// Close sends the last part and completes the upload.
func (u *Upload) Close() error {
	if u.err != nil {
		return u.err
	}
	if len(u.buf) > 0 || len(u.parts) == 0 {
		if err := u.send(); err != nil {
			return err
		}
	}
	if err := u.s.complete(u.ctx, u.key, u.id, u.parts); err != nil {
		u.err = err
		return err
	}
	u.err = errors.New("s3: upload already completed")
	return nil
}

// Size is the number of bytes sent so far.
func (u *Upload) Size() int64 { return u.size }

// Abort cancels the upload (best effort; bounded by its own short context).
func (u *Upload) Abort() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(u.ctx), 30*time.Second)
	defer cancel()
	u.s.abort(ctx, u.key, u.id)
}
