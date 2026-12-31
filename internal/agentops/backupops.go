package agentops

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
)

// The backup ops (plan 0008 D9, ADR 0015). The bytes of a dump never cross the op
// protocol: each op streams Docker exec, gzip, the backup format and S3 in one
// goroutine on the agent side, with one 8 MiB part in memory. The args carry the
// target's secret key and the backup's data key, so every args type hides them from
// String, GoString and %v, and the ops are local-only (never sent to a remote agent).

// S3Target is the S3 part of a backup op's args.
type S3Target struct {
	Endpoint     string `json:"endpoint"`
	Region       string `json:"region"`
	Bucket       string `json:"bucket"`
	AccessKey    string `json:"access_key"`
	SecretKey    string `json:"secret_key"` // secret
	PathStyle    bool   `json:"path_style"`
	AllowHTTP    bool   `json:"allow_http"`
	AllowPrivate bool   `json:"allow_private"`
}

// String, GoString, Format and LogValue keep the secret key out of logs and errors.
func (t S3Target) String() string {
	return fmt.Sprintf("s3{%s, %s}", t.Endpoint, t.Bucket)
}
func (t S3Target) GoString() string           { return t.String() }
func (t S3Target) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, t.String()) }
func (t S3Target) LogValue() slog.Value       { return slog.StringValue(t.String()) }

func (t S3Target) config() stream.S3Config {
	return stream.S3Config{Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, AccessKey: t.AccessKey, SecretKey: t.SecretKey, PathStyle: t.PathStyle, AllowHTTP: t.AllowHTTP}
}

// DumpSpec says how to dump or restore one database inside its container.
type DumpSpec struct {
	Engine string   `json:"engine"` // postgres | mysql | redis
	Cmd    []string `json:"cmd"`    // the dump argv (backup_run), or the restore argv (backup_restore; empty for redis)
	Env    []string `json:"env"`    // NAME=value for the exec; may hold a secret
	// backup_run without an estimate: prints the database's raw size in bytes.
	SizeCmd []string `json:"size_cmd,omitempty"`
	// backup_run of Postgres and MySQL (plan 0067): how long Cmd waits for a locked table,
	// and what asks the database which tables are locked.
	LockWaitS int      `json:"lock_wait_s,omitempty"`
	LockCmd   []string `json:"lock_cmd,omitempty"`
}

// String, GoString, Format and LogValue keep the exec environment out of logs and errors.
func (d DumpSpec) String() string             { return "dump{" + d.Engine + "}" }
func (d DumpSpec) GoString() string           { return d.String() }
func (d DumpSpec) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, d.String()) }
func (d DumpSpec) LogValue() slog.Value       { return slog.StringValue(d.String()) }

// BackupArgs are the args of backup_run, backup_verify and backup_restore.
type BackupArgs struct {
	Container string     `json:"container"` // the live container's full id (run, restore)
	Service   int64      `json:"service"`   // its serverdock.service label must say this
	Target    TargetArgs `json:"target"`
	Key       string     `json:"key"`         // the object key
	DataKey   string     `json:"data_key"`    // base64 of the raw 32-byte data key (secret)
	Wrapped   string     `json:"wrapped_key"` // base64 of the data key sealed by the master key (run only)
	Dump      DumpSpec   `json:"dump"`
	// Verify and restore: what the upload recorded.
	DumpBytes  int64  `json:"dump_bytes,omitempty"`
	DumpSHA256 string `json:"dump_sha256,omitempty"`
	RawBytes   int64  `json:"raw_bytes,omitempty"`
	// Run: the size the copy is expected to have, from the last one; 0: not known.
	Estimate int64 `json:"estimate_bytes,omitempty"`
}

// String, GoString and Format keep the secret key, the data key and the exec
// environment out of any log line or error that prints the args.
func (a BackupArgs) String() string {
	return fmt.Sprintf("backup{service %d, %s, %s}", a.Service, a.Dump.Engine, a.Target)
}
func (a BackupArgs) GoString() string           { return a.String() }
func (a BackupArgs) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, a.String()) }
func (a BackupArgs) LogValue() slog.Value       { return slog.StringValue(a.String()) }

