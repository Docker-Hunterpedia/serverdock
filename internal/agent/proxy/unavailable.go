package proxy

import (
	"bytes"
	"errors"
	"html/template"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"

	"github.com/Docker-Hunterpedia/serverdock/internal/proxyspec"
)

// The page a visitor sees while an app is not there (plan 0075): maintenance, a deploy, no
// running container, or a container that does not answer. A page that a person opened in a
// browser reloads by itself, with a way to stop it; everything else is answered as before.

// waitPath is the proxy's own page behind "Stop reloading". No app receives it.
const waitPath = probePrefix + "wait"

// away is what ServerDock's own page says: why the app is not there, and when to ask again.
type away struct {
	title, text   string
	from, seconds int // the delay of a reload is drawn from from..from+seconds-1
}

var (
	awayMaintenance = away{title: "Down for maintenance", from: 30, seconds: 61}
	awayDeploying   = away{"Back in a moment", "This app is being updated.", 20, 16}
	awayNotRunning  = away{"Not available", "This app is not running at the moment.", 30, 61}
	awayNoAnswer    = away{"Not available", "This app is not answering right now.", 30, 61}
)

func (a away) delay() int { return a.from + rand.IntN(a.seconds) }

// wantsPage separates a browser, which gets a page, from everything else, which gets text.
func wantsPage(r *http.Request) bool { return strings.Contains(r.Header.Get("Accept"), "text/html") }

// reloads reports whether the page may reload by itself: only when the browser says that a
// person's window opened it with GET. JavaScript cannot set Sec-Fetch-*, a browser does not
// send them over plain HTTP, and anything missing, doubled or unknown means no.
func reloads(r *http.Request) bool {
	one := func(name string) string {
		if v := r.Header[name]; len(v) == 1 {
			return v[0]
		}
		return ""
	}
	return r.Method == http.MethodGet && one("Sec-Fetch-Mode") == "navigate" && one("Sec-Fetch-Dest") == "document" &&
		strings.Contains(one("Accept"), "text/html") && len(r.Header["Upgrade"]) == 0 && len(r.Header["Sec-Purpose"]) == 0
}

// The words of a page that does not reload.
const (
	tryAgain = "Reload this page to try again."
	formSent = "What you sent may not have arrived. Go back in your browser: your text is often still there. Then try again."
)

// ownPage is the frame of the unavailable and the waiting page. Only Title and Text differ
// between the cases; an app's own words would replace those and nothing else.
type ownPage struct {
	Title, Text, Note string
	Reload            int    // seconds until the page reloads, 0: never
	Stop              string // the path "Stop reloading" comes back to
	Again             string // the waiting page: where "Try again" leads
}

