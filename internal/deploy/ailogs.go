package deploy

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/reqlog"
)

// Logs for AI clients (plan 0047, 47-D). Who may read which project is asked by the caller
// (internal/mcp) on every call; here the lines are read, bounded, cleaned and given.
//
// Memory is bounded per container, not per call: one container is read, cleaned in blocks
// and reduced to the lines that can still be given before the next one is read.
//
// The order is the point, and is the same for all three reads: whole lines are read; PEM
// blocks and lines of long base64 are dropped; EVERY line loses the secrets of every app of
// the project, then the common forms, e-mail and IP addresses; only then is a search matched,
// past ServerDock's own placeholders; and only then is anything cut. Nothing is matched
// before the removal, so no answer and no time an answer takes depends on what was hidden.

// Limits of one call.
const (
	// AIMaxText bounds the search text of search_logs, which is never a pattern.
	AIMaxText = 200

	aiMaxLines      = 200
	aiMaxBytes      = 64 << 10
	aiLineCut       = 1 << 10
	aiReadLines     = 1000
	aiReadBytes     = 4 << 20
	aiMaxContainers = 20
	aiLongLine      = 64 << 10
	aiReadTime      = 5 * time.Second
	aiCleanTime     = 10 * time.Second

	// Lines are cleaned in blocks of this many bytes, so that a call's memory does not grow
	// with what it reads. Around each block stand at least aiAround bytes and aiAroundLines
	// lines that are not blank, or more for a longer secret: see aiCleanBlocks.
	aiBlock       = 128 << 10
	aiAround      = 4 << 10
	aiAroundLines = 3
)

const (
	aiTooMuch     = "Too much output before that time in %s. Choose a later start"
	aiMore        = "There are more lines: only the newest are given. Search for a text, or ask for an earlier time."
	aiMoreUntimed = "There are more lines than one answer holds. These lines have no times: they stand container by container, and some containers may be missing. Name one app."
	aiDeployMore  = "The kept log has more lines than one answer holds: only its end is given."
	// The time of a line as given: as exact as Docker's, so that paging back with it loses none.
	aiStamp        = "2006-01-02T15:04:05.000000000Z"
	aiTooMany      = "No lines: there are too many secret values in this project to check the lines against, so none were given."
	aiTooSlow      = "No lines: removing secrets from this much output took too long. Name one app, or ask for a shorter time."
	aiNoSecrets    = "No lines: the secret values of an app in this project could not be read, so its logs cannot be shown safely."
	dockerPartial  = 16 << 10 // Docker gives a longer line in parts of this size
	dockerStampLen = len("2006-01-02T15:04:05.000000000Z ")
)

// AILogs is the answer of one log read for an AI client. Notes and the counts are
// ServerDock's own words; Lines were written by apps and by whoever they talk to.
type AILogs struct {
	Notes      []string
	Lines      []string
	Containers int // containers read
	Read       int // lines read
	// Back is how far back the read reaches without a gap; zero when it is not known.
	Back   time.Time
	Remote bool // the lines come from another server's agent
	noPast bool // a read about a past time was given up
}

func (o *AILogs) note(format string, a ...any) { o.Notes = append(o.Notes, fmt.Sprintf(format, a...)) }

// noteKeys says how many lines the key filter took; the number never depends on a search.
func (o *AILogs) noteKeys(n int) {
	if n > 0 {
		o.note("%d lines were dropped because they looked like part of a key.", n)
	}
}

// AISearch is one search_logs call. Zero times are "not asked for".
type AISearch struct {
	Project, App, Text string
	Since, Until       time.Time
}

// aiStart lets one log read for AI clients run at a time, over all tokens.
func (l *LiveLogs) aiStart() (release func(), err error) {
	if l == nil || l.Src == nil {
		return nil, actions.Unavailable("logs are not available on this server")
	}
	if !l.aiBusy.CompareAndSwap(false, true) {
		return nil, actions.RateLimited("another log read for an AI client is running: try again in a few seconds")
	}
	return func() { l.aiBusy.Store(false) }, nil
}

// aiRedactor is the redactor of a project; an error means that no line may be given.
func (l *LiveLogs) aiRedactor(ctx context.Context, project string) (*redact.Redactor, error) {
	if l.ProjectSecrets == nil {
		return nil, ErrSecretsUnavailable
	}
	return l.ProjectSecrets(ctx, project)
}

// noSecretsNote says why a project's redactor could not be made.
func noSecretsNote(err error) string {
	if errors.Is(err, ErrTooManySecrets) {
		return aiTooMany
	}
	return aiNoSecrets
}

