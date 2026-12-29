package hostjob

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sync"
	"time"
)

// What a server answers is decoded here (plan 0062 D6). On a connected server the other end
// is the agent, which may be taken over: every text is cleaned and cut again, words come
// from fixed lists or narrow alphabets, every list has a largest count, and what only the
// panel knows is never taken from an answer. One decoder for both kinds of server.

var errAnswer = errors.New("the server's answer is not one that is understood")

// The largest counts of the lists of an answer.
const (
	maxZones   = 1000
	maxOrigins = 50
	maxMasked  = 100
	maxSwaps   = 32
)

// The largest answers, checked before anything is unpacked.
const (
	// MaxAnswerData is the data of one read of a connected server, MaxOwnAnswer what the
	// panel takes from its own server.
	MaxAnswerData = 1400 << 10
	MaxOwnAnswer  = maxAnswer
	// maxListAnswer bounds services and settings: MaxServices units with names and
	// descriptions at their longest take about 650 KiB.
	maxListAnswer = 768 << 10
)

// each reads a list one entry at a time, so that a long one costs no more than what is
// kept of it. f says whether to go on.
func each[T any](raw json.RawMessage, f func(T) bool) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('[') {
		return errAnswer
	}
	var v, zero T
	for d.More() {
		v = zero
		if d.Decode(&v) != nil {
			return errAnswer
		}
		if !f(v) {
			break
		}
	}
	return nil
}

// first reads at most max entries of a list.
func first[T any](raw json.RawMessage, max int, f func(T)) error {
	n := 0
	return each(raw, func(v T) bool {
		if n++; n > max {
			return false
		}
		f(v)
		return true
	})
}

// tail holds the newest entries of a list; dropFirst gives up the oldest.
type tail[T any] struct {
	all   []T
	start int
}

func (t *tail[T]) add(v T)    { t.all = append(t.all, v) }
func (t *tail[T]) items() []T { return t.all[t.start:] }
func (t *tail[T]) len() int   { return len(t.all) - t.start }

func (t *tail[T]) dropFirst() {
	var zero T
	t.all[t.start] = zero
	if t.start++; t.start >= MaxLogRead {
		n := copy(t.all, t.items())
		clear(t.all[n:])
		t.all, t.start = t.all[:n], 0
	}
}

var (
	wordShape = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[a-z0-9-]{0,40}$`) })
	bootShape = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f-]{36}$`) })
)

func word(s string) string {
	if wordShape().MatchString(s) {
		return s
	}
	return ""
}

// DecodeServices reads the answer of "services". A unit whose name is not one a request may
// hold is left out, and one that is listed twice is listed once. A code is asked for when
// the panel's own rule or the server says so.
func DecodeServices(b []byte) (ServicesData, error) {
	var in struct {
		Services json.RawMessage `json:"services"`
		More     bool            `json:"more"`
	}
	if len(b) > maxListAnswer || json.Unmarshal(b, &in) != nil {
		return ServicesData{}, errAnswer
	}
	out := ServicesData{Services: []ServiceInfo{}, More: in.More}
	seen, n := map[string]bool{}, 0
	err := each(in.Services, func(s ServiceInfo) bool {
		// A list of names that cannot be used is left after twice the largest list.
		if n++; n > 2*MaxServices {
			out.More = true
			return false
		}
		if !ValidUnit(s.Name) || seen[s.Name] {
			return true
		}
		if len(out.Services) == MaxServices {
			out.More = true
			return false
		}
		seen[s.Name] = true
		s.Description = Clean(s.Description, maxName)
		s.Active, s.Sub, s.FileState = word(s.Active), word(s.Sub), word(s.FileState)
		s.Important = s.Important || Important(s.Name)
		s.CutsOff = s.CutsOff || CutsOff(s.Name)
		out.Services = append(out.Services, s)
		return true
	})
	if err != nil {
		return ServicesData{}, err
	}
	return out, nil
}

