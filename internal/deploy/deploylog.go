package deploy

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
	"github.com/Docker-Hunterpedia/serverdock/internal/redact"
	"github.com/Docker-Hunterpedia/serverdock/internal/statebackup"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Deploy logs (plan 0004 step 11).
//
// DATA/deploy-logs/<service id>/<deploy id>.log.gz, mode 0600 in a 0700 directory:
// a header (the deploy, its image, its times), the stage lines, and the tail of the
// container's output (the agent's `logs` op with follow:false, tail:2000), read up
// to LogMaxBytes. It is written when a container of the deploy is about to be
// removed (the candidate of a failed deploy, the previous version after a success,
// an orphan the resync removes), streamed through a pooled gzip writer into a
// temporary file that is renamed into place: no whole-log buffer, and a reader never
// sees a half-written file. The newest LogKeep deploys of a service keep a file;
// older files are deleted when a deploy finishes (no timer).
//
// Container output is sensitive (many images print a generated password at first
// start), so the files are private, deploys.log needs write scope for a token, and
// the text it returns is cleaned (agent.CleanLogText). The directory is not in
// datadir.SecretPaths: that list holds ServerDock's own secrets.

const (
	// LogTail is the number of lines asked of the container's log.
	LogTail = 2000
	// LogMaxBytes caps the uncompressed container output of one deploy log, and what a
	// read returns of the decompressed file.
	LogMaxBytes = 1 << 20
	// LogKeep is how many of a service's newest deploys keep a log.
	LogKeep = 10
	// NoLogMessage is what an older deploy shows.
	NoLogMessage = "Log no longer kept (only the last 10 deploys keep logs)"

	logFileSuffix = ".log.gz"
	logTmpPrefix  = ".log-"
	logTmpSuffix  = ".tmp"
	logTmpMaxAge  = 10 * time.Minute
	agentErrLine  = "serverdock-agent: "
)

// ErrLogBusy means MaxLogReads reads are already running.
var ErrLogBusy = errors.New("deploy: log reads are busy")

// MaxLogReads is how many deploy logs are read at once: a read holds a few MiB.
const MaxLogReads = 2

// logReadWait is how long a read waits for a slot before it says it is busy.
const logReadWait = 500 * time.Millisecond

// ErrNoLog means the deploy has no log file.
var ErrNoLog = errors.New("deploy: no log file")

// LogSource opens a container's log without following it: *hub.Session's LogsOnce.
type LogSource interface {
	LogsOnce(ctx context.Context, container string, tail int) (io.ReadCloser, error)
}

// srcOf is where a container's tail is read from: the lease the context carries (a job or a sync
// of an enrolled server: that server's own session, bound to it), else this server's.
func (l *DeployLogs) srcOf(ctx context.Context) LogSource {
	if ls, ok := ctx.Value(leaseKey{}).(*Lease); ok && ls != nil && ls.caller != nil {
		return ls
	}
	if l.Src == nil {
		return nil
	}
	return l.Src
}

// DeployLogs keeps and reads the deploy logs.
type DeployLogs struct {
	Root string // DATA/deploy-logs (absolute)
	DB   *store.Store
	Src  LogSource
	Log  *slog.Logger
	Now  func() time.Time
	// Secrets, if set, gives the Redactor of a deploy (plan 0005 step 5): what Keep
	// writes and what ReadRedacted returns have those secrets removed, and a
	// failure to gather them fails closed (no log is kept, no log is shown). Nil
	// keeps the M3a behaviour; step 7 sets it when env versions can exist.
	Secrets SecretsFunc

	semOnce sync.Once
	sem     chan struct{}
}

func (l *DeployLogs) acquire() bool {
	l.semOnce.Do(func() { l.sem = make(chan struct{}, MaxLogReads) })
	select {
	case l.sem <- struct{}{}:
		return true
	default:
	}
	t := time.NewTimer(logReadWait)
	defer t.Stop()
	select {
	case l.sem <- struct{}{}:
		return true
	case <-t.C:
		return false
	}
}

func (l *DeployLogs) release() { <-l.sem }

