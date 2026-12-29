package hostjob

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostbase"
)

// The parsers of other programs' output, each with a fuzz target. What they read is hostile:
// every text is cleaned and cut here, and a value that is used again is checked against a
// narrow shape.

// maxName bounds a name or a description that came from another program.
const maxName = 200

// Clean is one line of another program's text as it may be shown: no escape sequences,
// control characters or invisible formatting, no credentials in an address, at most n bytes.
// A line break or a carriage return becomes a space, so nothing hides what stood before it.
func Clean(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\r' || r == '\n' || r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case r != 0x1b && unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
	return cut(hostbase.CleanLine(s), n)
}

// ParseUnitList reads `systemctl list-units --plain --no-legend`: the names of the services
// and timers, at most max of them.
func ParseUnitList(lines []string, max int) (names []string, more bool) {
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) > 1 && (f[0] == "●" || f[0] == "*" || f[0] == "×") {
			f = f[1:]
		}
		if len(f) == 0 || !ValidUnit(f[0]) {
			continue
		}
		if len(names) == max {
			return names, true
		}
		names = append(names, f[0])
	}
	return names, false
}

// ShowProperties is what ParseShow reads, as the value of --property.
const ShowProperties = "Id,Names,Description,LoadState,ActiveState,SubState,UnitFileState,FragmentPath,RequiredBy,BoundBy,ConsistsOf,RequisiteOf"

// ParseShow reads `systemctl show` of one or more units: blocks of Key=Value lines, one
// empty line between two units. A block without a valid Id is left out.
func ParseShow(lines []string) []Unit {
	var out []Unit
	var u Unit
	end := func() {
		if UnitLike(u.ID) {
			// Without --description, systemd-run makes the command line the description, and a
			// command line can hold a password.
			if u.FileState == "transient" || strings.HasPrefix(u.Fragment, "/run/systemd/transient/") {
				u.Description = "Started by hand with systemd-run"
			}
			out = append(out, u)
		}
		u = Unit{}
	}
	names := func(v string) []string {
		var n []string
		for _, f := range strings.Fields(v) {
			// Past the bound of the walk over holders, which then refuses.
			if len(f) <= maxName && len(n) <= MaxHolders {
				n = append(n, f)
			}
		}
		return n
	}
	for _, l := range lines {
		if l == "" {
			end()
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		switch k {
		case "Id":
			u.ID = v
		case "Names":
			u.Names = names(v)
		case "Description":
			u.Description = Clean(v, maxName)
		case "LoadState":
			u.Load = Clean(v, 32)
		case "ActiveState":
			u.Active = Clean(v, 32)
		case "SubState":
			u.Sub = Clean(v, 32)
		case "UnitFileState":
			u.FileState = Clean(v, 32)
		case "FragmentPath":
			u.Fragment = v
		case "RequiredBy", "BoundBy", "ConsistsOf", "RequisiteOf":
			u.Holds = append(u.Holds, names(v)...)
		}
	}
	end()
	return out
}

// ParseZones reads `timedatectl list-timezones`.
func ParseZones(lines []string) []string {
	var out []string
	for _, l := range lines {
		if z := strings.TrimSpace(l); ValidZone(z) && len(out) < 1000 {
			out = append(out, z)
		}
	}
	return out
}

// Swap is one line of /proc/swaps.
type Swap struct {
	Path string
	// Size and Used are in bytes.
	Size, Used uint64
}

// ParseSwaps reads /proc/swaps.
func ParseSwaps(b []byte) []Swap {
	var out []Swap
	for i, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if i == 0 || len(f) < 4 || len(out) == 32 {
			continue
		}
		size, serr := strconv.ParseUint(f[2], 10, 50)
		used, uerr := strconv.ParseUint(f[3], 10, 50)
		if serr != nil || uerr != nil {
			continue
		}
		out = append(out, Swap{Path: f[0], Size: size << 10, Used: used << 10})
	}
	return out
}

// ParseMemInfo reads MemTotal and MemAvailable of /proc/meminfo, in bytes.
func ParseMemInfo(b []byte) (total, available uint64, ok bool) {
	var found int
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 || f[0] != "MemTotal:" && f[0] != "MemAvailable:" {
			continue
		}
		n, err := strconv.ParseUint(f[1], 10, 50)
		if err != nil {
			return 0, 0, false
		}
		if f[0] == "MemTotal:" {
			total, found = n<<10, found|1
		} else {
			available, found = n<<10, found|2
		}
	}
	return total, available, found == 3
}

