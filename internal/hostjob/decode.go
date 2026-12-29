package hostjob

import (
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
	maxSwaps   = 32
)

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
// hold is left out. A code is asked for when the panel's own rule or the server says so.
func DecodeServices(b []byte) (ServicesData, error) {
	var in ServicesData
	if json.Unmarshal(b, &in) != nil {
		return ServicesData{}, errAnswer
	}
	out := ServicesData{Services: []ServiceInfo{}, More: in.More}
	for _, s := range in.Services {
		if !ValidUnit(s.Name) {
			continue
		}
		if len(out.Services) == MaxServices {
			out.More = true
			break
		}
		s.Description = Clean(s.Description, maxName)
		s.Active, s.Sub, s.FileState = word(s.Active), word(s.Sub), word(s.FileState)
		s.Important = s.Important || Important(s.Name)
		s.CutsOff = s.CutsOff || CutsOff(s.Name)
		out.Services = append(out.Services, s)
	}
	return out, nil
}

// DecodeJournal reads the answer of "journal", with at most budget bytes of text: the newest
// lines are kept, and truncated says so.
func DecodeJournal(b []byte, budget int) (JournalData, error) {
	var in JournalData
	if json.Unmarshal(b, &in) != nil {
		return JournalData{}, errAnswer
	}
	out := JournalData{Lines: []LogLine{}, Truncated: in.Truncated, Persistent: in.Persistent}
	if ValidCursor(in.Cursor) {
		out.Cursor = in.Cursor
	}
	if in.Since < 1<<40 {
		out.Since = in.Since
	}
	size := 0
	for _, l := range slices.Backward(in.Lines) {
		l.Source, l.Text = Clean(l.Source, maxName), Clean(l.Text, MaxJournalText)
		if size += len(l.Source) + len(l.Text); len(out.Lines) == MaxLogRead || size > budget {
			out.Truncated = true
			break
		}
		if _, err := time.Parse(time.RFC3339Nano, l.Time); err != nil {
			l.Time = ""
		}
		if l.Priority < -1 || l.Priority > 7 {
			l.Priority = -1
		}
		out.Lines = append(out.Lines, l)
	}
	slices.Reverse(out.Lines)
	return out, nil
}

// DecodeSettings reads the answer of "settings". The fields the panel fills stay empty.
func DecodeSettings(b []byte) (Settings, error) {
	var in Settings
	if json.Unmarshal(b, &in) != nil {
		return Settings{}, errAnswer
	}
	a, s := in.AutoUpdates, in.Swap
	out := Settings{TimeZones: []string{}, JournalBytes: in.JournalBytes, CacheBytes: in.CacheBytes}
	if ValidZone(in.TimeZone) {
		out.TimeZone = in.TimeZone
	}
	for _, z := range in.TimeZones {
		if ValidZone(z) && len(out.TimeZones) < maxZones {
			out.TimeZones = append(out.TimeZones, z)
		}
	}
	out.AutoUpdates = AutoState{Installed: a.Installed, On: a.On, SecurityOnly: a.SecurityOnly, ByHand: a.ByHand, Ours: a.Ours,
		Reboot: a.Reboot, DockerDistro: a.DockerDistro, Origins: []string{}, Masked: []string{}}
	for _, o := range a.Origins[:min(len(a.Origins), maxOrigins)] {
		out.AutoUpdates.Origins = append(out.AutoUpdates.Origins, Clean(o, maxName))
	}
	for _, t := range []string{"apt-daily.timer", "apt-daily-upgrade.timer"} {
		if slices.Contains(a.Masked, t) {
			out.AutoUpdates.Masked = append(out.AutoUpdates.Masked, t)
		}
	}
	if slices.Contains(Days, a.Day) {
		out.AutoUpdates.Day = a.Day
	}
	if ValidHour(a.Hour) {
		out.AutoUpdates.Hour = a.Hour
	}
	out.Swap = SwapState{Active: s.Active, SizeBytes: s.SizeBytes, Leftover: s.Leftover, Supported: s.Supported,
		Memory: s.Memory, Free: s.Free, Other: []SwapInfo{}}
	for _, o := range s.Other[:min(len(s.Other), maxSwaps)] {
		out.Swap.Other = append(out.Swap.Other, SwapInfo{Path: Clean(o.Path, maxName), SizeBytes: o.SizeBytes})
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

// DecodeRecordAnswer reads the answer about id. Data is left for the decoder of the job's
// kind.
func DecodeRecordAnswer(b []byte, id string) (RecordAnswer, error) {
	var a RecordAnswer
	if len(b) > maxRecordAnswer || json.Unmarshal(b, &a) != nil {
		return RecordAnswer{}, errAnswer
	}
	if !bootShape().MatchString(a.BootID) {
		a.BootID = ""
	}
	a.Output = cleanOutput(a.Output)
	if a.Entry == nil {
		a.Data, a.Output = nil, nil
		return a, nil
	}
	e := *a.Entry
	switch e.State {
	case StateRunning, StateSucceeded, StateFailed, StateInterrupted, StateUnknown:
	default:
		return RecordAnswer{}, errAnswer
	}
	if e.ID != id || !knownJob(e.Job) {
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