var pageTemplate = sync.OnceValue(func() *template.Template {
	return template.Must(template.New("away").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="robots" content="noindex">
{{- if .Reload}}<meta http-equiv="refresh" content="{{.Reload}}">{{end -}}
<title>{{.Title}}</title><style>:root{color-scheme:light dark;background:Canvas;color:CanvasText}body{margin:0;min-height:100vh;display:grid;grid-template-columns:minmax(0,1fr);place-items:center;font:1.125rem/1.6 system-ui,sans-serif;overflow-wrap:anywhere}main{box-sizing:border-box;width:100%;max-width:34rem;padding:2rem}h1{font-size:1.5rem;line-height:1.3;margin:0 0 .5rem}p{margin:0}.text{white-space:pre-line}.note{margin-top:1rem}.stop{margin-top:.25rem}.again{margin-top:.75rem}a{display:inline-block;padding:.5rem 0}</style></head><body><main><h1>{{.Title}}</h1>
{{- with .Text}}<p class="text" dir="auto">{{.}}</p>{{end}}
{{- with .Note}}<p class="note">{{.}}</p>{{end}}
{{- if .Stop}}<p class="stop"><a href="` + waitPath + `?to={{.Stop}}">Stop reloading</a></p>{{end}}
{{- with .Again}}<p class="again"><a href="{{.}}">Try again</a></p>{{end -}}
</main></body></html>`))
})

// writeOwnPage writes one of ServerDock's pages.
func writeOwnPage(w http.ResponseWriter, status int, page ownPage) {
	var b bytes.Buffer
	_ = pageTemplate().Execute(&b, page) // a fixed template and strings: it cannot fail
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Robots-Tag", "noindex")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// writeUnavailable answers in the app's place: a page for a browser, plain (the text of
// earlier versions) for everything else. message, when set, replaces the page's words.
func writeUnavailable(w http.ResponseWriter, r *http.Request, a away, status int, message, retryAfter string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	if retryAfter != "" {
		h.Set("Retry-After", retryAfter)
	}
	if !wantsPage(r) {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(message))
		return
	}
	page := ownPage{Title: a.title, Text: a.text, Note: tryAgain}
	if message != "" && a == awayMaintenance {
		page.Text = strings.TrimSuffix(message, "\n")
	}
	switch {
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		page.Note = formSent
	case reloads(r):
		page.Reload, page.Stop = a.delay(), returnTo(r)
		page.Note = "This page reloads by itself in about a minute."
		if a == awayDeploying {
			page.Note = "This page reloads by itself in about half a minute."
		}
		// Every delay is shorter than the proxy keeps an idle connection: without this an
		// open tab would never let go of its own.
		h.Set("Connection", "close")
	}
	writeOwnPage(w, status, page)
}

// writeNoApp answers an entry that has no app behind it: the two pages ServerDock knows get
// their page in a browser, any other fixed answer stays as it is.
func writeNoApp(w http.ResponseWriter, r *http.Request, status int, body []byte, retryAfter string) {
	var a away
	switch string(body) {
	case proxyspec.BodyMaintenance:
		a = awayDeploying
	case proxyspec.BodyNotRunning:
		a = awayNotRunning
	default:
		writePage(w, status, body, retryAfter)
		return
	}
	if !wantsPage(r) {
		writePage(w, status, body, retryAfter) // as before, to the byte
		return
	}
	writeUnavailable(w, r, a, status, "", retryAfter)
}

// readAgain stands on the waiting page when the entry alone cannot tell why the app is away.
const readAgain = "Use Back to read the message again."

// waitText is what the waiting page says under its heading: the words of the page the entry
// answers with, from the same source as there. A running app that does not answer, or a site
// whose files are gone, cannot be told from the entry, and asking is not the waiting page's job.
func waitText(rules *siteRules, upstream string, site bool, body []byte) string {
	switch {
	case rules != nil && rules.maintenance:
		return rules.maintenanceText()
	case upstream == "" && !site && string(body) == proxyspec.BodyMaintenance:
		return awayDeploying.text
	case upstream == "" && !site && string(body) == proxyspec.BodyNotRunning:
		return awayNotRunning.text
	}
	return readAgain
}

// serveWait answers waitPath and reports whether it did: the page with no reload on it, which
// says text. "to" counts only when this site or the visitor asked (as for the browser check):
// another site's link would otherwise choose where "Try again" leads.
func serveWait(w http.ResponseWriter, r *http.Request, text string) bool {
	if r.URL.EscapedPath() != waitPath {
		return false
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writePage(w, http.StatusMethodNotAllowed, []byte("method not allowed\n"), "")
		return true
	}
	to := r.URL.Query().Get("to")
	if !safePath(to) || !ownNavigation(r) {
		to = "/"
	}
	writeOwnPage(w, http.StatusOK, ownPage{Title: "This page does not reload by itself", Text: text, Again: to})
	return true
}

// sent notes whether an answer has started.
type sent struct {
	http.ResponseWriter
	started bool
}

// Unwrap keeps Flush, Hijack and the deadlines of the writer below.
func (s *sent) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *sent) WriteHeader(code int) {
	s.started = s.started || code >= 200 || code == http.StatusSwitchingProtocols
	s.ResponseWriter.WriteHeader(code)
}

func (s *sent) Write(b []byte) (int, error) {
	s.started = true
	return s.ResponseWriter.Write(b)
}

// serveUpstream hands the request to the reverse_proxy. When that fails before an answer
// started, a browser gets a page with the same status instead of Caddy's empty one; an answer
// of the app itself, whatever its status, passes. The log line names the
// app by its configured name (guard is its entry's): nothing of the request is logged.
func serveUpstream(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler, guard int64) error {
	if !wantsPage(r) {
		return next.ServeHTTP(w, r)
	}
	s := &sent{ResponseWriter: w}
	err := next.ServeHTTP(s, r)
	var he caddyhttp.HandlerError
	if s.started || !errors.As(err, &he) || he.StatusCode != http.StatusBadGateway && he.StatusCode != http.StatusGatewayTimeout {
		return err
	}
	writeUnavailable(w, r, awayNoAnswer, he.StatusCode, "", "")
	name, port := configuredName(r, guard)
	if name == "" {
		name = ":" + strconv.Itoa(port)
	}
	logNoAnswer(he.StatusCode, name, he.Err)
	return nil
}

// logNoAnswer is the one line of such a request: Caddy's own would not be written, since the
// error is answered here. reason is what the connection to the container came to, such as
// "connection refused": whoever looks for the cause needs it, and the visitor never sees it.
var logNoAnswer = func(status int, app string, reason error) {
	caddy.Log().Named("serverdock_app").Error("the app did not answer", zap.Int("status", status), zap.String("app", app), zap.Error(reason))
}