// wire writes the target's secret, which is Hidden from everything else.
func (a BackupArgs) wire() any {
	type plain BackupArgs
	return struct {
		plain
		Target any `json:"target"`
	}{plain(a), a.Target.wire()}
}

// BackupResult is what backup_run and backup_verify return.
type BackupResult struct {
	DumpBytes   int64  `json:"dump_bytes"`   // the gzip stream (what is encrypted)
	DumpSHA256  string `json:"dump_sha256"`  // its SHA-256
	RawBytes    int64  `json:"raw_bytes"`    // the dump before compression
	StoredBytes int64  `json:"stored_bytes"` // the object
	// RawSHA256 is of the dump before compression; only Dumps.Run's caller, which is in this
	// process, sees it.
	RawSHA256 string `json:"-"`
}

var (
	objectKeyRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,511}$`) })
	sha256Re    = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{64}$`) })
)

func (a BackupArgs) check(needContainer bool) ([]byte, error) {
	if needContainer && !dockerapi.ValidFullID(a.Container) {
		return nil, opErr(agent.CodeInvalid, "container must be a full id")
	}
	if err := a.Target.Check(); err != nil {
		return nil, opErr(agent.CodeInvalid, "%v", err)
	}
	if a.Service < 1 {
		return nil, opErr(agent.CodeInvalid, "service must be a positive id")
	}
	if !objectKeyRe().MatchString(a.Key) || strings.Contains(a.Key, "..") || strings.Contains(a.Key, "//") {
		return nil, opErr(agent.CodeInvalid, "bad object key")
	}
	switch a.Dump.Engine {
	case "postgres", "mysql", "redis", "mongodb", "clickhouse":
	default:
		return nil, opErr(agent.CodeInvalid, "bad engine")
	}
	if len(a.Dump.Cmd) > 32 || len(a.Dump.SizeCmd) > 32 || len(a.Dump.Env) > 8 || len(a.Dump.LockCmd) > 32 || a.Dump.LockWaitS < 0 {
		return nil, opErr(agent.CodeInvalid, "bad dump spec")
	}
	key, err := base64.StdEncoding.DecodeString(a.DataKey)
	if err != nil || len(key) != 32 {
		return nil, opErr(agent.CodeInvalid, "bad data key")
	}
	return key, nil
}

// ownContainer checks that the container is this install's and the service's.
func (h *handlers) ownContainer(ctx context.Context, id string, service int64) (dockerapi.ContainerInfo, error) {
	info, err := h.Docker.ContainerInspect(ctx, id)
	if err != nil {
		return info, h.fail(ctx, "container_inspect", err)
	}
	if !ownedLabels(info.Labels, info.LabelsDropped, h.Instance) || info.Labels[LabelService] != strconv.FormatInt(service, 10) || info.ID != id {
		return info, opErr(agent.CodeRefusedUnowned, "the container is not this service's ServerDock container")
	}
	return info, nil
}

// A transfer to or from a target that stays below minRate over paceWindow of waiting for it
// is ended: a slow server must not hold the database's lock for hours. Variables for tests.
var (
	minRate    = 64 << 10
	paceWindow = 10 * time.Minute
)

var errSlow error = &agent.OpError{Code: agent.CodeDocker, Msg: "the backup target moved less than 64 KB per second over 10 minutes, so the transfer was ended"}

// pace counts the bytes and the time spent waiting for the target (not for the database).
type pace struct {
	n     int
	spent time.Duration
	slow  bool
}

func (p *pace) add(n int, start time.Time) error {
	p.n += n
	p.spent += time.Since(start)
	if p.spent >= paceWindow {
		p.slow = float64(p.n) < float64(minRate)*p.spent.Seconds()
		p.n, p.spent = 0, 0
	}
	if p.slow {
		return errSlow
	}
	return nil
}