// AISearch gives lines of the output of a project's running containers, newest last.
func (l *LiveLogs) AISearch(ctx context.Context, in AISearch) (AILogs, error) {
	var out AILogs
	release, err := l.aiStart()
	if err != nil {
		return out, err
	}
	defer release()
	rd, err := l.aiRedactor(ctx, in.Project)
	if err != nil {
		out.note("%s", noSecretsNote(err))
		return out, nil
	}
	span := aiSpan{since: in.Since, until: in.Until, from: in.Since}
	if span.from.IsZero() && !in.Until.IsZero() {
		span.from = in.Until.Add(-agent.LogWindowSpan)
	}
	// Said also when there are no lines: none in 15 minutes is not "the app never wrote".
	if !span.from.IsZero() {
		until := "now"
		if !in.Until.IsZero() {
			until = in.Until.UTC().Format(time.RFC3339)
		}
		out.note("Time asked for: from %s until %s (UTC).", span.from.UTC().Format(time.RFC3339), until)
	}
	lines, err := l.aiOutput(ctx, in.Project, in.App, span, rd, in.Text, &out)
	if err != nil {
		return AILogs{}, err
	}
	out.Lines = aiSelect(lines, &out, aiMore)
	return out, nil
}

// aiSpan is the time a read is about: lines from since on and before until. Zero is not
// asked for. from is where what the client asks about begins.
type aiSpan struct{ since, until, from time.Time }

// window is what the agent is asked. It knows whole seconds, so the end is rounded up and
// the panel then goes by each line's own time (outside).
func (s aiSpan) window() agent.LogWindow {
	win := agent.LogWindow{Timestamps: true}
	if !s.since.IsZero() {
		win.Since = s.since.Unix()
	}
	if !s.until.IsZero() {
		win.Until = s.until.Unix()
		if s.until.Nanosecond() > 0 {
			win.Until++
		}
	}
	return win
}

func (s aiSpan) outside(l aiLine) bool {
	return !l.at.IsZero() && (l.at.Before(s.since) || !s.until.IsZero() && !l.at.Before(s.until))
}

// aiLine is one line as read, before anything is removed from it.
type aiLine struct {
	at    time.Time
	where string // the container, or ""
	text  string
}

type aiContainer struct{ label, id string }

// aiContainers are the containers of the live versions of a project's apps, or of one app.
func (l *LiveLogs) aiContainers(ctx context.Context, project, app string, from time.Time, out *AILogs) (src LiveLogSource, release func(), list []aiContainer, err error) {
	var server sql.NullString
	err = l.DB.R.QueryRowContext(ctx, `SELECT server_name FROM projects WHERE name = ?`, project).Scan(&server)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, actions.NotFound("no project %s", agent.CleanText(project, 64))
	}
	if err != nil {
		return nil, nil, nil, err
	}
	type svc struct {
		id     int64
		name   string
		active sql.NullInt64
		static bool
	}
	var services []svc
	err = queryEach(ctx, l.DB.R, `SELECT s.id, s.name, s.active_deploy_id, s.static_json IS NOT NULL FROM services s JOIN projects p ON p.id = s.project_id
		WHERE p.name = ? AND (? = '' OR s.name = ?) ORDER BY s.name`, []any{project, app, app}, func(rows *sql.Rows) error {
		var s svc
		if err := rows.Scan(&s.id, &s.name, &s.active, &s.static); err != nil {
			return err
		}
		services = append(services, s)
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	if app != "" && len(services) == 0 {
		return nil, nil, nil, actions.NotFound("no app %s in this project", agent.CleanText(app, 64))
	}
	src, release = l.Src, func() {}
	routes := l.Routes
	if server.Valid {
		out.Remote = true
		if l.Servers == nil {
			return nil, nil, nil, actions.Unavailable("the logs of another server are not available here")
		}
		var lease func()
		if routes, src, lease, err = l.Servers.LogView(ctx, server.String); err != nil {
			return nil, nil, nil, actions.Unavailable("%s: its output cannot be read now", agent.CleanText(err.Error(), 200))
		}
		if lease != nil {
			release = lease
		}
	}
	if routes == nil {
		release()
		return nil, nil, nil, actions.Unavailable("this server's containers are not known yet")
	}
	running := routes.State().snapshot()
	for _, s := range services {
		if s.static {
			out.note("%s is a static site: it has no output.", s.name)
			continue
		}
		var wanted []wantedInstance
		if s.active.Valid {
			if wanted, err = versionInstances(ctx, l.DB.R, s.active.Int64); err != nil {
				release()
				return nil, nil, nil, err
			}
		}
		if s.active.Valid && !from.IsZero() {
			var started string
			if err = l.DB.R.QueryRowContext(ctx, `SELECT COALESCE(started_at, created_at) FROM deploys WHERE id = ?`, s.active.Int64).Scan(&started); err != nil {
				release()
				return nil, nil, nil, err
			}
			if at, perr := time.Parse(time.RFC3339, started); perr == nil && at.After(from) {
				out.note("%s was deployed at %s; the output of the version before is not here.", s.name, at.UTC().Format(time.RFC3339))
			}
		}
		var own []aiContainer
		for _, c := range running {
			if !s.active.Valid || c.Service != s.id || c.Deploy != s.active.Int64 {
				continue
			}
			label := "web.1"
			for _, w := range wanted {
				if w.ip != "" && w.ip == c.IP {
					label = w.label()
				}
			}
			own = append(own, aiContainer{label: s.name + " " + label, id: c.ID})
		}
		if len(own) == 0 {
			out.note("%s has no container to read.", s.name)
		}
		slices.SortFunc(own, func(a, b aiContainer) int { return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.id, b.id)) })
		list = append(list, own...)
	}
	if len(list) > aiMaxContainers {
		out.note("Only %d of %d containers were read: name one app to read the others.", aiMaxContainers, len(list))
		list = list[:aiMaxContainers]
	}
	return src, release, list, nil
}

