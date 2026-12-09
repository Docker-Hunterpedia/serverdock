package relset

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Server serves a Set the way GitHub lays a release out (/download/vX.Y.Z/NAME and /latest/download/NAME) on a loopback
// port. install.sh and `serverdock upgrade` are pointed at it with --base-url (the code allows plain http to
// loopback only). A scenario can make one served file wrong, to see the tampered file refused.
type Server struct {
	set *Set
	ln  net.Listener
	srv *http.Server

	mu     sync.Mutex
	latest string
	tamper map[string]bool // "version/name" -> serve with one byte changed
	hits   []string        // "version/name" of every request, in order
}

// NewServer starts serving set on 127.0.0.1 at a free port.
func NewServer(set *Set, latest string) (*Server, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{set: set, ln: ln, latest: latest, tamper: map[string]bool{}}
	s.srv = &http.Server{Handler: http.HandlerFunc(s.serve)}
	go func() { _ = s.srv.Serve(ln) }()
	return s, nil
}

// URL is what --base-url takes.
func (s *Server) URL() string { return "http://" + s.ln.Addr().String() }

// Close stops the server.
func (s *Server) Close() { _ = s.srv.Close() }

// SetLatest says which version /latest/download/ answers with.
func (s *Server) SetLatest(version string) {
	s.mu.Lock()
	s.latest = version
	s.mu.Unlock()
}

// Tamper makes the file name of a version come out with one byte changed (same length), or stops that.
func (s *Server) Tamper(version, name string, on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on {
		s.tamper[version+"/"+name] = true
	} else {
		delete(s.tamper, version+"/"+name)
	}
}

// Hits returns the "version/name" of every request so far.
func (s *Server) Hits() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hits...)
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	p := path.Clean(r.URL.Path)
	var version, name string
	switch {
	case strings.HasPrefix(p, "/download/v"):
		rest := strings.TrimPrefix(p, "/download/v")
		i := strings.Index(rest, "/")
		if i < 0 {
			http.NotFound(w, r)
			return
		}
		version, name = rest[:i], rest[i+1:]
	case strings.HasPrefix(p, "/latest/download/"):
		s.mu.Lock()
		version = s.latest
		s.mu.Unlock()
		name = strings.TrimPrefix(p, "/latest/download/")
	default:
		http.NotFound(w, r)
		return
	}
	if name == "" || strings.ContainsAny(name, "/\\") || strings.Contains(version, "/") || strings.Contains(version, "..") {
		http.NotFound(w, r)
		return
	}
	file := filepath.Join(s.set.ArtifactDir(version), name)
	f, err := os.Open(file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	s.hits = append(s.hits, version+"/"+name)
	bad := s.tamper[version+"/"+name]
	s.mu.Unlock()
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	if !bad {
		_, _ = io.Copy(w, f)
		return
	}
	// One byte changed in the middle: the length stays, the hash and the signature do not match.
	mid := st.Size() / 2
	if _, err := io.CopyN(w, f, mid); err != nil {
		return
	}
	var b [1]byte
	if _, err := f.Read(b[:]); err != nil {
		return
	}
	b[0] ^= 0x01
	_, _ = w.Write(b[:])
	_, _ = io.Copy(w, f)
}

// String is for logs.
func (s *Server) String() string { return fmt.Sprintf("release server %s", s.URL()) }