type pacedWriter struct {
	w io.Writer
	p pace
}

func (w *pacedWriter) Write(b []byte) (int, error) {
	start := time.Now()
	n, err := w.w.Write(b)
	if slow := w.p.add(n, start); err == nil {
		err = slow
	}
	return n, err
}

type pacedReader struct {
	r io.Reader
	p pace
}

func (r *pacedReader) Read(b []byte) (int, error) {
	start := time.Now()
	n, err := r.r.Read(b)
	if slow := r.p.add(n, start); err == nil {
		err = slow
	}
	return n, err
}

// rawSizeTimeout bounds the one query for a database's size.
const rawSizeTimeout = 30 * time.Second

// rawSize asks the database how large it is. A failure is not one of the backup: it only
// leaves the size unknown.
func (h *handlers) rawSize(ctx context.Context, a BackupArgs) (int64, bool) {
	if len(a.Dump.SizeCmd) == 0 {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, rawSizeTimeout)
	defer cancel()
	id, err := h.Docker.ExecCreate(ctx, a.Container, a.Dump.SizeCmd, a.Dump.Env)
	if err != nil {
		return 0, false
	}
	var out, stderr stderrTail
	if code, err := h.Docker.ExecStart(ctx, id, &out, &stderr); err != nil || code != 0 {
		return 0, false
	}
	// Redis answers INFO, the others the number alone.
	s := out.String()
	if _, after, ok := strings.Cut(s, "used_memory:"); ok {
		s, _, _ = strings.Cut(after, "\n")
	}
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n, err == nil && n > 0
}

// target opens the op's backup target: S3 here, the others through the function the server
// gives (the slim agent does not have it).
func (h *handlers) target(t TargetArgs) (stream.Target, error) {
	if h.OpenTarget != nil {
		s, err := h.OpenTarget(t)
		if err != nil {
			return nil, opErr(agent.CodeInvalid, "%s", agent.CleanText(err.Error(), 240))
		}
		return s, nil
	}
	if t.Kind != TargetS3 {
		return nil, opErr(agent.CodePolicy, "this kind of backup target is not available on this agent")
	}
	if h.S3Dial == nil {
		return nil, opErr(agent.CodePolicy, "backups to S3 are not available on this agent")
	}
	c := t.S3.Get()
	s, err := stream.NewS3(c.config(), h.S3Dial(c.AllowPrivate))
	if err != nil {
		return nil, opErr(agent.CodeInvalid, "%v", err)
	}
	return s, nil
}

// counter counts and hashes what passes through it.
type counter struct {
	n int64
	h hash.Hash
}

func (c *counter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	if c.h != nil {
		c.h.Write(p)
	}
	return len(p), nil
}

// execTextMax is the most bytes of a tool's message that go into an error.
const execTextMax = 196

// execText is the start of a failed command's stderr, cleaned, for the error. The
// exec env is never part of it; a password the database echoes would be (none of the
// three does), and the control plane redacts the text again with the service's secrets.
func execText(stderr string) string {
	s := agent.CleanText(strings.TrimSpace(stderr), 4096)
	// The control plane can only remove a secret that is whole, so a cut takes the whole
	// word it falls in.
	if len(s) > execTextMax {
		s = strings.TrimSpace(s[:strings.LastIndexByte(s[:execTextMax+1], ' ')+1])
		if s == "" {
			return "the message is too long to show"
		}
		s += " ..."
	}
	if s == "" {
		return "no message"
	}
	return s
}