// aiOutput reads the containers within the limits of one call and gives, of each, the
// cleaned lines that hold text and can still be among the newest. A read about a past time
// that did not reach its end gives no lines at all.
func (l *LiveLogs) aiOutput(ctx context.Context, project, app string, span aiSpan, rd *redact.Redactor, text string, out *AILogs) ([]aiLine, error) {
	src, release, containers, err := l.aiContainers(ctx, project, app, span.from, out)
	if err != nil {
		return nil, err
	}
	defer release()
	// Reading and cleaning each have a time of their own, over all containers.
	readLeft, cleanLeft := aiReadTime, cmp.Or(l.aiCleanFor, aiCleanTime)
	win := span.window()
	past := win.Since != 0 || win.Until != 0
	var oldest, cut time.Time // of all lines read, and of the containers that reached a limit
	budget := aiReadBytes
	var lines []aiLine
	skipped, keyed := false, 0
	for _, c := range containers {
		if budget <= 0 || readLeft <= 0 || ctx.Err() != nil {
			out.note("%s was not read: one call reads at most %d MiB in %d seconds.", c.label, aiReadBytes>>20, int(aiReadTime/time.Second))
			continue
		}
		start := time.Now()
		rctx, cancel := context.WithTimeout(ctx, readLeft)
		defer cancel() // and as soon as this container is read; at most aiMaxContainers
		stamped := true
		var rc io.ReadCloser
		err := error(hub.ErrNoPastLogs)
		if p, ok := src.(PastLogs); ok {
			rc, err = p.LogsWindow(rctx, c.id, aiReadLines, win)
		}
		if errors.Is(err, hub.ErrNoPastLogs) && !past {
			stamped = false
			rc, err = src.LogsOnce(rctx, c.id, aiReadLines)
		}
		if err != nil {
			cancel()
			readLeft -= time.Since(start)
		}
		switch {
		case errors.Is(err, hub.ErrNoPastLogs):
			return nil, actions.Unavailable("This server's agent cannot look at a past time yet")
		case errors.Is(err, hub.ErrAgentConnecting):
			return nil, actions.Unavailable("This server's agent has just connected; try again in a moment")
		case err != nil:
			out.note("%s was not read: the agent did not answer.", c.label)
			continue
		}
		got := aiRead(rc, c.label, stamped, &budget)
		_ = rc.Close()
		lost := got.broken && ctx.Err() == nil && rctx.Err() == nil
		if rctx.Err() != nil {
			got.complete = false
		}
		cancel()
		readLeft -= time.Since(start)
		if lost && past {
			out.Lines = nil
			out.noPast = true
			out.note("%s: the connection to this server ended, so no lines are given. Try again.", c.label)
			return nil, nil
		}
		if got.full || (win.Until != 0 && !got.complete) {
			out.Lines = nil
			suggest := "."
			if app == "" {
				suggest = ", or name one app."
			}
			out.noPast = true
			out.note(aiTooMuch+suggest, c.label)
			return nil, nil
		}
		if win.Until != 0 && got.failed {
			out.Lines = nil
			out.noPast = true
			out.note("%s: its output could not be read, so no lines are given.", c.label)
			return nil, nil
		}
		out.Containers++
		out.Read += got.read
		if lost {
			out.note("%s: the connection to this server ended; its newest lines are not there.", c.label)
		} else if !got.complete {
			out.note("%s was read in part: its newest lines were not reached.", c.label)
		}
		if got.failed {
			out.note("%s: its output could not be read in full.", c.label)
		}
		if got.open {
			out.note("%s: the app had not finished its last line, which is not there.", c.label)
		}
		if got.long > 0 {
			out.note("%s: %d lines over 64 KiB were dropped.", c.label, got.long)
		}
		if got.split > 0 {
			out.note("%s: %d lines were dropped: a line of the other output stands inside them.", c.label, got.split)
		}
		if !got.oldest.IsZero() && (oldest.IsZero() || got.oldest.Before(oldest)) {
			oldest = got.oldest
		}
		if limit := got.limit(win); limit != "" {
			back := ""
			if !got.oldest.IsZero() {
				back = ", back to " + got.oldest.UTC().Format(aiStamp)
				if got.oldest.After(cut) {
					cut = got.oldest
				}
			}
			out.note("%s: only its newest %s read%s.", c.label, limit, back)
		}
		if got.skipped && got.read == 0 {
			out.note("%s: the only line read was left out, so nothing of it is shown here. The live output in the panel shows it.", c.label)
		}
		runtime.GC() // what the read left behind
		start = time.Now()
		if !l.aiCleanAll(ctx, got.lines, rd, cleanLeft) {
			out.Lines = nil
			out.note(aiTooSlow)
			return nil, nil
		}
		cleanLeft -= time.Since(start)
		// After the cleaning, which sees every line that was read, and before the search.
		lines = append(lines, aiPick(slices.DeleteFunc(got.lines, span.outside), text)...)
		skipped, keyed = skipped || got.skipped, keyed+got.keyed
	}
	// Older lines of another container do not make up for those of one that was cut.
	out.Back = cut
	if cut.IsZero() {
		out.Back = oldest
	}
	out.noteKeys(keyed)
	if skipped {
		out.note("The first line read of each container is left out: it can be the second half of a longer one.")
	}
	return lines, nil
}