// DecodeJournal reads the answer of "journal", of at most limit bytes, with at most budget
// bytes of text: the newest lines are kept, and truncated says so.
func DecodeJournal(b []byte, budget, limit int) (JournalData, error) {
	var in struct {
		JournalData
		Lines json.RawMessage `json:"lines"`
	}
	if len(b) > limit || json.Unmarshal(b, &in) != nil {
		return JournalData{}, errAnswer
	}
	out := JournalData{Lines: []LogLine{}, Truncated: in.Truncated, Persistent: in.Persistent}
	if ValidCursor(in.Cursor) {
		out.Cursor = in.Cursor
	}
	if in.Since < 1<<40 {
		out.Since = in.Since
	}
	var kept tail[LogLine]
	size := 0
	err := each(in.Lines, func(l LogLine) bool {
		l.Source, l.Text = Clean(l.Source, maxName), Clean(l.Text, MaxJournalText)
		// Written again, as root's helper writes it: Go reads any number of digits.
		// An empty one is not parsed: each error would be a value of its own.
		if l.Time != "" {
			if at, err := time.Parse(time.RFC3339Nano, l.Time); err != nil {
				l.Time = ""
			} else {
				l.Time = at.UTC().Format(time.RFC3339Nano)
			}
		}
		if l.Priority < -1 || l.Priority > 7 {
			l.Priority = -1
		}
		kept.add(l)
		for size += len(l.Source) + len(l.Text); kept.len() > MaxLogRead || size > budget; kept.dropFirst() {
			size -= len(kept.items()[0].Source) + len(kept.items()[0].Text)
			out.Truncated = true
		}
		return true
	})
	if err != nil {
		return JournalData{}, err
	}
	out.Lines = append(out.Lines, kept.items()...)
	return out, nil
}

// DecodeSettings reads the answer of "settings". The fields the panel fills stay empty, and
// are not unpacked.
func DecodeSettings(b []byte) (Settings, error) {
	var in struct {
		TimeZone     string          `json:"time_zone"`
		TimeZones    json.RawMessage `json:"time_zones"`
		JournalBytes uint64          `json:"journal_bytes"`
		CacheBytes   uint64          `json:"package_cache_bytes"`
		AutoUpdates  struct {
			AutoState
			Origins json.RawMessage `json:"origins"`
			Masked  json.RawMessage `json:"masked_timers"`
		} `json:"auto_updates"`
		Swap struct {
			SwapState
			Other json.RawMessage `json:"other"`
		} `json:"swap"`
	}
	if len(b) > maxListAnswer || json.Unmarshal(b, &in) != nil {
		return Settings{}, errAnswer
	}
	a, s := in.AutoUpdates, in.Swap
	out := Settings{TimeZones: []string{}, JournalBytes: in.JournalBytes, CacheBytes: in.CacheBytes}
	if ValidZone(in.TimeZone) {
		out.TimeZone = in.TimeZone
	}
	out.AutoUpdates = AutoState{Installed: a.Installed, On: a.On, SecurityOnly: a.SecurityOnly, ByHand: a.ByHand, Ours: a.Ours,
		Reboot: a.Reboot, DockerDistro: a.DockerDistro, Origins: []string{}, Masked: []string{}}
	out.Swap = SwapState{Active: s.Active, SizeBytes: s.SizeBytes, Leftover: s.Leftover, Supported: s.Supported,
		Memory: s.Memory, Free: s.Free, Other: []SwapInfo{}}
	masked := map[string]bool{}
	err := errors.Join(
		first(in.TimeZones, maxZones, func(z string) {
			if ValidZone(z) {
				out.TimeZones = append(out.TimeZones, z)
			}
		}),
		first(a.Origins, maxOrigins, func(o string) {
			out.AutoUpdates.Origins = append(out.AutoUpdates.Origins, Clean(o, maxName))
		}),
		first(a.Masked, maxMasked, func(t string) { masked[t] = true }),
		first(s.Other, maxSwaps, func(o SwapInfo) {
			out.Swap.Other = append(out.Swap.Other, SwapInfo{Path: Clean(o.Path, maxName), SizeBytes: o.SizeBytes})
		}),
	)
	if err != nil {
		return Settings{}, errAnswer
	}
	for _, t := range []string{"apt-daily.timer", "apt-daily-upgrade.timer"} {
		if masked[t] {
			out.AutoUpdates.Masked = append(out.AutoUpdates.Masked, t)
		}
	}
	if slices.Contains(Days, a.Day) {
		out.AutoUpdates.Day = a.Day
	}
	if ValidHour(a.Hour) {
		out.AutoUpdates.Hour = a.Hour
	}
	return out, nil
}