func (h *handlers) backupRun(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a BackupArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	key, err := a.check(true)
	if err != nil {
		return nil, err
	}
	wrapped, err := base64.StdEncoding.DecodeString(a.Wrapped)
	if err != nil || len(wrapped) == 0 || len(a.Dump.Cmd) == 0 {
		return nil, opErr(agent.CodeInvalid, "bad wrapped key or dump command")
	}
	if _, err := h.ownContainer(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	return h.dumpInto(ctx, a, key, wrapped)
}

// dumpInto dumps a.Container, whose ownership the caller has checked, into the target.
func (h *handlers) dumpInto(ctx context.Context, a BackupArgs, key, wrapped []byte) (any, error) {
	s3, err := h.target(a.Target)
	if err != nil {
		return nil, err
	}
	defer s3.Close()
	execID, err := h.Docker.ExecCreate(ctx, a.Container, a.Dump.Cmd, a.Dump.Env)
	if err != nil {
		return nil, h.fail(ctx, "exec_create", err)
	}
	estimate := a.Estimate
	if estimate == 0 {
		var known bool
		if estimate, known = h.rawSize(ctx, a); !known {
			h.Log.Info("the size of the database is not known before its backup; an S3 copy can be up to 80 GB", "service", a.Service)
		}
	}
	stream.Expect(s3, estimate)
	up, err := s3.NewUpload(ctx, a.Key)
	if err != nil {
		return nil, opErr(agent.CodeDocker, "%s", agent.CleanText(err.Error(), 240))
	}
	ok := false
	defer func() {
		if !ok {
			up.Abort()
		}
	}()
	stored := &counter{}
	out := &pacedWriter{w: up}
	enc, err := stream.NewWriter(io.MultiWriter(out, stored), key, wrapped)
	if err != nil {
		return nil, opErr(agent.CodeInvalid, "%v", err)
	}
	dump := &counter{h: sha256.New()}
	gz, _ := gzip.NewWriterLevel(io.MultiWriter(enc, dump), gzip.BestSpeed)
	rawCount := &counter{h: sha256.New()}
	var stderr stderrTail
	start := time.Now()
	code, err := h.Docker.ExecStart(ctx, execID, io.MultiWriter(gz, rawCount), &stderr)
	if out.p.slow {
		return nil, errSlow
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "exec stream") {
			return nil, uploadErr("the dump could not be read or uploaded", err)
		}
		return nil, h.fail(ctx, "exec_start", err)
	}
	rawN := rawCount.n
	if code != 0 && gaveUpOnALock(a.Dump, time.Since(start), stderr.String()) {
		return nil, opErr(agent.CodeLocked, "%s", h.lockedSentence(ctx, a))
	}
	if code != 0 {
		return nil, opErr(agent.CodeDocker, "the dump command failed (%s): %s", exitText(code), execText(stderr.String()))
	}
	if rawN == 0 {
		return nil, opErr(agent.CodeDocker, "the dump command wrote nothing: %s", execText(stderr.String()))
	}
	if err := gz.Close(); err != nil {
		return nil, uploadErr("the backup could not be compressed", err)
	}
	if err := enc.Close(); err != nil {
		return nil, uploadErr("the backup could not be uploaded", err)
	}
	if err := up.Close(); err != nil {
		return nil, uploadErr("the upload could not be completed", err)
	}
	ok = true
	return BackupResult{DumpBytes: dump.n, DumpSHA256: hex.EncodeToString(dump.h.Sum(nil)), RawBytes: rawN, StoredBytes: stored.n,
		RawSHA256: hex.EncodeToString(rawCount.h.Sum(nil))}, nil
}

func uploadErr(what string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return opErr(agent.CodeCancelled, "%s: stopped", what)
	}
	return opErr(agent.CodeDocker, "%s: %s", what, agent.CleanText(err.Error(), 200))
}