// Sweep removes the directories under the root that belong to no service (a crash
// between a delete's rows and its removeLogs, or a log written for a service deleted
// meanwhile). Only names that are positive decimal ids are looked at, each through
// the same one-level checks as everything else; a link is removed as a link.
func (l *DeployLogs) Sweep(ctx context.Context) {
	if l == nil || l.Root == "" || l.DB == nil || !plainDirs(l.Root) {
		return
	}
	ents, err := os.ReadDir(l.Root)
	if err != nil {
		return
	}
	// Plan 0054: the logs of an app added after a restored backup stay.
	marks, err := statebackup.ReadMarks(ctx, l.DB.R)
	if err != nil {
		l.warn("the marks of a restore could not be read; no deploy log is removed", err)
		return
	}
	for _, e := range ents {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil || id < 1 || id <= marks.Service || strconv.FormatInt(id, 10) != e.Name() {
			continue
		}
		var exists bool
		if err := l.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ?)`, id).Scan(&exists); err != nil || exists {
			continue
		}
		if err := removeLogs(l.Root, id); err != nil {
			l.warn("a deploy-log directory of a deleted service could not be removed", err)
		}
	}
}

var (
	gzPool  = sync.Pool{New: func() any { w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed); return w }}
	bufPool = sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}
)

func (l *DeployLogs) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// logFile is <root>/<service id>/<deploy id>.log.gz, validated: ids are positive
// integers and the file is exactly one level under its service's directory.
func logFile(root string, service, deploy int64) (string, error) {
	dir, err := safeLogDir(root, service)
	if err != nil {
		return "", err
	}
	if deploy < 1 {
		return "", errors.New("not a deploy id")
	}
	name := strconv.FormatInt(deploy, 10) + logFileSuffix
	p := filepath.Join(dir, name)
	if filepath.Dir(p) != dir || filepath.Base(p) != name {
		return "", errors.New("the deploy log is outside its directory")
	}
	return p, nil
}

// ensureDir creates the root and the service's directory (0700, whatever the
// umask: a mode is only ever tightened by it, and Chmod fixes a directory made
// earlier by something else) and refuses a link in either place.
func ensureDir(root string, service int64) (string, error) {
	dir, err := safeLogDir(root, service)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", err
	}
	for _, d := range []string{root, dir} {
		if d == dir {
			if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return "", err
			}
		}
		fi, err := os.Lstat(d)
		if err != nil {
			return "", err
		}
		if !fi.IsDir() { // a symlink or a file in the way: never followed
			return "", errors.New("the deploy-log directory is not a plain directory")
		}
		if fi.Mode().Perm() != 0o700 {
			if err := os.Chmod(d, 0o700); err != nil {
				return "", err
			}
		}
	}
	return dir, nil
}

type deployHead struct {
	service                       int64
	number                        int
	kind, status, stage           string
	project, name                 string
	snapshot                      string
	imageID, digest, reason, code sql.NullString
	created                       string
	started, finished, committed  sql.NullString
}

func (l *DeployLogs) head(ctx context.Context, deploy int64) (deployHead, error) {
	var h deployHead
	err := l.DB.R.QueryRowContext(ctx, `SELECT d.service_id, d.number, d.kind, d.status, COALESCE(d.stage, ''), d.snapshot_json, d.image_id, d.repo_digest,
		d.reason_code, d.reason, d.created_at, d.started_at, d.finished_at, d.committed_at, p.name, s.name
		FROM deploys d JOIN services s ON s.id = d.service_id JOIN projects p ON p.id = s.project_id WHERE d.id = ?`, deploy).
		Scan(&h.service, &h.number, &h.kind, &h.status, &h.stage, &h.snapshot, &h.imageID, &h.digest, &h.code, &h.reason, &h.created, &h.started, &h.finished, &h.committed, &h.project, &h.name)
	return h, err
}

// ErrOlderDeploy is why Keep skips a deploy outside its service's newest LogKeep:
// that is not a failure worth a note on a deploy's stage.
var ErrOlderDeploy = errors.New("an older deploy: only the last 10 keep logs")

// maxTailRounds is how many times a cut tail is asked for again with fewer lines.
const maxTailRounds = 4

// Keep writes the log of deploy, with the tail of container's output, if the
// deploy is one of its service's newest LogKeep. A failure is returned for the
// caller to report ("log not kept: <reason>"); nothing here can fail a deploy.
//
// There is one file per deploy: a second container of the same deploy (a retried
// attempt) replaces the first, and the header names the container whose output the
// file holds. Of the several containers of one attempt the callers keep one
// (logContainer).
func (l *DeployLogs) Keep(ctx context.Context, deploy int64, container string) error {
	return l.KeepWithNote(ctx, deploy, container, "")
}

// KeepWithNote is Keep with a line for the header: why the attempt failed (the stage
// rows do not say yet when a candidate is removed).
func (l *DeployLogs) KeepWithNote(ctx context.Context, deploy int64, container, note string) (err error) {
	// Keeping a log must never take a clean-up down with it: a panic here is an error.
	defer func() {
		if p := recover(); p != nil {
			err = errors.New("an internal error while keeping the log")
		}
	}()
	if l == nil || l.Root == "" || l.srcOf(ctx) == nil || l.DB == nil {
		return errors.New("deploy logs are not kept on this server")
	}
	if !agent.ValidContainerID(container) {
		return errors.New("not a container id")
	}
	h, err := l.head(ctx, deploy)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("the deploy is not in the database")
		}
		return errors.New("the deploy could not be read")
	}
	var recent bool
	if err := l.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM (SELECT id FROM deploys WHERE service_id = ? ORDER BY number DESC LIMIT ?) WHERE id = ?)`,
		h.service, LogKeep, deploy).Scan(&recent); err != nil {
		return errors.New("the service's deploys could not be read")
	}
	if !recent {
		return ErrOlderDeploy
	}
	var rd *redact.Redactor
	if l.Secrets != nil {
		if rd, err = l.Secrets(ctx, deploy); err != nil {
			return ErrSecretsUnavailable // fail closed: no file is written
		}
	}
	final, err := logFile(l.Root, h.service, deploy)
	if err != nil {
		return err
	}
	stages, err := l.stageLines(ctx, deploy)
	if err != nil {
		return errors.New("the deploy's stages could not be read")
	}
	instance := l.instanceOf(ctx, deploy, container)
	buf := bufPool.Get().(*[]byte)
	defer bufPool.Put(buf)
	// Open the container's log before anything is created: a container that is gone
	// leaves no file.
	src, first, err := l.openTail(ctx, container, LogTail, *buf)
	if err != nil {
		return err
	}
	defer func() {
		if src != nil {
			src.Close()
		}
	}()
	dir, err := ensureDir(l.Root, h.service)
	if err != nil {
		return fmt.Errorf("the log directory is not usable: %s", cleanErr(err))
	}
	tmp, err := os.CreateTemp(dir, logTmpPrefix+"*"+logTmpSuffix) // mode 0600
	if err != nil {
		return fmt.Errorf("the log file could not be created: %s", cleanErr(err))
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
			os.Remove(dir) // only if it is empty: a service deleted meanwhile leaves nothing
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return fmt.Errorf("the log file could not be written: %s", cleanErr(err))
	}
	gz := gzPool.Get().(*gzip.Writer)
	defer gzPool.Put(gz)

	// The whole file is at most LogMaxBytes uncompressed (what a read returns): the
	// output gets what the header and the cut marker leave. When the tail does not fit
	// it is the NEWEST lines that matter, so the file is rewritten from a shorter tail
	// (the number of lines that fitted, halved at most) rather than cut at its end.
	tail := LogTail
	missing := ""
	// Docker's tail counts pieces of 16 KiB, not lines: a full tail can begin in the middle
	// of a line, where half a secret would no longer be found (plan 0047).
	skipFirst := false
	for round, again := 0, false; ; again = true {
		if again {
			src.Close()
			src = nil // the deferred close must not see a closed or failed stream
			next, n, err := l.openTail(ctx, container, tail, *buf)
			if err != nil {
				return err
			}
			src, first = next, n
			if _, err := tmp.Seek(0, io.SeekStart); err != nil {
				return fmt.Errorf("the log file could not be written: %s", cleanErr(err))
			}
			if err := tmp.Truncate(0); err != nil {
				return fmt.Errorf("the log file could not be written: %s", cleanErr(err))
			}
		}
		gz.Reset(tmp)
		cw := &countWriter{w: gz}
		last := round == maxTailRounds || tail == 1
		l.writeHead(ctx, cw, rd, h, stages, container, instance, note)
		_, _ = fmt.Fprintf(cw, logOutputHead+" (the newest %d lines at most; %d KiB in all) ---\n", tail, LogMaxBytes>>10)
		if skipFirst {
			_, _ = fmt.Fprint(cw, logSkippedNote+"\n")
		}
		room := LogMaxBytes - cw.n - cutMarkerRoom
		if room < int64(first) {
			return errors.New("the deploy's header is too large")
		}
		lc := &lineCounter{w: cw}
		rw := rd.Writer(lc) // secrets are removed before a byte reaches the file, across chunk boundaries
		pieces := &pieceCounter{r: io.MultiReader(bytes.NewReader(bytes.Clone((*buf)[:first])), src)}
		var out io.Reader = pieces
		if skipFirst {
			out = &afterFirstLine{r: pieces}
		}
		n, err := io.CopyBuffer(rw, struct{ io.Reader }{io.LimitReader(out, room)}, *buf)
		cut := false
		if err == nil && n >= room {
			var one [1]byte
			m, _ := io.ReadAtLeast(out, one[:], 1)
			cut = m > 0
		}
		// The connection to the server ended: what came is kept, its end as that of a cut.
		broken := errors.Is(err, io.ErrUnexpectedEOF)
		if broken {
			err = nil
		}
		// An agent leaves out a long line that has not ended, so a full tail can come short by
		// that line's pieces.
		if err == nil && !cut && !broken && !skipFirst && pieces.count() >= tail-min(10, tail/4) {
			skipFirst = true // read once more: it shows only now that the tail was full
			continue
		}
		// Docker cuts a line at 16 KiB: one that stops right there has not ended, and an agent
		// that is not up to date gives it all the same.
		half := !cut && !broken && pieces.cur > 0 && pieces.cur%dockerPartial == 0
		if err == nil {
			// The source was cut at the cap: what the writer holds back may be the start
			// of a secret whose end was cut off, so it is dropped, not flushed.
			if cut || broken || half {
				err = rw.CloseTruncated()
			} else {
				err = rw.Close()
			}
		}
		if err != nil {
			var we *writeError
			if errors.As(err, &we) {
				return fmt.Errorf("the log file could not be written: %s", cleanErr(we.err))
			}
			return fmt.Errorf("the container's log could not be read: %s", cleanErr(err))
		}
		if broken {
			_, _ = fmt.Fprint(cw, "\n"+logBrokenNote+"\n")
		}
		if half {
			_, _ = fmt.Fprint(cw, "\n"+logHalfNote+"\n")
		}
		if cut && !last && !broken {
			// Ask again for as many lines as fitted, at most half of this round's.
			tail = max(1, min(lc.lines, tail/2))
			skipFirst = skipFirst || lc.lines > 1 // fewer lines than there are: a full tail
			round++
			continue
		}
		if cut {
			if tail == 1 {
				missing = "the newest line is longer than the cap: only its start is kept"
			} else {
				missing = "the newest lines did not fit: the oldest of the asked lines are kept and the newest are missing"
			}
			fmt.Fprintf(cw, "\n--- output cut at %d KiB: %s ---\n", LogMaxBytes>>10, missing)
		}
		if cw.err != nil {
			return fmt.Errorf("the log file could not be written: %s", cleanErr(cw.err))
		}
		if err := gz.Close(); err != nil {
			return fmt.Errorf("the log file could not be written: %s", cleanErr(err))
		}
		break
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("the log file could not be written: %s", cleanErr(err))
	}
	// A service deleted while this ran must not get its directory back.
	var exists bool
	if err := l.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM services WHERE id = ?)`, h.service).Scan(&exists); err != nil || !exists {
		return errors.New("the service was deleted")
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return fmt.Errorf("the log file could not be put in place: %s", cleanErr(err))
	}
	ok = true
	return nil
}

// The heading of the container's output in a kept log, and the line after it that says its
// first line is already left out.
const (
	logOutputHead  = "--- container output"
	logSkippedNote = "--- the first of these lines is left out: it can be the end of a longer one ---"
)

// withoutFirstOutput leaves out the first line of the output in a kept log that does not say
// it was left out when it was kept: a log kept before ServerDock did that can begin with the
// second half of a cut line (plan 0047). dropped is that line, "" for none.
func withoutFirstOutput(lines []string) (kept []string, dropped string) {
	for i, line := range lines {
		if !strings.HasPrefix(line, logOutputHead) {
			continue
		}
		if i+1 >= len(lines) || lines[i+1] == logSkippedNote {
			break
		}
		first := lines[i+1]
		return slices.Delete(lines, i+1, i+2), first
	}
	return lines, ""
}

// pieceCounter counts the entries of Docker's log in what is read through it.
type pieceCounter struct {
	r         io.Reader
	done, cur int // the pieces of the ended lines; the bytes of the line that has not ended
}

func (c *pieceCounter) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	for b := p[:n]; len(b) > 0; {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			c.cur += len(b)
			break
		}
		c.done += (c.cur + i + 1 + dockerPartial - 1) / dockerPartial
		c.cur, b = 0, b[i+1:]
	}
	return n, err
}

func (c *pieceCounter) count() int { return c.done + (c.cur+dockerPartial-1)/dockerPartial }

// afterFirstLine gives what follows the first line break of r.
type afterFirstLine struct {
	r    io.Reader
	past bool
}

func (a *afterFirstLine) Read(p []byte) (int, error) {
	for {
		n, err := a.r.Read(p)
		if a.past {
			return n, err
		}
		if i := bytes.IndexByte(p[:n], '\n'); i >= 0 {
			a.past = true
			return copy(p, p[i+1:n]), err
		}
		if err != nil {
			return 0, err
		}
	}
}

// openTail asks the agent for the newest tail lines of the container's output and
// reads the first bytes: the agent reports a failure as one line in the stream, which
// must not be kept as output. first is how many bytes of buf were read.
func (l *DeployLogs) openTail(ctx context.Context, container string, tail int, buf []byte) (io.ReadCloser, int, error) {
	src, err := l.srcOf(ctx).LogsOnce(ctx, container, tail)
	if err != nil {
		return nil, 0, fmt.Errorf("the container's log could not be read: %s", cleanErr(err))
	}
	src = struct {
		io.Reader
		io.Closer
	}{agent.WithoutHalfLine(src), src}
	first, err := io.ReadFull(src, buf[:len(agentErrLine)])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		src.Close()
		return nil, 0, fmt.Errorf("the container's log could not be read: %s", cleanErr(err))
	}
	if bytes.HasPrefix(buf[:first], []byte(agentErrLine)) {
		src.Close()
		return nil, 0, errors.New("the container's log could not be read: Docker did not return it")
	}
	return src, first, nil
}

// logHalfNote marks a log whose last line had not ended where Docker had cut it.
const logHalfNote = "--- the last line had not ended: its end is left out ---"

// logBrokenNote marks a log whose read ended with the connection.
const logBrokenNote = "--- the connection to this server ended while the log was read: the newest output is missing ---"

// cutMarkerRoom is what the marker of a cut output needs.
const cutMarkerRoom = 256

// writeError marks an error of the file side of a copy (a full disk), as opposed to
// one of the container's log stream.
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// countWriter counts what is written through it and remembers its first error.
type countWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	if err != nil {
		if c.err == nil {
			c.err = err
		}
		return n, &writeError{err}
	}
	return n, nil
}

// lineCounter counts the newlines that pass through it.
type lineCounter struct {
	w     io.Writer
	lines int
}

func (c *lineCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.lines += bytes.Count(p[:n], []byte{'\n'})
	return n, err
}

func cleanErr(err error) string {
	return agent.CleanText(err.Error(), 120)
}

func (l *DeployLogs) stageLines(ctx context.Context, deploy int64) ([]string, error) {
	rows, err := l.DB.R.QueryContext(ctx, `SELECT stage, state, started_at, finished_at, detail FROM deploy_stages WHERE deploy_id = ? ORDER BY rowid`, deploy)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var stage, state string
		var started, finished, detail sql.NullString
		if err := rows.Scan(&stage, &state, &started, &finished, &detail); err != nil {
			return nil, err
		}
		line := fmt.Sprintf("stage %-12s %-8s", stage, state)
		if started.Valid {
			line += " from " + started.String
		}
		if finished.Valid {
			line += " to " + finished.String
		}
		if detail.String != "" {
			line += ": " + detail.String
		}
		out = append(out, agent.CleanText(line, 400))
	}
	return out, rows.Err()
}

// containerInspector is what of the log source can say which container an id is.
type containerInspector interface {
	ContainerInspect(ctx context.Context, id string) (agentops.ContainerState, error)
}

// instanceOf is which container of a version of several this one is ("web.2"), "" for a
// version with one and whenever it cannot be told: the header then has the id alone.
func (l *DeployLogs) instanceOf(ctx context.Context, deploy int64, container string) string {
	wanted, err := versionInstances(ctx, l.DB.R, deploy)
	if err != nil || len(wanted) < 2 {
		return ""
	}
	var from containerInspector
	if ls, ok := ctx.Value(leaseKey{}).(*Lease); ok && ls != nil && ls.caller != nil {
		from = ls.Ops
	} else if i, ok := l.Src.(containerInspector); ok {
		from = i
	}
	if from == nil {
		return ""
	}
	ictx, cancel := context.WithTimeout(ctx, runtimeInspectTimeout)
	defer cancel()
	st, err := from.ContainerInspect(ictx, container)
	if err != nil {
		return ""
	}
	for _, w := range wanted {
		if w.ip == st.ConfiguredIP {
			return w.label()
		}
	}
	return ""
}

func (l *DeployLogs) writeHead(_ context.Context, w io.Writer, rd *redact.Redactor, h deployHead, stages []string, container, instance, note string) {
	// Clean first, then redact, then cut: a secret with a control character inside
	// would otherwise be rebuilt by the clean, and a cut first could split one.
	c := func(s string) string { return cleanRedactCut(rd, s, 300) }
	image := ""
	if snap, err := ParseSnapshot(h.snapshot); err == nil {
		image = snap.ImageRef
	}
	fmt.Fprintf(w, "ServerDock deploy log\nservice: %s\ndeploy: #%d (%s)\nimage: %s\n", c(h.project+"/"+h.name), h.number, c(h.kind), c(image))
	fmt.Fprintf(w, "image id: %s\ndigest: %s\n", c(h.imageID.String), c(h.digest.String))
	fmt.Fprintf(w, "status when this log was kept: %s %s\n", c(h.status), c(h.stage))
	fmt.Fprintf(w, "created: %s\nstarted: %s\nfinished: %s\nonce live since: %s\nlog kept at: %s\n",
		c(h.created), c(h.started.String), c(h.finished.String), c(h.committed.String), l.now().UTC().Format(time.RFC3339))
	if h.reason.Valid {
		fmt.Fprintf(w, "reason: %s %s\n", c(h.code.String), c(h.reason.String))
	}
	who := c(container[:min(len(container), 12)])
	if instance != "" {
		who += " (" + c(instance) + ")"
	}
	fmt.Fprintf(w, "container: %s\n", who)
	if note != "" {
		fmt.Fprintf(w, "this attempt: %s\n", c(note))
	}
	for _, s := range stages {
		fmt.Fprintln(w, cleanRedactCut(rd, s, 1<<10))
	}
}

// cleanWide is the least cap of the first clean in cleanRedactCut: well above any
// text a reason, a detail or a header line is cut to.
const cleanWide = 1 << 20

// wideCap is the cap of the first clean of a text of len(s) bytes: at least
// cleanWide, and never less than three times the text, because each invalid byte
// becomes a 3-byte U+FFFD and a clean that reached its cap would cut the tail before
// the redaction saw it (the same reason read() uses 3*len). A text longer than 1 MiB
// is therefore never cut by the first clean.
func wideCap(n int) int { return max(cleanWide, 3*n) }

// cleanRedactCut makes text safe to store: it is cleaned (with a wide cap), then the
// secrets are removed, then it is cut to max. The order is the point: redacting
// first lets the clean rebuild a secret that had a control or bidirectional
// character inside it, and cutting first can split a secret.
func cleanRedactCut(rd *redact.Redactor, s string, max int) string {
	return agent.CleanText(rd.String(agent.CleanText(s, wideCap(len(s)))), max)
}

// readUnredacted returns the log of a deploy as text: the decompressed file read
// through a 1 MiB limit (a hostile file cannot expand in memory), cleaned of control
// and bidirectional characters. truncated is true when the file held more. It is NOT
// exported: nothing outside this file may show a log without the redaction
// (ReadRedacted); only the tests that look at the file's own format call it.
func (l *DeployLogs) readUnredacted(service, deploy int64) (text string, truncated bool, err error) {
	return l.read(service, deploy, nil)
}

// ReadRedacted returns the log of a deploy with the deploy's secrets removed from the
// text BEFORE it is cut to LogMaxBytes (a secret split by the cut would otherwise
// leak its start), cleaned of control and bidirectional characters. truncated is true
// when the file held more. If the secrets cannot be gathered (or no hook is set) it
// returns ErrSecretsUnavailable and reads nothing ("the log cannot be shown safely
// right now"): it never falls back to the raw text.
func (l *DeployLogs) ReadRedacted(ctx context.Context, service, deploy int64) (string, bool, error) {
	if l == nil || l.Root == "" {
		return "", false, ErrNoLog // logs are not kept on this server: nothing to hide
	}
	// A deploy with no log file has nothing to hide: say so before the secrets are
	// gathered (a deploy that never ran a container, or one whose record cannot be
	// read, must still be told "no log", not "cannot be shown safely"). The file is
	// looked at again by read().
	if p, err := logFile(l.Root, service, deploy); err == nil {
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			return "", false, ErrNoLog
		}
	}
	if l.Secrets == nil {
		return "", false, ErrSecretsUnavailable
	}
	// The secrets are gathered INSIDE the read's slot: a read that would be refused as
	// busy must not have decrypted anything first.
	return l.read(service, deploy, func() (*redact.Redactor, error) {
		rd, err := l.Secrets(ctx, deploy)
		if err != nil {
			return nil, ErrSecretsUnavailable
		}
		return rd, nil
	})
}

// readWith is ReadRedacted with the caller's redactor, which holds all that the deploy's own
// does: one redactor from the start, so that no part of a longer secret is left by a
// shorter one.
func (l *DeployLogs) readWith(service, deploy int64, rd *redact.Redactor) (string, bool, error) {
	return l.read(service, deploy, func() (*redact.Redactor, error) { return rd, nil })
}

func (l *DeployLogs) read(service, deploy int64, getRD func() (*redact.Redactor, error)) (text string, truncated bool, err error) {
	if l == nil || l.Root == "" {
		return "", false, ErrNoLog
	}
	p, err := logFile(l.Root, service, deploy)
	if err != nil {
		return "", false, err
	}
	if !l.acquire() {
		return "", false, ErrLogBusy
	}
	defer l.release()
	var rd *redact.Redactor
	if getRD != nil {
		if rd, err = getRD(); err != nil {
			return "", false, err
		}
	}
	if !plainDirs(l.Root, filepath.Dir(p)) {
		return "", false, ErrNoLog
	}
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, ErrNoLog
	}
	if err != nil { // a symlink in the file's place is refused here
		return "", false, errors.New("the log file is not readable")
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", false, errors.New("the log file is not readable")
	}
	// How much the file holds once decompressed: the last four bytes of a gzip file
	// (so the buffer is sized once, not grown by doubling).
	hint := int64(64 << 10)
	if fi, err := f.Stat(); err == nil && fi.Size() > 4 {
		var tail [4]byte
		if _, err := f.ReadAt(tail[:], fi.Size()-4); err == nil {
			hint = int64(binary.LittleEndian.Uint32(tail[:]))
		}
	}
	zr, err := gzip.NewReader(io.LimitReader(f, 4*LogMaxBytes))
	if err != nil {
		return "", false, errors.New("the log file is damaged")
	}
	// With secrets to hide, read past the cap by the longest form, so a secret that
	// straddles the cap is whole when it is redacted (the cut comes after).
	room := int64(LogMaxBytes + 1)
	if rd != nil {
		room += int64(rd.MaxLen())
	}
	var buf bytes.Buffer
	buf.Grow(int(min(max(hint, 512), room)))
	_, err = buf.ReadFrom(io.LimitReader(zr, room))
	if err != nil && buf.Len() == 0 {
		return "", false, errors.New("the log file is damaged")
	}
	b := buf.Bytes()
	// Whether more may exist is judged before the colour codes go, which makes the text shorter.
	// They go before the redaction: one could stand between a key and its value.
	hit := int64(len(b)) >= room
	if bytes.IndexByte(b, 0x1b) >= 0 {
		b = []byte(bundle.StripANSI(string(b)))
	}
	if rd != nil {
		// Clean (wide cap), redact, then cut: the clean must not rebuild a secret and
		// the cut must never fall inside one. The read hit its limit: more may exist.
		// 3*len: each lone invalid byte becomes a 3-byte U+FFFD, so the clean can never reach its cap
		// and cut the tail before the redaction sees it.
		red := rd.String(agent.CleanLogBytes(b, 3*len(b)))
		truncated = hit || len(red) > LogMaxBytes
		// The text can end before the cap (colour codes gone, secrets masked, bytes cleaned),
		// inside a secret the read cut.
		if hit {
			red = red[:max(0, len(red)-rd.MaxLen())]
		}
		if len(red) <= LogMaxBytes && !hit {
			return red, truncated, nil // already clean: a second pass would only copy it
		}
		return agent.CleanLogText(red, LogMaxBytes), truncated, nil
	}
	truncated = hit
	if len(b) > LogMaxBytes {
		b = b[:LogMaxBytes]
	}
	return agent.CleanLogBytes(b, LogMaxBytes), truncated, nil
}

// plainDirs reports whether every path is an existing directory itself, not a link to
// one (Lstat): a link in the place of the root or of a service's directory is never
// followed.
func plainDirs(paths ...string) bool {
	for _, p := range paths {
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
			return false
		}
	}
	return true
}

// Kept lists the deploy ids of a service that have a log file.
func (l *DeployLogs) Kept(service int64) map[int64]bool {
	out := map[int64]bool{}
	if l == nil || l.Root == "" {
		return out
	}
	dir, err := safeLogDir(l.Root, service)
	if err != nil {
		return out
	}
	if !plainDirs(l.Root, dir) {
		return out
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range ents {
		if id, ok := logFileID(e.Name()); ok && e.Type().IsRegular() {
			out[id] = true
		}
	}
	return out
}

func logFileID(name string) (int64, bool) {
	s, ok := strings.CutSuffix(name, logFileSuffix)
	if !ok || s == "" || len(s) > 18 {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(s, 10, 64)
	return id, err == nil && id > 0
}

// Prune deletes the service's log files of deploys that are not among its newest
// LogKeep (and temporary files a crash left behind). The runner calls it when a
// deploy finishes; nothing runs on a timer.
func (l *DeployLogs) Prune(ctx context.Context, service int64) {
	if l == nil || l.Root == "" || l.DB == nil {
		return
	}
	dir, err := safeLogDir(l.Root, service)
	if err != nil {
		return
	}
	if !plainDirs(l.Root, dir) {
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var keep map[int64]bool
	for _, e := range ents {
		name := e.Name()
		path := filepath.Join(dir, name)
		if strings.HasPrefix(name, logTmpPrefix) && strings.HasSuffix(name, logTmpSuffix) {
			if fi, err := e.Info(); err == nil && l.now().Sub(fi.ModTime()) > logTmpMaxAge {
				os.Remove(path)
			}
			continue
		}
		id, ok := logFileID(name)
		if !ok {
			continue
		}
		if keep == nil {
			keep = map[int64]bool{}
			rows, err := l.DB.R.QueryContext(ctx, `SELECT id FROM deploys WHERE service_id = ? ORDER BY number DESC LIMIT ?`, service, LogKeep)
			if err != nil {
				l.warn("deploy logs could not be pruned", err)
				return
			}
			for rows.Next() {
				var d int64
				if rows.Scan(&d) == nil {
					keep[d] = true
				}
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				l.warn("deploy logs could not be pruned", err)
				return
			}
		}
		if !keep[id] {
			if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				l.warn("an old deploy log could not be deleted", err)
			}
		}
	}
}

func (l *DeployLogs) warn(msg string, err error) {
	if l.Log != nil {
		l.Log.Warn(msg, "err", err.Error())
	}
}