var aptLine = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^([A-Za-z0-9_:.+/-]+) "(.*)";$`) })

// AptConfig is the part of `apt-config dump` that says what updates by themselves.
type AptConfig struct {
	// Lists and Unattended are APT::Periodic's two settings, Enable its master switch.
	Lists, Unattended, Enable string
	// Allowed and Origins are Unattended-Upgrade::Allowed-Origins and ::Origins-Pattern.
	Allowed, Origins []string
	Reboot           string
}

// Updates says whether apt would upgrade by itself.
func (c AptConfig) Updates() bool {
	return c.Unattended != "" && c.Unattended != "0" && c.Enable != "0"
}

// ParseAptConfig reads `apt-config dump`.
func ParseAptConfig(lines []string) AptConfig {
	var c AptConfig
	for _, l := range lines {
		m := aptLine().FindStringSubmatch(l)
		if m == nil {
			continue
		}
		k, v := m[1], Clean(m[2], maxName)
		switch {
		case k == "APT::Periodic::Update-Package-Lists":
			c.Lists = v
		case k == "APT::Periodic::Unattended-Upgrade":
			c.Unattended = v
		case k == "APT::Periodic::Enable":
			c.Enable = v
		case k == "Unattended-Upgrade::Automatic-Reboot":
			c.Reboot = v
		case strings.HasPrefix(k, "Unattended-Upgrade::Allowed-Origins::") && len(c.Allowed) < 50:
			c.Allowed = append(c.Allowed, v)
		case strings.HasPrefix(k, "Unattended-Upgrade::Origins-Pattern::") && len(c.Origins) < 50:
			c.Origins = append(c.Origins, v)
		}
	}
	return c
}

var diskUsage = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`take up ([0-9]{1,9}(?:\.[0-9]{1,3})?)([BKMGT])`) })

// ParseDiskUsage reads `journalctl --disk-usage`, in bytes; 0 when it cannot be read.
func ParseDiskUsage(lines []string) uint64 {
	for _, l := range lines {
		m := diskUsage().FindStringSubmatch(l)
		if m == nil {
			continue
		}
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			return 0
		}
		return uint64(n * float64(uint64(1)<<(10*strings.IndexByte("BKMGT", m[2][0]))))
	}
	return 0
}

// ---- the journal ----

// LogLine is one line of the journal, cleaned.
type LogLine struct {
	Time     string `json:"time" doc:"RFC 3339"`
	Source   string `json:"source" doc:"the unit or the program that wrote it, cleaned"`
	Priority int    `json:"priority" doc:"0 (worst) to 7; -1 when the line has none"`
	Text     string `json:"text" doc:"the line, cleaned and cut, with ServerDock's known secrets hidden"`
}

var cursorShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[a-z]=[0-9a-f]{1,32}(;[a-z]=[0-9a-f]{1,32}){0,7}$`)
})

// ValidCursor says c has the shape of a journal cursor.
func ValidCursor(c string) bool { return len(c) <= 300 && cursorShape().MatchString(c) }

// journalText is a field of `journalctl -o json`: a string, the bytes of a text that is not
// printable, the values of a field written twice, or null for one that is too large.
func journalText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var ss []string
	if json.Unmarshal(raw, &ss) == nil {
		return strings.Join(ss, " ")
	}
	var n []int
	if json.Unmarshal(raw, &n) == nil {
		b := make([]byte, 0, len(n))
		for _, x := range n {
			b = append(b, byte(x))
		}
		return string(b)
	}
	return ""
}

// ParseJournalLine reads one line of `journalctl -o json`. ok is false when it is not one.
func ParseJournalLine(b []byte) (l LogLine, cursor string, ok bool) {
	var f map[string]json.RawMessage
	if json.Unmarshal(b, &f) != nil || f == nil {
		return LogLine{}, "", false
	}
	cursor = journalText(f["__CURSOR"])
	us, err := strconv.ParseInt(journalText(f["__REALTIME_TIMESTAMP"]), 10, 64)
	if !ValidCursor(cursor) || err != nil || us < 0 || us > 1<<60 {
		return LogLine{}, "", false
	}
	l = LogLine{Time: time.UnixMicro(us).UTC().Format(time.RFC3339Nano), Priority: -1}
	if p, err := strconv.Atoi(journalText(f["PRIORITY"])); err == nil && p >= 0 && p <= 7 {
		l.Priority = p
	}
	for _, k := range []string{"_SYSTEMD_UNIT", "SYSLOG_IDENTIFIER", "_TRANSPORT"} {
		if l.Source = Clean(journalText(f[k]), maxName); l.Source != "" {
			break
		}
	}
	if string(f["MESSAGE"]) == "null" {
		l.Text = "(a line too long to show)"
	} else {
		// Not cut at MaxLine here: the panel hides secrets first and cuts after, so that no
		// beginning of one stays behind a cut.
		l.Text = Clean(journalText(f["MESSAGE"]), MaxJournalText)
	}
	return l, cursor, true
}