// aiGot is one container's part of a read.
type aiGot struct {
	lines                  []aiLine
	read, long, split      int
	pieces, bytes          int // as Docker and the agent count against their limits
	oldest                 time.Time
	complete, full, failed bool
	skipped                bool // the first line was left out
	keyed                  int  // lines dropped as part of a key
	broken                 bool // the connection to the server ended first
	open                   bool // the app had not finished its last line, which is not there
}

// limit says which limit of one read the container reached, "" for none. Docker's tail
// counts a long line once for each part of 16 KiB; the agent, about a time before now,
// counts whole lines and bytes.
func (g aiGot) limit(win agent.LogWindow) string {
	switch {
	case win.Until == 0 && g.pieces >= aiReadLines, win.Until != 0 && g.lines1() >= agent.LogWindowLines:
		return "1,000 lines were"
	case win.Until != 0 && g.bytes > agent.LogWindowBytes-aiLongLine-1<<10:
		return "1 MiB was"
	}
	return ""
}

// lines1 is the whole lines of the stream, with the first one, which is left out.
func (g aiGot) lines1() int {
	if g.skipped {
		return g.read + 1
	}
	return g.read
}

// aiRead reads one container's stream, at most *budget bytes of it. A last line without its
// end is dropped: a cut could leave the start of a secret.
func aiRead(r io.Reader, where string, stamped bool, budget *int) (got aiGot) {
	lim := &io.LimitedReader{R: agent.WithoutHalfLine(r), N: int64(*budget)}
	br := bufio.NewReaderSize(lim, aiLongLine)
	var buf []byte
	var pem pemFilter
	// The first line can be the second half of a longer one: Docker's tail counts pieces of
	// 16 KiB, and log rotation cuts lines too. Half a secret is not recognised.
	first := true
	for tooLong := false; ; {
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
			got.complete = errors.Is(err, io.EOF) && lim.N > 0 && len(buf) == 0
			got.broken = errors.Is(err, io.ErrUnexpectedEOF)
			break
		}
		line := strings.TrimRight(string(buf), "\r\n")
		buf = buf[:0]
		got.pieces++
		var at time.Time
		split := false
		if stamped {
			var rest string
			var ok bool
			var broken bool
			if line == agent.LogWindowOpenLine {
				got.open = true
				got.pieces--
				continue
			}
			if at, rest, ok, broken = unstamp(line); ok {
				split = broken
				got.pieces += (len(line) - dockerStampLen - len(rest)) / dockerStampLen
				line = rest
			} else if strings.HasPrefix(line, "serverdock-agent: ") {
				// An app's lines carry Docker's time, so this one is the agent's own.
				got.full, got.failed = got.full || line == agent.LogWindowFullLine, true
				got.pieces--
				continue
			}
		}
		if first {
			first, got.skipped, tooLong = false, true, false
			pem.long(line) // it can still open a key block
			continue
		}
		got.read++
		if !at.IsZero() && (got.oldest.IsZero() || at.Before(got.oldest)) {
			got.oldest = at
		}
		if tooLong || len(line) > aiLongLine {
			got.long++
			tooLong = false
			pem.long(line)
			continue
		}
		if split {
			got.split++
			pem.long(line)
			continue
		}
		pem.feed(aiLine{at: at, where: where, text: cleanRaw(line)})
	}
	got.bytes, *budget = *budget-int(lim.N), int(lim.N)
	got.lines, got.keyed = pem.kept, pem.dropped
	return got
}

// unstamp takes Docker's time off a line. A line longer than 16 KiB comes in parts with a
// time each: those are taken out too, so that a secret is whole again.
// split says that a part did not start with a time: a line of the other stream stands
// between the parts, a time stayed inside and a secret may not be whole.
func unstamp(line string) (at time.Time, rest string, ok, split bool) {
	at, ok = dockerStamp(line)
	if !ok {
		return time.Time{}, line, false, false
	}
	rest = line[dockerStampLen:]
	for pos := dockerPartial; len(rest) > pos; pos += dockerPartial {
		if _, ok := dockerStamp(rest[pos:]); !ok {
			return at, rest, true, true
		}
		rest = rest[:pos] + rest[pos+dockerStampLen:]
	}
	return at, rest, true, false
}

func dockerStamp(s string) (time.Time, bool) {
	if len(s) < dockerStampLen || s[dockerStampLen-1] != ' ' || s[dockerStampLen-2] != 'Z' || s[10] != 'T' {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s[:dockerStampLen-1])
	return t, err == nil
}