// PingData is what a helper says of itself: its version, the level in force, the names it
// allows at that level and this boot's id.
type PingData struct {
	Version string   `json:"version"`
	Level   string   `json:"level"`
	Names   []string `json:"names"`
	BootID  string   `json:"boot_id"`
}

var versionShape = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9A-Za-z.+-]{1,64}$`) })

// maxPing bounds the answer of a ping.
const maxPing = 8 << 10

// DecodePing reads the answer of "ping". A name that a connected server does not have is
// left out.
func DecodePing(b []byte) (PingData, error) {
	var in struct {
		PingData
		Names json.RawMessage `json:"names"`
	}
	if len(b) > maxPing || json.Unmarshal(b, &in) != nil {
		return PingData{}, errAnswer
	}
	out := PingData{Names: []string{}}
	if versionShape().MatchString(in.Version) {
		out.Version = in.Version
	}
	if in.Level == LowestUpdates || in.Level == LowestCare {
		out.Level = in.Level
	}
	if bootShape().MatchString(in.BootID) {
		out.BootID = in.BootID
	}
	err := each(in.Names, func(n string) bool {
		if IsConnected(n) && !slices.Contains(out.Names, n) {
			out.Names = append(out.Names, n)
		}
		return true
	})
	if err != nil {
		return PingData{}, err
	}
	return out, nil
}

// RecordAnswer is what is known of one request id (op host_record). Entry is nil when the
// record does not hold it. BootID is this boot's, Newest and Alive are what Decide needs.
type RecordAnswer struct {
	Entry  *Entry          `json:"entry,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Output []string        `json:"output,omitempty"`
	BootID string          `json:"boot_id"`
	Newest bool            `json:"newest"`
	Alive  bool            `json:"alive"`
}

// State is Decide on this answer: unchanged, so that a helper that was killed is unknown
// and not running for ever.
func (a RecordAnswer) State(id string) string {
	if a.Entry == nil {
		return StateUnknown
	}
	e := *a.Entry
	rec := &Record{Format: recordFormat, Jobs: []Entry{e}}
	if !a.Newest {
		rec.Jobs = append(rec.Jobs, Entry{})
	}
	state, _ := Decide(rec, id, a.BootID, a.Alive)
	return state
}

// DecodeRecordAnswer reads the answer about id, which was asked for job: an answer that
// names another job is refused, so that the server does not pick how Data is read. Data is
// left for the decoder of that kind.
func DecodeRecordAnswer(b []byte, id, job string) (RecordAnswer, error) {
	// The two lists are not unpacked with the rest: what was found is not taken at all.
	var in struct {
		RecordAnswer
		Entry *struct {
			Entry
			Found json.RawMessage `json:"found"`
		} `json:"entry"`
		Output json.RawMessage `json:"output"`
	}
	if len(b) > maxRecordAnswer || json.Unmarshal(b, &in) != nil {
		return RecordAnswer{}, errAnswer
	}
	a := in.RecordAnswer
	a.Entry, a.Output = nil, nil
	if !bootShape().MatchString(a.BootID) {
		a.BootID = ""
	}
	if in.Entry == nil {
		a.Data = nil
		return a, nil
	}
	var lines tail[string]
	err := each(in.Output, func(l string) bool {
		if l = Clean(l, MaxLine); l != "" {
			lines.add(l)
			if lines.len() > MaxLogRead {
				lines.dropFirst()
			}
		}
		return true
	})
	if err != nil {
		return RecordAnswer{}, err
	}
	a.Output = newest(lines.items())
	e := in.Entry.Entry
	switch e.State {
	case StateRunning, StateSucceeded, StateFailed, StateInterrupted, StateUnknown:
	default:
		return RecordAnswer{}, errAnswer
	}
	if e.ID != id || e.Job != job || !knownJob(e.Job) {
		return RecordAnswer{}, errAnswer
	}
	if !slices.Contains(reasons, e.Reason) {
		e.Reason = ""
	}
	if !ValidDetail(e.Detail) {
		e.Detail = ""
	}
	if !bootShape().MatchString(e.BootID) {
		e.BootID = ""
	}
	e.Hash, e.Found = "", nil
	a.Entry = &e
	return a, nil
}
