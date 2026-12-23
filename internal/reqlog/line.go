// Package reqlog is the request log of an app (plan 0040, section B): one JSON line per
// request, in DATA/requests/<service>/ on the server that serves the app. The agent writes
// and reads it; the hub only asks. No goroutine and no timer: the request that fills a
// buffer writes it. The worker agent does not link it.
package reqlog

import (
	"strconv"
	"unicode/utf8"
)

// MaxLine bounds one line, its newline included.
const MaxLine = 1 << 10

// The bounds of the texts of a line, in bytes of their JSON form.
const (
	maxDomain = 256
	maxAgent  = 300
	maxShort  = 48
	pathRoom  = 64 // what the user agent leaves at least
)

// Entry is one line. The keys are short because every byte is kept for days.
type Entry struct {
	Time      int64  `json:"t"` // unix milliseconds, when the request ended
	ID        string `json:"id"`
	Method    string `json:"m"`
	Domain    string `json:"d,omitempty"` // as configured, never the Host header
	Port      int    `json:"port,omitempty"`
	Status    int    `json:"s"`
	Aborted   bool   `json:"a,omitempty"`
	Millis    int64  `json:"ms"`
	Bytes     int64  `json:"b"`
	Address   string `json:"ip,omitempty"` // an address, or a /24 or /48
	Via       string `json:"via"`
	Country   string `json:"cc,omitempty"`  // from the country file
	CFCountry string `json:"cfc,omitempty"` // as Cloudflare says it
	Ray       string `json:"ray,omitempty"`
	Decision  string `json:"g,omitempty"`
	Rule      int64  `json:"r,omitempty"`
	Agent     string `json:"ua,omitempty"`
	Path      string `json:"p"`
}

// AppendLine appends e as one JSON line of at most MaxLine bytes. The path comes last and
// takes what room is left. Its texts have been cleaned by the caller; anything a JSON string
// may not hold is escaped all the same, and so are <, > and &, so that a line never grows
// when it is encoded again.
func (e *Entry) AppendLine(b []byte) []byte {
	start := len(b)
	b = append(b, `{"t":`...)
	b = strconv.AppendInt(b, e.Time, 10)
	b = appendText(append(b, `,"id":`...), e.ID, maxShort)
	b = appendText(append(b, `,"m":`...), e.Method, maxShort/2)
	if e.Domain != "" {
		b = appendText(append(b, `,"d":`...), e.Domain, maxDomain)
	}
	if e.Port != 0 {
		b = strconv.AppendInt(append(b, `,"port":`...), int64(e.Port), 10)
	}
	b = strconv.AppendInt(append(b, `,"s":`...), int64(e.Status), 10)
	if e.Aborted {
		b = append(b, `,"a":true`...)
	}
	b = strconv.AppendInt(append(b, `,"ms":`...), e.Millis, 10)
	b = strconv.AppendInt(append(b, `,"b":`...), e.Bytes, 10)
	for _, f := range [...]struct{ key, v string }{
		{`,"ip":`, e.Address}, {`,"via":`, e.Via}, {`,"cc":`, e.Country}, {`,"cfc":`, e.CFCountry}, {`,"ray":`, e.Ray}, {`,"g":`, e.Decision},
	} {
		if f.v != "" || f.key == `,"via":` {
			b = appendText(append(b, f.key...), f.v, maxShort)
		}
	}
	if e.Rule != 0 {
		b = strconv.AppendInt(append(b, `,"r":`...), e.Rule, 10)
	}
	if e.Agent != "" {
		b = appendText(append(b, `,"ua":`...), e.Agent, min(maxAgent, MaxLine-(len(b)-start)-pathRoom))
	}
	b = append(b, `,"p":`...)
	b = appendText(b, e.Path, MaxLine-(len(b)-start)-len("}\n"))
	return append(b, '}', '\n')
}

// appendText appends s as a JSON string of at most max bytes, quotes included, cut between
// runes.
func appendText(b []byte, s string, max int) []byte {
	const hex = "0123456789abcdef"
	start := len(b)
	b = append(b, '"')
	for _, r := range s {
		n := len(b)
		switch {
		case r == '"' || r == '\\':
			b = append(b, '\\', byte(r))
		case r < 0x20 || r == '<' || r == '>' || r == '&' || r == 0x2028 || r == 0x2029:
			b = append(b, '\\', 'u', hex[r>>12&15], hex[r>>8&15], hex[r>>4&15], hex[r&15])
		default:
			b = utf8.AppendRune(b, r)
		}
		if len(b)-start+1 > max {
			b = b[:n]
			break
		}
	}
	return append(b, '"')
}