// cleanRaw takes terminal codes and control characters out of a line, so that neither can
// stand inside a secret.
func cleanRaw(s string) string { return agent.CleanLogText(bundle.StripANSI(s), wideCap(len(s))) }

// pemFilter drops PEM blocks, also unfinished ones, and lines that look like key text.
type pemFilter struct {
	inside  bool
	other   int // lines inside a block that cannot be key text
	dropped int // lines dropped as part of a key
	kept    []aiLine
}

// A block that is not followed by key text ends: one line with "-----BEGIN", which anyone
// who can reach the app may write into its log, must not hide all that follows.
const pemOtherLines = 8

func (f *pemFilter) feed(l aiLine) {
	begin := strings.LastIndex(l.text, "-----BEGIN ")
	end := strings.LastIndex(l.text, "-----END ")
	switch {
	case begin >= 0:
		f.inside, f.other = end < begin, 0
		f.dropped++
		return
	case end >= 0:
		if !f.inside {
			// The start of the block was before the read: the short last line of its body
			// stands above.
			for len(f.kept) > 0 && base64Line(f.kept[len(f.kept)-1].text, 1) {
				f.kept = f.kept[:len(f.kept)-1]
				f.dropped++
			}
		}
		f.inside = false
		f.dropped++
		return
	}
	if f.inside {
		if keyText(l.text) {
			f.other = 0
		} else if f.other++; f.other >= pemOtherLines {
			f.inside = false
		}
	}
	if f.inside || looksLikeKey(l.text) {
		f.dropped++
		return
	}
	f.kept = append(f.kept, l)
}

// long is told of a dropped line, which can open or close a block.
func (f *pemFilter) long(s string) {
	if begin, end := strings.LastIndex(s, "-----BEGIN "), strings.LastIndex(s, "-----END "); begin >= 0 || end >= 0 {
		f.inside, f.other = end < begin, 0
	}
}

// lastField is the last word of a line: what follows a logger's prefix.
func lastField(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndexAny(s, " \t")+1:]
}

// keyText says whether a line inside a block can be a line of its body.
func keyText(s string) bool {
	w := lastField(s)
	return len(w) >= 16 && (base64Line(w, 16) || mixed(w))
}

// looksLikeKey drops a line of long base64, also in the URL alphabet, and a line that ends in
// a long run of it behind a prefix.
func looksLikeKey(s string) bool {
	if base64Line(s, 40) {
		return true
	}
	w := lastField(s)
	return mixed(w) && (len(w) >= 60 || (len(w) >= 40 && w == strings.TrimSpace(s)))
}

// mixed says whether w is of one of the base64 alphabets and has upper case, lower case and
// digits, as key text has and a name or a path seldom does.
func mixed(w string) bool {
	var upper, lower, digit bool
	for i := 0; i < len(w); i++ {
		switch c := w[i]; {
		case c >= 'A' && c <= 'Z':
			upper = true
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= '0' && c <= '9':
			digit = true
		case c != '+' && c != '/' && c != '=' && c != '-' && c != '_':
			return false
		}
	}
	return upper && lower && digit
}

func base64Line(s string, min int) bool {
	s = strings.TrimSpace(s)
	if len(s) < min {
		return false
	}
	letter := false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			letter = true
		case c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=':
		default:
			return false
		}
	}
	return letter
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// The placeholders a search does not find: what ServerDock put into a line says nothing
// about it. A NUL cannot be searched for, so no match reaches across one.
func unplaced() *strings.Replacer {
	return strings.NewReplacer(redact.Placeholder, "\x00", "[redacted PEM block]", "\x00", "[email]", "\x00", "[address]", "\x00", "[hidden]", "\x00")
}