// open downloads and authenticates a backup, returning the decompressed dump reader
// and the counters to check once it is read to the end.
func (h *handlers) open(ctx context.Context, a BackupArgs, key []byte) (io.Reader, *counter, *counter, func(), error) {
	s3, err := h.target(a.Target)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	body, _, err := s3.GetObject(ctx, a.Key)
	if err != nil {
		s3.Close()
		code := agent.CodeUnavailable
		var se *stream.StatusError
		if errors.Is(err, fs.ErrNotExist) || errors.As(err, &se) && se.Status == http.StatusNotFound {
			code = agent.CodeNotFound
		}
		return nil, nil, nil, nil, opErr(code, "%s", agent.CleanText(err.Error(), 240))
	}
	closeAll := func() { body.Close(); s3.Close() }
	stored := &counter{}
	_, rest, digest, err := stream.ReadHeader(io.TeeReader(&pacedReader{r: body}, stored))
	if err != nil {
		closeAll()
		return nil, nil, nil, nil, opErr(agent.CodeInvalid, "%v", err)
	}
	dec, err := stream.NewReader(rest, key, digest)
	if err != nil {
		closeAll()
		return nil, nil, nil, nil, opErr(agent.CodeInvalid, "%v", err)
	}
	dump := &counter{h: sha256.New()}
	gz, err := gzip.NewReader(io.TeeReader(dec, dump))
	if err != nil {
		closeAll()
		return nil, nil, nil, nil, verifyErr(err)
	}
	return gz, dump, stored, closeAll, nil
}

func verifyErr(err error) error {
	if errors.Is(err, errSlow) {
		return errSlow
	}
	switch {
	case errors.Is(err, stream.ErrTampered), errors.Is(err, stream.ErrTruncated), errors.Is(err, stream.ErrFormat):
		return opErr(agent.CodeInvalid, "%v", err)
	case errors.Is(err, gzip.ErrChecksum), errors.Is(err, gzip.ErrHeader):
		return opErr(agent.CodeInvalid, "backup: the compressed dump is damaged")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return opErr(agent.CodeCancelled, "stopped")
	}
	return opErr(agent.CodeDocker, "the backup could not be read: %s", agent.CleanText(err.Error(), 200))
}

func (a BackupArgs) matches(dump *counter, raw int64) error {
	if (a.DumpSHA256 != "" && hex.EncodeToString(dump.h.Sum(nil)) != a.DumpSHA256) || (a.DumpBytes != 0 && dump.n != a.DumpBytes) || (a.RawBytes != 0 && raw != a.RawBytes) {
		return opErr(agent.CodeInvalid, "backup: the downloaded backup is not the one that was uploaded (size or SHA-256 differs)")
	}
	return nil
}

func (h *handlers) backupVerify(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a BackupArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	key, err := a.check(false)
	if err != nil {
		return nil, err
	}
	if !sha256Re().MatchString(a.DumpSHA256) || a.DumpBytes < 1 {
		return nil, opErr(agent.CodeInvalid, "verify needs the recorded size and SHA-256")
	}
	return h.verifyCopy(ctx, a, key)
}

// verifyCopy downloads the copy and compares it with what the upload recorded.
func (h *handlers) verifyCopy(ctx context.Context, a BackupArgs, key []byte) (any, error) {
	r, dump, stored, closeAll, err := h.open(ctx, a, key)
	if err != nil {
		return nil, err
	}
	defer closeAll()
	n, err := io.Copy(io.Discard, r)
	if err != nil {
		return nil, verifyErr(err)
	}
	if err := a.matches(dump, n); err != nil {
		return nil, err
	}
	return BackupResult{DumpBytes: dump.n, DumpSHA256: a.DumpSHA256, RawBytes: n, StoredBytes: stored.n}, nil
}

func (h *handlers) backupRestore(ctx context.Context, raw json.RawMessage, _ *agent.Out) (any, error) {
	var a BackupArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	key, err := a.checkRestore()
	if err != nil {
		return nil, err
	}
	if _, err := h.ownContainer(ctx, a.Container, a.Service); err != nil {
		return nil, err
	}
	return h.restoreInto(ctx, a, key, true)
}

