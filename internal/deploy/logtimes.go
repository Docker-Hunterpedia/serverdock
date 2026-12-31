package deploy

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
)

// Logs by time in the panel (plan 0069, A20): logs.search with since or until. The times and
// Docker's stamps are handled as for AI clients (ailogs.go); what differs is that every line
// left out is counted and told, and that the newest matches are kept.

// The sentences of an answer (plan 0069, D4). The page shows them as they are.
const (
	searchFirstServices = "Only the first 20 services were searched."
	searchReadInPart    = "Read in part: the newest lines were not reached. Set a time in To, or read fewer lines."
	searchTooMuchBefore = "Not read: too much output before that time. Choose a later start."
	searchNoTime        = "Not searched: the time was used up."
	searchOldAgent      = "Not read: the agent on this server cannot look at a past time yet. Update it, or leave both times empty."
	searchJustConnected = "Not read: this server has just connected. Try again in a moment."
	searchUnreadable    = "Not read: its output could not be read."
	searchConnection    = "Not read: the connection to this server ended. Try again."
	clockShort          = "15:04:05 UTC"
)

// clock is a time of a note, with its date when that is not the day of both ends that were given.
func (s aiSpan) clock(t time.Time) string {
	day := t.UTC().Format(time.DateOnly)
	for _, end := range []time.Time{s.from, s.until} {
		if !end.IsZero() && end.UTC().Format(time.DateOnly) != day {
			return day + " " + t.UTC().Format(clockShort)
		}
	}
	return t.UTC().Format(clockShort)
}

// Why a line of a timed read is left out, in the order they are told.
const (
	leftFirst = iota
	leftLong
	leftUnfinished
	leftSplit
	leftNoStamp
	leftReasons
)

var leftWhy = [leftReasons][2]string{
	leftFirst:      {"it can be the second half of a longer one. Live output shows it if it is among the newest 1,000 lines.", "they can be the second halves of longer ones. Live output shows them if they are among the newest 1,000 lines."},
	leftLong:       {"it is longer than 64 KiB. Live output shows its start if it is among the newest 1,000 lines.", "they are longer than 64 KiB. Live output shows their starts if they are among the newest 1,000 lines."},
	leftUnfinished: {"it had no end yet. If the app stopped there, set To to read it.", "they had no end yet. If the app stopped there, set To to read them."},
	leftSplit:      {"a line of the other output stands inside it. Live output shows it if it is among the newest 1,000 lines.", "lines of the other output stand inside them. Live output shows them if they are among the newest 1,000 lines."},
	leftNoStamp:    {"it came without Docker's time. Live output shows it if it is among the newest 1,000 lines.", "they came without Docker's time. Live output shows them if they are among the newest 1,000 lines."},
}

// leftOpen replaces leftUnfinished in a read with an end: setting To is no advice there.
var leftOpen = [2]string{"the app had not finished writing it.", "the app had not finished writing them."}

// timed is what one container's read about a time found.
type timed struct {
	matches []SearchMatch
	// read is the lines of the time asked for; lines, pieces and bytes are what the limits
	// count.
	read, lines, pieces, bytes int
	oldest                     time.Time // of the lines read
	left                       [leftReasons]int
	leftAt                     [leftReasons]time.Time // of the first one
	full, failed               bool                   // the agent's own lines
	complete                   bool                   // the stream ended where it should
	broken                     bool                   // the connection to the server ended first
	trimmed                    bool                   // older matches were dropped
}

func (t *timed) leave(why int, at time.Time, span aiSpan) {
	if span.outside(aiLine{at: at}) {
		return
	}
	if t.left[why]++; t.left[why] == 1 {
		t.leftAt[why] = at
	}
}