var (
	aiPatterns = sync.OnceValue(func() *bundle.Redactor { return bundle.NewRedactor(nil) })
	aiEmail    = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`[\p{L}\p{N}._%+-]+(?:@|%40)[\p{L}\p{N}-]+(?:\.[\p{L}\p{N}-]+)*\.\p{L}{2,}`)
	})
	aiIPv4 = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`(?:[0-9]{1,3}\.){3}[0-9]{1,3}`) })
	aiIPv6 = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:(?:\.[0-9]{1,3}){3})?(?:%[0-9A-Za-z._-]+)?`)
	})
)

// hideAddresses replaces IP addresses. A time or a MAC address is not one, and "::" inside a
// name of code ("std::fmt") is not either.
func hideAddresses(s string) string {
	if strings.Count(s, ":") >= 2 {
		var b strings.Builder
		last := 0
		for _, m := range aiIPv6().FindAllStringIndex(s, -1) {
			from, to := m[0], m[1]
			if (from > 0 && isAlnumByte(s[from-1])) || (to < len(s) && isAlnumByte(s[to])) {
				continue
			}
			// A colon or two after the address ("from fe80::1: refused") are not part of it.
			for to > from {
				if _, err := netip.ParseAddr(s[from:to]); err == nil {
					break
				}
				if s[to-1] != ':' {
					to = from
					break
				}
				to--
			}
			if to == from || s[from:to] == "::" {
				continue
			}
			b.WriteString(s[last:from])
			b.WriteString("[address]")
			last = to
		}
		if last > 0 {
			b.WriteString(s[last:])
			s = b.String()
		}
	}
	return aiIPv4().ReplaceAllStringFunc(s, func(a string) string {
		for part := range strings.SplitSeq(a, ".") {
			if len(part) == 3 && part > "255" {
				return a
			}
		}
		return "[address]"
	})
}

func isAlnumByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// aiClean removes from a text what does not leave the server: the project's secrets, then
// the common forms, then e-mail and IP addresses. It does not cut. A text of several lines
// keeps its line breaks.
func aiClean(text string, rd *redact.Redactor) string {
	s := aiPatterns().Text(rd.Lines(text))
	if strings.Contains(s, "@") || strings.Contains(s, "%40") {
		s = aiEmail().ReplaceAllString(s, "[email]")
	}
	return hideAddresses(s)
}

// aiCleanAll cleans every line, before anything is searched or cut. It stops at a deadline,
// which does not depend on the search text: then no line may be given.
func (l *LiveLogs) aiCleanAll(ctx context.Context, lines []aiLine, rd *redact.Redactor, limit time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for from, to := 0, 0; from < len(lines); from = to {
		for to = from; to < len(lines) && lines[to].where == lines[from].where; to++ {
		}
		if !aiCleanBlocks(ctx, lines[from:to], rd, aiBlock, aiAround) {
			return false
		}
	}
	return ctx.Err() == nil
}

// aiCleanBlocks cleans the lines of one container, a block of them at a time and each block
// as one text, so that a secret or a form over several lines is found. A block is cleaned
// together with the lines before and after it, as they were read, and only its own lines
// are taken from the result. What stands around a block is longer than the longest secret,
// so no secret that reaches into the block is cut; and it has several lines that are not
// blank, because a form such as "password:" and its value can stand lines apart. The result
// is that of cleaning all lines as one text.
func aiCleanBlocks(ctx context.Context, lines []aiLine, rd *redact.Redactor, block, around int) bool {
	around = max(around, rd.Longest()+1)
	block = max(block, around)
	// enough counts from one end of the block what has to stand around it.
	type enough struct{ bytes, lines int }
	add := func(e *enough, s string) bool {
		e.bytes += len(s) + 1
		if strings.TrimSpace(s) != "" {
			e.lines++
		}
		return e.bytes >= around && e.lines >= aiAroundLines
	}
	var before []string // the lines before the block, as they were read
	for from, to := 0, 0; from < len(lines); from = to {
		if ctx.Err() != nil {
			return false
		}
		text := slices.Clone(before)
		for size := 0; to < len(lines) && size < block; to++ {
			text = append(text, lines[to].text)
			size += len(lines[to].text) + 1
		}
		own := len(text)
		var after enough
		for i := to; i < len(lines); i++ {
			text = append(text, lines[i].text)
			if add(&after, lines[i].text) {
				break
			}
		}
		// Taken now: the block's lines are about to be replaced by the cleaned ones.
		var back enough
		start := own
		for start > 0 {
			start--
			if add(&back, text[start]) {
				break
			}
		}
		next := slices.Clone(text[start:own])
		cleaned := strings.Split(aiClean(strings.Join(text, "\n"), rd), "\n")
		for i := from; i < to; i++ {
			// A removal that took a line break with it leaves no way to say which line is
			// which: none of them is given.
			if len(cleaned) != len(text) {
				lines[i].text = redact.Placeholder
				continue
			}
			// Only a changed line is replaced, and by a copy: neither the line as read nor
			// the whole cleaned block is kept for the sake of the other.
			if c := cleaned[len(before)+i-from]; c != lines[i].text {
				lines[i].text = strings.Clone(c)
			}
		}
		before = next
		// What the block needed is freed now, not when the runtime would next do it, at twice
		// the memory in use: that is what keeps a call's peak low.
		runtime.GC()
	}
	return true
}

// aiGive cleans every line of a kept log and returns the newest of those that hold text,
// oldest first.
func (l *LiveLogs) aiGive(ctx context.Context, lines []aiLine, rd *redact.Redactor, text string, out *AILogs) []string {
	if !l.aiCleanAll(ctx, lines, rd, cmp.Or(l.aiCleanFor, aiCleanTime)) { // before the sort: the containers' lines still stand together
		out.note(aiTooSlow)
		return nil
	}
	return aiSelect(aiPick(lines, text), out, aiDeployMore)
}

// aiPick takes cleaned lines and gives the newest that hold text in what is left, each cut,
// and no more than one answer can take plus one, by which aiSelect knows that there were
// more. A line that holds text only inside what was removed is left out without a word. It
// copies what it keeps, so that the rest of what was read can be freed.
func aiPick(lines []aiLine, text string) []aiLine {
	slices.SortStableFunc(lines, func(a, b aiLine) int { return a.at.Compare(b.at) })
	drop := unplaced()
	var picked []aiLine
	size := 0
	for i := len(lines) - 1; i >= 0 && len(picked) <= aiMaxLines && size <= aiMaxBytes; i-- {
		line := lines[i]
		if text != "" && !containsFold(drop.Replace(line.text), text) {
			continue
		}
		line.text = strings.Clone(agent.CleanLogText(line.text, aiLineCut))
		size += len(aiHead(line)) + len(line.text)
		picked = append(picked, line)
	}
	slices.Reverse(picked)
	return picked
}

// aiHead stands before a line: its container and its time, when they are known.
func aiHead(line aiLine) (head string) {
	if line.where != "" {
		head = line.where + " "
	}
	if !line.at.IsZero() {
		head += line.at.UTC().Format(aiStamp) + " "
	}
	return head
}

// aiSelect returns the newest of the picked lines that fit in one answer, oldest first.
func aiSelect(lines []aiLine, out *AILogs, more string) []string {
	slices.SortStableFunc(lines, func(a, b aiLine) int { return a.at.Compare(b.at) })
	var given []string
	size := 0
	for i := len(lines) - 1; i >= 0; i-- {
		s := aiHead(lines[i]) + lines[i].text
		if len(given) >= aiMaxLines || size+len(s) > aiMaxBytes {
			if more == aiMore && lines[i].at.IsZero() {
				more = aiMoreUntimed
			}
			out.note("%s", more)
			break
		}
		size += len(s) + 1
		given = append(given, s)
	}
	slices.Reverse(given)
	return given
}

// AIDeployLog gives the end of one deploy's kept log.
func (l *LiveLogs) AIDeployLog(ctx context.Context, project, app string, number int) (AILogs, error) {
	var out AILogs
	release, err := l.aiStart()
	if err != nil {
		return out, err
	}
	defer release()
	var service, deploy int64
	var server sql.NullString
	err = l.DB.R.QueryRowContext(ctx, `SELECT s.id, d.id, p.server_name FROM deploys d JOIN services s ON s.id = d.service_id
		JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND s.name = ? AND d.number = ?`, project, app, number).Scan(&service, &deploy, &server)
	if errors.Is(err, sql.ErrNoRows) {
		return out, actions.NotFound("no deploy #%d of %s in this project", number, agent.CleanText(app, 64))
	}
	if err != nil {
		return out, err
	}
	out.Remote = server.Valid
	rd, err := l.aiRedactor(ctx, project)
	if err != nil {
		out.note("%s", noSecretsNote(err))
		return out, nil
	}
	text, truncated, err := l.Deploys.readWith(service, deploy, rd)
	switch {
	case errors.Is(err, ErrNoLog):
		out.note("No log is kept for this deploy. The log of the live version is kept when a newer one replaces it: search_logs reads its output now.")
		return out, nil
	case errors.Is(err, ErrLogBusy):
		return out, actions.Unavailable("deploy logs are being read right now; try again in a moment")
	case err != nil:
		return out, actions.Unavailable("the log of this deploy could not be read")
	}
	if truncated {
		out.note("The kept log was cut at 1 MiB.")
	}
	var pem pemFilter
	long := 0
	lines, first := withoutFirstOutput(strings.Split(strings.TrimRight(text, "\n"), "\n"))
	if first != "" {
		out.note("The first line of the kept output is left out: it can be the second half of a longer one.")
		pem.long(first) // it can still open a key block
	}
	for _, line := range lines {
		out.Read++
		if len(line) > aiLongLine {
			long++
			pem.long(line)
			continue
		}
		pem.feed(aiLine{text: cleanRaw(line)})
	}
	if long > 0 {
		out.note("%d lines over 64 KiB were dropped.", long)
	}
	out.noteKeys(pem.dropped)
	out.Lines = l.aiGive(ctx, pem.kept, rd, "", &out)
	return out, nil
}

// AITrace gives the line of the request log with an ID and the lines of output that hold
// it. Only the projects named are looked at: an ID of another one is "not found", as an
// unknown one is. No visitor address, user agent or country is given.
func (l *LiveLogs) AITrace(ctx context.Context, projects []string, id string) (AILogs, error) {
	var out AILogs
	if !reqlog.IsID(id) {
		return out, actions.InvalidInput("a request ID is 32 hex characters")
	}
	release, err := l.aiStart()
	if err != nil {
		return out, err
	}
	defer release()
	g := l.requests
	if g == nil {
		return out, actions.Unavailable("request logs are not available on this server")
	}
	limit := l.aiReadFor
	if limit == 0 {
		limit = aiReadTime
	}
	rctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	unread := func(ref string) { out.note("The request log of %s was not read to the end.", ref) }
	at := idTime(id)
	for _, project := range projects {
		refs, err := stringsOf(ctx, l.DB.R, `SELECT p.name || '/' || s.name FROM app_guard x JOIN services s ON s.id = x.service_id
			JOIN projects p ON p.id = s.project_id WHERE p.name = ? AND x.log_mode <> 'off' ORDER BY s.name`, project)
		if err != nil {
			return out, err
		}
		if len(refs) == 0 {
			continue
		}
		// No redactor is made for a log that there is no time to read.
		if rctx.Err() != nil {
			for _, ref := range refs {
				unread(ref)
			}
			continue
		}
		rd, err := l.aiRedactor(ctx, project)
		if err != nil {
			out.note("The request logs of %s were not read. %s", project, noSecretsNote(err))
			continue
		}
		for _, ref := range refs {
			// "Not found" is only said after every log was searched to its end.
			if rctx.Err() != nil {
				unread(ref)
				continue
			}
			a, err := g.requestApp(rctx, ref)
			if err != nil {
				return out, err
			}
			a.rd = rd
			sc, err := g.scanLog(rctx, a, reqlog.ReadArgs{ID: id, From: at.Add(-2 * time.Second).UnixMilli()}, false, 1, 0, nil)
			if err != nil && rctx.Err() != nil {
				unread(ref)
				continue
			}
			if err != nil {
				var ue *actions.UserError
				if !errors.As(err, &ue) {
					return out, err
				}
				out.note("The request log of %s was not read: %s", ref, ue.Msg)
				continue
			}
			if len(sc.lines) == 0 {
				if sc.stoppedEarly || rctx.Err() != nil {
					unread(ref)
				}
				continue
			}
			line := sc.lines[0]
			line.Address, line.UserAgent, line.Country, line.CFCountry, line.Ray = "", "", "", "", ""
			request := ref + " request log: " + agent.CleanLogText(aiClean(line.text(), rd), aiLineCut)
			_, app, _ := strings.Cut(ref, "/")
			out.Remote = a.server != ""
			out.note("The request was to %s of %s. %s", app, project, forwardNote)
			lines, err := l.aiAround(rctx, project, at, line, rd, id, &out)
			if err != nil {
				var ue *actions.UserError
				if !errors.As(err, &ue) {
					return out, err
				}
				out.note("The output was not searched: %s", ue.Msg)
			}
			out.Lines = append([]string{request}, aiSelect(lines, &out, aiMore)...)
			return out, nil
		}
	}
	// Said of the token's projects whatever the ID, so it tells nothing about it.
	unlogged, err := l.aiUnlogged(ctx, projects)
	if err != nil {
		return out, err
	}
	if len(out.Notes) > 0 {
		out.Notes = append(out.Notes, unlogged...)
		return out, nil // a log that was not read could hold it
	}
	return out, actions.NotFound("%s", strings.Join(append([]string{"no request with this ID in the projects of this token."}, unlogged...), " "))
}

// aiAround reads the output from 2 s before the request to 2 s after its end. When that
// cannot be read, the newest output is, and the answer's "back to" says how far it goes.
func (l *LiveLogs) aiAround(ctx context.Context, project string, at time.Time, request RequestLine, rd *redact.Redactor, id string, out *AILogs) ([]aiLine, error) {
	start, end := at, at
	if ended, err := time.Parse(time.RFC3339Nano, request.Time); err == nil {
		end = ended
		if began := ended.Add(-time.Duration(request.Millis) * time.Millisecond); began.Before(start) {
			start = began
		}
	}
	span := aiSpan{since: start.Add(-2 * time.Second), until: end.Add(2 * time.Second)}
	span.from = span.since
	// A copy, so that nothing of a read that was given up is said twice.
	try := *out
	try.Notes = slices.Clone(out.Notes)
	lines, err := l.aiOutput(ctx, project, "", span, rd, id, &try)
	var ue *actions.UserError
	if err != nil && !errors.As(err, &ue) {
		return nil, err
	}
	if err == nil && !try.noPast {
		*out = try
		return lines, nil
	}
	// The first read gave no line, so two are never held at once.
	lines, err = l.aiOutput(ctx, project, "", aiSpan{from: span.from}, rd, id, out)
	if err == nil {
		out.note("The output around the time of the request could not be read, so only the newest output was searched.")
	}
	return lines, err
}

// aiUnlogged names the apps of the projects whose request log cannot hold every request.
func (l *LiveLogs) aiUnlogged(ctx context.Context, projects []string) (notes []string, err error) {
	var none, errorsOnly []string
	for _, project := range projects {
		err := queryEach(ctx, l.DB.R, `SELECT p.name || '/' || s.name, ifnull(x.log_mode, 'off') FROM services s JOIN projects p ON p.id = s.project_id
			LEFT JOIN app_guard x ON x.service_id = s.id WHERE p.name = ? ORDER BY s.name`, []any{project}, func(rows *sql.Rows) error {
			var ref, mode string
			if err := rows.Scan(&ref, &mode); err != nil {
				return err
			}
			switch mode {
			case "off":
				none = append(none, ref)
			case "errors":
				errorsOnly = append(errorsOnly, ref)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for _, n := range []struct {
		says string
		apps []string
	}{{"No request log is kept for", none}, {"Only requests that failed are logged for", errorsOnly}} {
		if len(n.apps) == 0 {
			continue
		}
		if more := len(n.apps) - aiMaxContainers; more > 0 {
			n.apps = append(n.apps[:aiMaxContainers], fmt.Sprintf("%d more", more))
		}
		notes = append(notes, n.says+" "+strings.Join(n.apps, ", ")+".")
	}
	return notes, nil
}