// checkRestore is check for the args of a restore.
func (a BackupArgs) checkRestore() ([]byte, error) {
	key, err := a.check(true)
	if err != nil {
		return nil, err
	}
	if !sha256Re().MatchString(a.DumpSHA256) || a.DumpBytes < 1 || a.RawBytes < 1 {
		return nil, opErr(agent.CodeInvalid, "restore needs the recorded sizes and SHA-256")
	}
	if a.Dump.Engine != "redis" && len(a.Dump.Cmd) == 0 {
		return nil, opErr(agent.CodeInvalid, "restore needs a restore command")
	}
	return key, nil
}

// restoreInto streams a backup into a.Container, whose ownership the caller has checked. For
// the live database a failed command's error quotes the start of its stderr; for a restore
// test it does not, because a restore error can quote rows.
func (h *handlers) restoreInto(ctx context.Context, a BackupArgs, key []byte, live bool) (any, error) {
	r, dump, _, closeAll, err := h.open(ctx, a, key)
	if err != nil {
		return nil, err
	}
	defer closeAll()
	counted := &counter{}
	// checked ends with io.EOF only once the whole stream was read, authenticated and
	// matches what the upload recorded; otherwise it fails, and the consumer sees its
	// input cut short rather than complete.
	checked := &checkedReader{r: io.TeeReader(r, counted), done: func() error { return a.matches(dump, counted.n) }}
	if a.Dump.Engine == "redis" {
		// Redis loads /data/dump.rdb at start: stop it (its own save on shutdown is
		// overwritten next), copy the file in as the redis user, start it. A failed copy
		// leaves it stopped: a half-written file must not be loaded (the control plane
		// flags the service restore_interrupted).
		file := dockerapi.ArchiveFile{Name: "dump.rdb", Size: a.RawBytes, Mode: 0o600, UID: 999, GID: 1000}
		// Asked before the stop: a database that may not be started again is left running.
		info, err := h.Docker.ContainerInspect(ctx, a.Container)
		if err != nil {
			return nil, h.fail(ctx, "container_start", err)
		}
		if err := h.portsMayStart(ctx, info); err != nil {
			return nil, err
		}
		if err := h.Docker.Stop(ctx, a.Container, 30); err != nil {
			return nil, h.fail(ctx, "container_stop", err)
		}
		perr := h.Docker.PutFile(ctx, a.Container, "/data", file, checked)
		if perr == nil {
			_, perr = io.Copy(io.Discard, checked) // the end of the stream must authenticate too
		}
		if perr != nil && !live {
			return nil, restoreErr(perr)
		}
		if perr != nil {
			return nil, restoreErr(fmt.Errorf("%w; the database is left stopped so the partial file is not loaded", perr))
		}
		if err := h.Docker.ContainerStart(ctx, a.Container); err != nil {
			return nil, h.fail(ctx, "container_start", err)
		}
		return BackupResult{DumpBytes: dump.n, DumpSHA256: a.DumpSHA256, RawBytes: counted.n}, nil
	}
	if a.Dump.Engine == "clickhouse" {
		return h.restoreClickHouse(ctx, a, checked, func() BackupResult {
			return BackupResult{DumpBytes: dump.n, DumpSHA256: a.DumpSHA256, RawBytes: counted.n}
		}, live)
	}
	// Postgres, MySQL and MongoDB: the dump is streamed into the restore command's stdin;
	// no file is written in the container.
	execID, err := h.Docker.ExecCreateStdin(ctx, a.Container, a.Dump.Cmd, a.Dump.Env)
	if err != nil {
		return nil, h.fail(ctx, "exec_create", err)
	}
	var stderr stderrTail
	var in io.Reader = checked
	if a.Dump.Engine == "mysql" {
		// Behind the check, which is of the copy as it was uploaded (gtid.go).
		in = WithoutGTIDPurged(checked)
	}
	if err := h.Docker.ExecStdin(ctx, execID, in, io.Discard, &stderr); err != nil {
		var oe *agent.OpError
		if errors.As(err, &oe) || errors.Is(err, stream.ErrTampered) || errors.Is(err, stream.ErrTruncated) || errors.Is(err, stream.ErrFormat) ||
			errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, restoreErr(err)
		}
		return nil, h.fail(ctx, "exec", err)
	}
	code, err := h.Docker.ExecExitCode(ctx, execID)
	if err != nil {
		return nil, h.fail(ctx, "exec_inspect", err)
	}
	if code != 0 && !live {
		return nil, opErr(agent.CodeDocker, "the restore command failed (%s)", exitText(code))
	}
	if code != 0 {
		return nil, opErr(agent.CodeDocker, "the restore command failed (%s): %s", exitText(code), execText(stderr.String()))
	}
	return BackupResult{DumpBytes: dump.n, DumpSHA256: a.DumpSHA256, RawBytes: counted.n}, nil
}