// readTimed reads one container's stream. The order is that of the AI read: whole lines,
// Docker's time off before anything is removed (it can stand inside a long line and split a
// secret), then the secrets, and only then the match.
func readTimed(r io.Reader, ref string, span aiSpan, rd *redact.Redactor, re *regexp.Regexp) (t timed) {
	lim := &io.LimitedReader{R: agent.WithoutHalfLine(r), N: searchReadCap}
	br := bufio.NewReaderSize(lim, aiLongLine)
	var buf []byte
	first, tooLong := true, false
	for {
		part, err := br.ReadSlice('\n')
		if len(buf)+len(part) <= aiLongLine+8*dockerStampLen {
			buf = append(buf, part...)
		} else {
			tooLong = true
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			t.complete = errors.Is(err, io.EOF) && lim.N > 0
			t.broken = errors.Is(err, io.ErrUnexpectedEOF)
			if len(buf) > 0 {
				at, _, _, _ := unstamp(string(buf))
				t.leave(leftUnfinished, at, span)
			}
			break
		}
		line := strings.TrimRight(string(buf), "\r\n")
		buf = buf[:0]
		at, rest, ok, split := unstamp(line)
		// A read with an end: the agent did not send a line the app had not finished.
		if !ok && line == agent.LogWindowOpenLine {
			t.left[leftUnfinished]++
			continue
		}
		// An app's lines carry Docker's time, so this one is the agent's own.
		if !ok && strings.HasPrefix(line, "serverdock-agent: ") {
			t.full, t.failed = t.full || line == agent.LogWindowFullLine, true
			continue
		}
		t.lines++
		t.pieces++
		if ok {
			t.pieces += max(len(line)-dockerStampLen-len(rest), 0) / dockerStampLen
		}
		long := tooLong || len(rest) > aiLongLine
		tooLong = false
		switch {
		case first:
			first = false
			t.leave(leftFirst, at, span)
			continue
		case !ok:
			t.leave(leftNoStamp, at, span)
			continue
		case span.outside(aiLine{at: at}):
			continue
		}
		if t.oldest.IsZero() || at.Before(t.oldest) {
			t.oldest = at
		}
		t.read++
		switch {
		case long:
			t.leave(leftLong, at, span)
		case split:
			t.leave(leftSplit, at, span)
		default:
			if text := cleanLogLine(rd, rest); re.MatchString(text) {
				t.matches = append(t.matches, SearchMatch{Service: ref, Line: text, Time: at.UTC().Format(time.RFC3339Nano), at: at})
				// Only the newest can be given: the rest is not held.
				if len(t.matches) >= 2*SearchMaxMatches {
					t.matches = append(t.matches[:0], t.matches[SearchMaxMatches:]...)
					t.trimmed = true
				}
			}
		}
	}
	t.bytes = int(searchReadCap - lim.N)
	return t
}

// notes is what an answer says about one container's read. tail is what was asked of Docker,
// which a read with an end does not go by.
func (t timed) notes(span aiSpan, tail int, cutOff bool) (notes []string) {
	limit := ""
	switch {
	case !span.until.IsZero() && t.lines >= agent.LogWindowLines:
		limit = grouped(agent.LogWindowLines) + " lines were"
	case !span.until.IsZero() && t.bytes > agent.LogWindowBytes-aiLongLine-1<<10:
		limit = "1 MiB was"
	case span.until.IsZero() && t.pieces >= tail:
		limit = grouped(tail) + " lines were"
	}
	switch {
	case cutOff:
		notes = append(notes, searchReadInPart)
	case limit != "" && !t.oldest.IsZero():
		at := span.clock(t.oldest)
		older := "Set To to that time to see older ones."
		// To includes its second: with that many lines in one, the same ones would come again.
		if !span.until.IsZero() && span.until.Sub(t.oldest) <= time.Second {
			older = "That is more than one read gives of that second. Set To to one second earlier; the rest of that second cannot be read here."
		}
		notes = append(notes, fmt.Sprintf("Cut: only the newest %s read, back to %s. %s", limit, at, older))
	}
	left := 0
	for why, n := range t.left {
		if n == 0 {
			continue
		}
		left += n
		why2 := leftWhy[why]
		if why == leftUnfinished && !span.until.IsZero() {
			why2 = leftOpen
		}
		lines, at, words := "1 line", "", why2[0]
		if n > 1 {
			lines, words = grouped(n)+" lines", why2[1]
		}
		if !t.leftAt[why].IsZero() {
			at = " at " + span.clock(t.leftAt[why])
			if n > 1 {
				at = " from " + span.clock(t.leftAt[why])
			}
		}
		verb := " was left out: "
		if n > 1 {
			verb = " were left out: "
		}
		notes = append(notes, lines+at+verb+words)
	}
	// Nothing was cut: say how far back there is something. With lines left out, "no line"
	// would be wrong.
	if !cutOff && limit == "" {
		switch {
		case t.read == 0 && left == 0:
			notes = append(notes, "No line in this time. The app wrote nothing, or Docker no longer keeps it.")
		case t.read > 0 && !span.from.IsZero() && t.oldest.Sub(span.from) > time.Minute:
			notes = append(notes, "The oldest line in this time is from "+span.clock(t.oldest)+". The app wrote nothing before, or Docker no longer keeps it.")
		}
	}
	return notes
}

