package proxy

import (
	"errors"
	"net/http"
	"net/netip"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/domains"
	"github.com/Docker-Hunterpedia/serverdock/internal/edgepolicy"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// The request ID and the request log (plan 0040, track 40-B).

// The store of the request logs: none until an app logs or somebody reads. As with the
// tables, one per process.
var (
	logStore atomic.Pointer[reqlog.Store]
	logMB    atomic.Int64
)

// RequestLogs is the store of the request logs below the data directory.
func RequestLogs(data string) *reqlog.Store {
	dir := filepath.Join(data, reqlog.Dir)
	for {
		old := logStore.Load()
		if old != nil && old.Root() == dir {
			return old
		}
		s := reqlog.New(dir)
		s.SetMax(int(logMB.Load()))
		if logStore.CompareAndSwap(old, s) {
			return s
		}
	}
}

// CloseRequestLogs writes out what is buffered, within a bound, at a normal stop.
func CloseRequestLogs() {
	if s := logStore.Swap(nil); s != nil {
		s.Close()
	}
}

// logPolicy tells the store what a new or removed policy says about the log. It does no disk
// work.
func logPolicy(data string, service int64, p *edgepolicy.Policy) {
	if service == 0 {
		mb := 0
		if p != nil {
			mb = p.LogMB
		}
		logMB.Store(int64(mb))
		if s := logStore.Load(); s != nil {
			s.SetMax(mb)
		}
		return
	}
	if p != nil && p.Log != nil {
		RequestLogs(data).Configure(service, true, p.Log.Days)
	} else if s := logStore.Load(); s != nil {
		s.Configure(service, false, 0)
	}
}

// requestRecord sees one request of an app to its end. It comes from a pool.
type requestRecord struct {
	http.ResponseWriter
	p     *appPolicy
	r     *http.Request
	visit Visit

	idKey string
	idVal []string

	status int // 0: nothing written yet
	bytes  int64

	// For the log line; start is zero when the app keeps none.
	start    time.Time
	id       string
	host     string
	port     int
	decision string
	rule     int64
	refused  bool
	country  string
}

var (
	recorders = sync.Pool{New: func() any { return new(requestRecord) }}
	logLines  = sync.Pool{New: func() any { b := make([]byte, 0, reqlog.MaxLine); return &b }}
)

// record starts the record of a request; nil: nothing to see to the end.
func (p *appPolicy) record(w http.ResponseWriter, r *http.Request, visit Visit) appResponse {
	o := p.own
	if o == nil || o.RequestID == "" && o.Log == nil && o.Headers == nil {
		return nil
	}
	rec := recorders.Get().(*requestRecord)
	rec.ResponseWriter, rec.p, rec.r, rec.visit = w, p, r, visit
	key := idHeader(o.RequestID)
	if key == "" && o.Log == nil {
		return rec
	}
	now := time.Now()
	id := newRequestID(now)
	if key != "" {
		rec.idKey, rec.idVal = key, []string{id}
		setRequestID(key, r, w, rec.idVal)
	}
	if o.Log != nil {
		rec.start, rec.id = now, id
		rec.host, rec.port = configuredName(r, p.service)
	}
	return rec
}

// configuredName is the name or public port the request came to, as configured: never the
// Host header as it was sent.
func configuredName(r *http.Request, service int64) (host string, port int) {
	if r.TLS == nil {
		if port := localPort(r); port != 0 {
			if t := table.Load(); t != nil {
				if e, ok := (*t)[port]; ok && e.guard == service {
					return "", port
				}
			}
		}
	}
	key, ok := domains.NormaliseHost(r.Host)
	t := hosts.Load()
	if !ok || t == nil {
		return "", 0
	}
	if _, exact := t.apps[key]; exact {
		return key, 0
	}
	for base := range t.wild {
		if n := len(key) - len(base); n > 1 && key[n-1] == '.' && key[n:] == base {
			return "*." + base, 0
		}
	}
	return "", 0
}

// noteDecision is how the guard says what it did with a request, for the log. refused: the
// guard answered in the app's place.
func noteDecision(w http.ResponseWriter, decision string, rule int64, refused bool) {
	if rec, ok := w.(*requestRecord); ok {
		rec.decision, rec.rule, rec.refused = decision, rule, rec.refused || refused
	}
}

// noteLookedUpCountry is how the country that the guard looked up reaches the log.
func noteLookedUpCountry(w http.ResponseWriter, country string) {
	if rec, ok := w.(*requestRecord); ok {
		rec.country = country
	}
}

// Unwrap keeps Flush, Hijack and the deadlines of the writer below.
func (rec *requestRecord) Unwrap() http.ResponseWriter { return rec.ResponseWriter }

// WriteHeader notes the status and puts our headers on the response that starts.
func (rec *requestRecord) WriteHeader(code int) {
	if rec.status == 0 && (code >= 200 || code == http.StatusSwitchingProtocols) {
		rec.status = code
		h := rec.ResponseWriter.Header()
		if rec.idKey != "" {
			h[rec.idKey] = rec.idVal // over a value the app sent back
		}
		if rec.p.own.Headers != nil {
			rec.p.setHeaders(h, rec.r)
		}
	}
	rec.ResponseWriter.WriteHeader(code)
}

func (rec *requestRecord) Write(b []byte) (int, error) {
	if rec.status == 0 {
		rec.WriteHeader(http.StatusOK)
	}
	n, err := rec.ResponseWriter.Write(b)
	rec.bytes += int64(n)
	return n, err
}

// after writes the line. err is what the next handler returned: Caddy writes its status
// after us (a dead or slow app is a 502 or 504, a visitor who left a 499). finished is
// false when it panicked, which is a response cut midway; the panic goes on.
func (rec *requestRecord) after(err error, finished bool) {
	defer func() {
		*rec = requestRecord{}
		recorders.Put(rec)
	}()
	if rec.start.IsZero() {
		return
	}
	s, l := logStore.Load(), rec.p.own.Log
	if s == nil {
		return
	}
	status, wrote := rec.status, rec.status != 0
	if !wrote && finished {
		status = http.StatusOK
		if err != nil {
			status = http.StatusInternalServerError
			var he caddyhttp.HandlerError
			if errors.As(err, &he) && he.StatusCode != 0 {
				status = he.StatusCode
			}
		}
	}
	kind := reqlog.OK
	switch {
	case rec.refused:
		kind = reqlog.Refused
	case status >= 400 || !finished:
		kind = reqlog.Error
	}
	// The policy of a request that ends late is the one it started with: the store drops the
	// line of an app that no longer logs.
	if kind == reqlog.OK && l.Mode != edgepolicy.LogAll || !s.Admit(rec.p.service, kind, l.Sample) {
		return
	}
	now := time.Now()
	e := reqlog.Entry{
		Time: now.UnixMilli(), ID: rec.id, Method: agent.CleanText(rec.r.Method, 16), Domain: rec.host, Port: rec.port,
		Status: status, Aborted: !finished, Millis: now.Sub(rec.start).Milliseconds(), Bytes: rec.bytes,
		Address: logAddress(rec.visit.Addr, l.Address), Via: viaName(rec.visit.Via),
		Decision: rec.decision, Rule: rec.rule,
		Agent: edgepolicy.VisitorText(rec.r.Header.Get("User-Agent")),
		Ray:   rec.visit.Facts.Ray,
		Path:  reqlog.HidePath(rec.r.URL.EscapedPath(), l.Hide, l.ShowUUIDs),
	}
	if l.Country {
		e.Country, e.CFCountry = rec.country, rec.visit.Facts.Country
	}
	buf := logLines.Get().(*[]byte)
	*buf = e.AppendLine((*buf)[:0])
	job := s.Append(rec.p.service, *buf)
	logLines.Put(buf)
	if job != nil {
		// This request writes the buffer. Its visitor does not wait for the disk.
		if wrote && finished && err == nil {
			_ = http.NewResponseController(rec.ResponseWriter).Flush()
		}
		job.Write()
	}
}

// logAddress is the visitor's address as the app's setting keeps it.
func logAddress(a netip.Addr, how string) string {
	if !a.IsValid() || how == edgepolicy.AddressNone {
		return ""
	}
	if how != edgepolicy.AddressShort {
		return a.String()
	}
	bits := 24
	if a.Is6() {
		bits = 48
	}
	return netip.PrefixFrom(a, bits).Masked().String()
}

func viaName(v Via) string {
	switch v {
	case ViaDirect:
		return "direct"
	case ViaCloudflare:
		return "cloudflare"
	case ViaTunnel:
		return "tunnel"
	case ViaUndeclared:
		return "undeclared"
	case ViaProxy:
		return "proxy"
	}
	return "unknown"
}