// Where a ClickHouse restore puts its file.
const (
	clickhouseDir  = "/var/lib/clickhouse"
	clickhouseFile = clickhouseDir + "/backups/sd-restore.tar"
	// clickhouseSpare stays free beside the restored data.
	clickhouseSpare = 256 << 20
)

// restoreClickHouse puts the backup file into the container, and only when all of it has
// arrived and is what was uploaded does it run the command that drops the database and
// restores it. A cut or changed file never reaches that command. The file is removed.
func (h *handlers) restoreClickHouse(ctx context.Context, a BackupArgs, in io.Reader, result func() BackupResult, live bool) (any, error) {
	exec := func(stdin io.Reader, stdout io.Writer, argv, env []string) (int, string, error) {
		var stderr stderrTail
		var id string
		var err error
		if stdin == nil {
			if id, err = h.Docker.ExecCreate(ctx, a.Container, argv, env); err != nil {
				return -1, "", h.fail(ctx, "exec_create", err)
			}
			code, err := h.Docker.ExecStart(ctx, id, stdout, &stderr)
			if err != nil {
				return -1, "", h.fail(ctx, "exec", err)
			}
			return code, stderr.String(), nil
		}
		if id, err = h.Docker.ExecCreateStdin(ctx, a.Container, argv, env); err != nil {
			return -1, "", h.fail(ctx, "exec_create", err)
		}
		if err := h.Docker.ExecStdin(ctx, id, stdin, stdout, &stderr); err != nil {
			return -1, "", restoreErr(err)
		}
		code, err := h.Docker.ExecExitCode(ctx, id)
		if err != nil {
			return -1, "", h.fail(ctx, "exec_inspect", err)
		}
		return code, stderr.String(), nil
	}
	failed := func(what string, code int, stderr string) error {
		if !live {
			return opErr(agent.CodeDocker, "%s (%s)", what, exitText(code))
		}
		return opErr(agent.CodeDocker, "%s (%s): %s", what, exitText(code), execText(stderr))
	}
	out := &firstBytes{max: 1024}
	code, stderr, err := exec(nil, out, []string{"df", "-Pk", clickhouseDir}, nil)
	if err != nil {
		return nil, err
	}
	free, ok := dfFree(string(out.b))
	if code != 0 || !ok {
		return nil, failed("the free disk space cannot be read, so nothing was restored", code, stderr)
	}
	// Twice the backup's size: the file, and the data restored from it beside it (a
	// ClickHouse backup holds the parts as they are on disk, so both are that size).
	if need := 2*a.RawBytes + clickhouseSpare; free < need {
		return nil, opErr(agent.CodeDiskFull, "not enough free disk space: the restore needs %d MB and %d MB are free", need>>20, free>>20)
	}
	if code, stderr, err = exec(nil, io.Discard, []string{"install", "-d", "-o", "clickhouse", "-g", "clickhouse", clickhouseDir + "/backups"}, nil); err != nil {
		return nil, err
	} else if code != 0 {
		return nil, failed("the backup folder could not be made", code, stderr)
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		if id, err := h.Docker.ExecCreate(cctx, a.Container, []string{"rm", "-f", clickhouseFile}, nil); err == nil {
			_, _ = h.Docker.ExecStart(cctx, id, io.Discard, io.Discard)
		}
	}()
	code, stderr, err = exec(in, io.Discard, []string{"dd", "of=" + clickhouseFile, "status=none"}, nil)
	if err != nil {
		return nil, err
	}
	if code != 0 {
		return nil, failed("the backup file could not be written", code, stderr)
	}
	// The end of the stream must have authenticated, whatever the program read.
	if _, err := io.Copy(io.Discard, in); err != nil {
		return nil, restoreErr(err)
	}
	if code, stderr, err = exec(nil, io.Discard, a.Dump.Cmd, a.Dump.Env); err != nil {
		return nil, err
	} else if code != 0 {
		return nil, failed("the restore command failed", code, stderr)
	}
	return result(), nil
}