// grouped is a number with its thousands marked: 1,000.
func grouped(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// searchTimed reads one service's container about the time asked for.
func searchTimed(ctx context.Context, tg logTarget, ref string, span aiSpan, tail int, rd *redact.Redactor, re *regexp.Regexp, query string) (so SearchServiceOut, matches []SearchMatch, trimmed bool) {
	so = SearchServiceOut{Service: ref}
	var rc io.ReadCloser
	err := error(hub.ErrNoPastLogs)
	if p, ok := tg.src.(PastLogs); ok {
		rc, err = p.LogsWindow(ctx, tg.container, tail, span.window())
	}
	// Never the untimed lines instead.
	switch {
	case errors.Is(err, hub.ErrNoPastLogs):
		so.Note = searchOldAgent
	case errors.Is(err, hub.ErrAgentConnecting):
		so.Note = searchJustConnected
	case err != nil:
		so.Note = "not searched: the agent did not answer"
	}
	if err != nil {
		return so, nil, false
	}
	defer rc.Close()
	t := readTimed(rc, ref, span, rd, re)
	cutOff := ctx.Err() != nil || !t.complete
	switch {
	case t.broken && ctx.Err() == nil:
		so.Note = searchConnection
		return so, nil, false
	// With an end, the last lines before it are what was asked: others must not pass for them.
	case t.full || cutOff && !span.until.IsZero():
		so.Note = searchTooMuchBefore
		return so, nil, false
	case t.failed:
		so.Note = searchUnreadable
		return so, nil, false
	}
	so.Searched = t.read
	if !t.oldest.IsZero() {
		so.Oldest = t.oldest.UTC().Format(time.RFC3339Nano)
	}
	notes := t.notes(span, tail, cutOff)
	if query != "" && t.read > 0 && len(t.matches) == 0 {
		lines := grouped(t.read) + " lines"
		if t.read == 1 {
			lines = "1 line"
		}
		notes = append(notes, "Read "+lines+"; none matched.")
	}
	so.Note = strings.Join(notes, " ")
	return so, t.matches, t.trimmed
}

// newestMatches keeps the newest SearchMaxMatches of all services, oldest first.
func newestMatches(all []SearchMatch) ([]SearchMatch, bool) {
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	if len(all) <= SearchMaxMatches {
		return all, false
	}
	return slices.Clone(all[len(all)-SearchMaxMatches:]), true
}

// statusOfServers is *ServerSync, for the clock of another server.
type statusOfServers interface {
	Status(server string) (SyncStatus, bool)
}

// wentLive is the sentence about a live version that is newer than the start of the time
// asked for: the output of the version before is not here. It is left out only when the start
// is later than the deploy's end by ServerDock's clock, which wrote that end, and by the
// server's, which writes the lines.
func (l *LiveLogs) wentLive(ctx context.Context, ref string, from time.Time) string {
	project, name, err := splitRef(ref)
	if err != nil || from.IsZero() {
		return ""
	}
	var number int
	var finished, server sql.NullString
	if err := l.DB.R.QueryRowContext(ctx, `SELECT d.number, d.finished_at, p.server_name FROM services s JOIN projects p ON p.id = s.project_id
		JOIN deploys d ON d.id = s.active_deploy_id WHERE p.name = ? AND s.name = ?
		AND EXISTS (SELECT 1 FROM deploys e WHERE e.service_id = s.id AND e.number < d.number AND e.committed_at IS NOT NULL)`, project, name).Scan(&number, &finished, &server); err != nil {
		return ""
	}
	live, err := time.Parse(timeLayout, finished.String)
	if err != nil {
		return ""
	}
	var offset time.Duration
	if ss, ok := l.Servers.(statusOfServers); ok && server.Valid {
		if st, ok := ss.Status(server.String); ok {
			offset = time.Duration(st.OffsetMS) * time.Millisecond
		}
	}
	if from.After(live) && from.After(live.Add(offset)) {
		return ""
	}
	at := live.UTC().Format("15:04 UTC")
	if day := live.UTC().Format(time.DateOnly); day != from.UTC().Format(time.DateOnly) {
		at = day + " " + at
	}
	return fmt.Sprintf("Deploy %d went live at %s. Output of the version before is not here; its last lines are on its deploy's page.", number, at)
}

// The window around a time a memory kill was seen (plan 0069, D7): 5 minutes before it to
// 10 seconds after. at is ServerDock's time, or the server's own when that is at most a
// second ahead (oom.go): within these differences the window is known, else it is not.
func crashWindow(at time.Time, offset time.Duration, known bool) (from, until time.Time, ok bool) {
	limit := time.Duration(ClockWarnMS) * time.Millisecond
	if !known || offset > limit || offset < -limit {
		return from, until, false
	}
	if offset > time.Second {
		at = at.Add(offset)
	}
	return at.Add(-5 * time.Minute), at.Add(10 * time.Second), true
}