// dfFree reads the available bytes from `df -Pk <path>`.
func dfFree(out string) (int64, bool) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	f := strings.Fields(lines[len(lines)-1])
	if len(lines) < 2 || len(f) < 4 {
		return 0, false
	}
	kb, err := strconv.ParseInt(f[3], 10, 64)
	if err != nil || kb < 0 || kb > 1<<50 {
		return 0, false
	}
	return kb << 10, true
}

// checkedReader runs done at the end of r: io.EOF is returned only when done says the
// stream is the one that was uploaded.
type checkedReader struct {
	r    io.Reader
	done func() error
	err  error
}

func (c *checkedReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	n, err := c.r.Read(p)
	if err == io.EOF {
		if derr := c.done(); derr != nil {
			c.err = derr
			return n, derr
		}
	}
	if err != nil {
		c.err = err
	}
	return n, err
}

// stderrTail keeps the first 4 KiB written to it (a command's stderr, for the error text).
type stderrTail struct {
	b    []byte
	full bool // something was dropped
}

func (c *stderrTail) Write(p []byte) (int, error) {
	room := max(4096-len(c.b), 0)
	c.full = c.full || len(p) > room
	c.b = append(c.b, p[:min(room, len(p))]...)
	return len(p), nil
}

// String is what was kept. Of what was cut, the word the cut fell in is left out: it can be
// the start of a secret.
func (c *stderrTail) String() string {
	if c.full {
		return string(c.b[:bytes.LastIndexAny(c.b, " \n\t")+1])
	}
	return string(c.b)
}

func restoreErr(err error) error {
	var oe *agent.OpError
	if errors.As(err, &oe) {
		return oe
	}
	return verifyErr(err)
}

// ---- client side ----

// BackupRun runs backup_run.
func (c *Client) BackupRun(ctx context.Context, a BackupArgs) (BackupResult, error) {
	return c.backupOp(ctx, agent.OpBackupRun, a)
}

// BackupVerify runs backup_verify.
func (c *Client) BackupVerify(ctx context.Context, a BackupArgs) (BackupResult, error) {
	return c.backupOp(ctx, agent.OpBackupVerify, a)
}

// BackupRestore runs backup_restore.
func (c *Client) BackupRestore(ctx context.Context, a BackupArgs) (BackupResult, error) {
	return c.backupOp(ctx, agent.OpBackupRestore, a)
}

func (c *Client) backupOp(ctx context.Context, op string, a BackupArgs) (BackupResult, error) {
	var r BackupResult
	if err := c.call(ctx, op, a, &r, nil); err != nil {
		return BackupResult{}, err
	}
	if r.DumpBytes < 0 || r.RawBytes < 0 || r.StoredBytes < 0 || (r.DumpSHA256 != "" && !sha256Re().MatchString(r.DumpSHA256)) {
		return BackupResult{}, bad(op, "bad sizes or digest")
	}
	return r, nil
}

// exitText says how a command ended. 137 is SIGKILL, which in a container with a memory limit
// is nearly always that limit, and the program printed nothing about it.
func exitText(code int) string {
	if code == 137 {
		return "exit 137, killed, probably at its memory limit"
	}
	return "exit " + strconv.Itoa(code)
}
