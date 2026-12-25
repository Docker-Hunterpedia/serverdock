package agentops

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
)

// build_run (plan 0045): a builder builds and streams its log and BuildKit's image archive to
// the panel, and loads nothing. One data stream; the first byte of each frame says what the
// frame is. The frames of a failed build end with an abort frame, those of a good one with
// the zero frame; the result line follows either way.
const (
	frameLog     = 'l' // one line of the log, redacted
	frameStage   = 's' // a build stage
	frameArchive = 'a' // bytes of the image archive
	frameFile    = 'f' // bytes of the file a read asked for
	frameFailure = 'x' // why the build failed, before the abort frame
	// The archive is complete: buildctl ended well. The builder may go on for minutes, trimming
	// its cache or removing a fork's, and the panel's side must not wait for that.
	frameWhole = 'w'
)

const (
	buildAlive   = 15 * time.Second
	buildBusy    = 90 * time.Second // stopping the build before may take 30 s and more
	buildIdle    = 10 * time.Minute // after its image was delivered, a build_run is ended
	imageBusy    = 30 * time.Second
	maxReadFile  = 64 << 10
	msgNoBuilder = "this server is not a builder: turn it on there with `builder on`"
)

type buildFailure struct {
	Code string `json:"code"`
	Msg  string `json:"msg"`
	Left string `json:"left,omitempty"`
}

type buildRunResult struct {
	Found bool `json:"found,omitempty"` // a read: the file is there
}

// buildFrames writes the frames of one build_run; the log, the archive and the heartbeat
// come from their own goroutines.
type buildFrames struct {
	mu   sync.Mutex
	fw   *FrameWriter
	buf  []byte
	err  error
	stop context.CancelFunc // the panel is gone
}

func (f *buildFrames) send(kind byte, p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.err == nil && len(p) > 0 {
		n := min(len(p), MaxFrame-1)
		f.buf = append(append(f.buf[:0], kind), p[:n]...)
		_, f.err = f.fw.Write(f.buf)
		p = p[n:]
	}
	if f.err != nil {
		f.stop()
	}
	return f.err
}

// Write makes the frames the archive's writer.
func (f *buildFrames) Write(p []byte) (int, error) {
	if err := f.send(frameArchive, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (f *buildFrames) alive() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil {
		if f.err = f.fw.Alive(); f.err != nil {
			f.stop()
		}
	}
}

func (h *handlers) buildRun(ctx context.Context, raw json.RawMessage, out *agent.Out) (any, error) {
	var a build.RemoteArgs
	if err := decode(raw, &a); err != nil {
		return nil, err
	}
	req, err := a.Request()
	if err != nil || !builtRefRe().MatchString(a.Tag) {
		return nil, opErr(agent.CodeInvalid, "the build request is not valid")
	}
	switch _, on, err := ReadBuilder(h.Data); {
	case err != nil:
		return nil, opErr(agent.CodeUnavailable, "%v", err)
	case !on:
		return nil, opErr(agent.CodeUnavailable, msgNoBuilder)
	}
	// One at a time: the one before may still be ending.
	wait := time.NewTimer(buildBusy)
	defer wait.Stop()
	select {
	case h.building <- struct{}{}:
		defer func() { <-h.building }()
	case <-wait.C:
		return nil, opErr(agent.CodeConflict, "another build is running on this server; busy")
	case <-ctx.Done():
		return nil, opErr(agent.CodeCancelled, "cancelled")
	}

	w, release, err := out.Data(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	frames := &buildFrames{fw: NewFrameWriter(w), stop: cancel}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() { // a build is silent for long stretches
		defer close(stopped)
		t := time.NewTicker(h.buildAlive)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				frames.alive()
			}
		}
	}()
	// The heartbeat ends before the end frame: one written after it would spoil the result.
	quiet := sync.OnceFunc(func() { close(done); <-stopped })
	defer quiet()

	log := build.NewLogBuffer(req.Secrets())
	log.Tap = func(line string) { _ = frames.send(frameLog, []byte(line)) }
	// A build secret that cannot be blanked: no output is kept, here or on the panel.
	log.AddSecrets(buildSecretValues(req))
	var res buildRunResult
	if a.Read != "" {
		var data []byte
		data, res.Found, err = h.Builder.ReadRepoFile(ctx, req, a.Read, log)
		if err == nil && len(data) > 0 {
			err = frames.send(frameFile, data)
		}
	} else {
		req.Sink = func(_ context.Context, archive io.Reader) (string, error) {
			_, err := io.Copy(frames, archive)
			if err == nil {
				err = frames.send(frameWhole, []byte{1})
			}
			return "", err
		}
		_, err = h.Builder.Run(ctx, req, log, func(stage string) { _ = frames.send(frameStage, []byte(stage)) })
		// `builder off` during the build: what it left goes now, not at the next start.
		if _, on, rerr := ReadBuilder(h.Data); rerr == nil && !on {
			if rerr = h.Builder.Remove(context.WithoutCancel(ctx)); rerr != nil {
				log.Line("== note: the builder was turned off, and what it left could not be removed yet")
			}
		}
	}
	log.Flush()
	quiet()
	if err != nil {
		f := buildFailure{Code: build.CodeBuild, Msg: log.Redact(agent.CleanText(err.Error(), 480))}
		var bf *build.Failure
		if errors.As(err, &bf) {
			f = buildFailure{Code: bf.Code, Msg: bf.Msg, Left: bf.Left}
		}
		why, _ := json.Marshal(f)
		_ = frames.send(frameFailure, why)
		_ = frames.fw.Abort()
		h.buildEnded()
		return nil, opErr(agent.CodeDocker, "the build failed")
	}
	if err := frames.fw.Close(); err != nil {
		return nil, err
	}
	return res, nil
}

// RunBuild is build.Builder.Run on the server this client talks to: the build happens there
// and its archive goes to req.Sink here, which alone decides where the image ends up. What
// the builder says is believed no further: its lines are cleaned and redacted again in log,
// and req.Sink checks the archive. serverdock.toml is read there first and judged here.
func (c *Client) RunBuild(ctx context.Context, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
	if req.Sink == nil {
		return build.Result{}, errors.New("agentops: a build on another server needs a place for its image")
	}
	if onStage == nil {
		onStage = func(string) {}
	}
	if req.Commit == "" {
		log.WatchBranch(req.Ref)
	}
	a, err := build.Remote(req)
	if err != nil {
		return build.Result{}, &build.Failure{Code: build.CodeBuild, Msg: err.Error()}
	}
	log.AddSecrets(buildSecretValues(req))
	if step := req.Config; step != nil {
		onStage(build.StageConfig)
		a.Read = step.Path
		data, found, _, err := c.buildStream(ctx, a, log, onStage, nil)
		if err != nil {
			return build.Result{}, remoteFailure(ctx, log, err)
		}
		if req.Commit == "" {
			// The build that follows is pinned to the commit the file was read at.
			log.Flush()
			if req.Commit = log.Commit(); build.ValidCommit(req.Commit) != nil {
				req.Commit = ""
				if found {
					return build.Result{}, &build.Failure{Code: build.CodeConfig, Msg: "serverdock.toml needs a branch: the commit could not be learned, so the file and the code could not be taken from the same one"}
				}
			}
		}
		if step.Use != nil {
			if err := step.Use(data, found, &req); err != nil {
				return build.Result{}, &build.Failure{Code: build.CodeConfig, Msg: agent.CleanText(err.Error(), 480)}
			}
		}
		log.AddSecrets(buildSecretValues(req))
		if a, err = build.Remote(req); err != nil {
			return build.Result{}, &build.Failure{Code: build.CodeConfig, Msg: err.Error()}
		}
	}
	_, _, id, err := c.buildStream(ctx, a, log, onStage, req.Sink)
	if err != nil {
		return build.Result{}, remoteFailure(ctx, log, err)
	}
	commit := req.Commit
	if commit == "" {
		commit = log.Commit()
	}
	return build.Result{Tag: req.Tag, ImageID: id, Commit: commit}, nil
}

// ReadRepoFile reads one file of the repository req builds, on the builder, and builds
// nothing (plan 0045).
func (c *Client) ReadRepoFile(ctx context.Context, req build.Request, path string, log *build.LogBuffer) ([]byte, bool, error) {
	a, err := build.Remote(req)
	if err != nil {
		return nil, false, err
	}
	a.Read = path
	log.AddSecrets(buildSecretValues(req))
	data, found, _, err := c.buildStream(ctx, a, log, func(string) {}, nil)
	if err != nil {
		return nil, false, remoteFailure(ctx, log, err)
	}
	return data, found, nil
}

const msgWithheld = "the build failed; what the builder said is not kept, because a build secret cannot be blanked"

// remoteFailure words an error of build_run or of the delivery.
func remoteFailure(ctx context.Context, log *build.LogBuffer, err error) error {
	var bf *build.Failure
	var oe *agent.OpError
	switch {
	case ctx.Err() != nil:
		return &build.Failure{Code: build.CodeCancelled, Msg: "the build was stopped"}
	case errors.As(err, &bf):
		return bf
	case errors.As(err, &oe) && log.Withheld(): // what the builder said, not what the connection did
		return &build.Failure{Code: build.CodeBuilder, Msg: msgWithheld}
	case errors.As(err, &oe):
		return &build.Failure{Code: build.CodeBuilder, Msg: "the builder refused or ended the build: " + agent.CleanText(oe.Msg, 300)}
	}
	if build.Refused(err) { // the check of the archive on its way here
		msg := agent.CleanText(err.Error(), 300)
		if log.Withheld() {
			msg = msgWithheld
		}
		return &build.Failure{Code: build.CodeLoad, Msg: msg}
	}
	return &build.Failure{Code: build.CodeBuilderOffline, Msg: "the build on the builder server was cut off: " + agent.CleanText(err.Error(), 300)}
}

var failureCodes = []string{build.CodePrecheck, build.CodeDiskFull, build.CodeBuilder, build.CodeBuild, build.CodeOOM, build.CodeLoad, build.CodeTimeout, build.CodeCancelled, build.CodeConfig}

var buildStages = []string{build.StagePrecheck, build.StageBuilder, build.StageConfig, build.StageBuild, build.StageLoad}

var (
	errNoImage   = errors.New("the builder sent no image")
	errSinkEnded = errors.New("the place for the image stopped taking it")
	// errBuilderIdle ends a stream whose image was delivered buildIdle ago.
	errBuilderIdle = errors.New("the builder went on after its image")
)

func buildSecretValues(req build.Request) []string {
	var out []string
	for _, s := range req.BuildSecrets {
		out = append(out, s.Value)
	}
	return out
}

// buildStream runs one build_run. The first byte of an archive starts sink, which reads the
// archive to its end only after the builder said that the build succeeded. Either side that
// fails ends the other.
func (c *Client) buildStream(ctx context.Context, a build.RemoteArgs, log *build.LogBuffer, onStage func(string), sink build.Sink) (file []byte, found bool, id string, err error) {
	dc, ok := c.c.(DataCaller)
	if !ok {
		return nil, false, "", errors.New("agentops: this caller cannot run builds")
	}
	sctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	pr, pw := io.Pipe()
	type delivery struct {
		id   string
		err  error
		idle *time.Timer // ends a stream that goes on after its image
	}
	var delivered chan delivery
	whole := false // the builder said the archive is complete
	err = dc.CallData(sctx, agent.OpBuildRun, a, func(br *bufio.Reader, result func() (json.RawMessage, error)) error {
		first, err := br.Peek(1)
		if err != nil {
			return bad(agent.OpBuildRun, "the stream ended before the build")
		}
		if first[0] == '{' { // refused before any data
			if _, err := result(); err != nil {
				return err
			}
			return bad(agent.OpBuildRun, "a result without data")
		}
		fr := NewFrameReader(br)
		var failed *build.Failure
		// A stage counts once: each one is a write on the panel.
		var stages []string
		for {
			p, err := fr.Frame()
			switch {
			case errors.Is(err, io.EOF):
				raw, err := result()
				if err != nil {
					return err
				}
				var res buildRunResult
				if err := agent.DecodeArgs(raw, &res); err != nil {
					return bad(agent.OpBuildRun, "result")
				}
				found = res.Found
				return nil
			case errors.Is(err, ErrFrameAborted):
				_, err := result()
				switch {
				case failed != nil:
					return failed
				case err != nil:
					return err
				}
				return bad(agent.OpBuildRun, "result")
			case err != nil:
				return err
			}
			kind, p := p[0], p[1:]
			switch {
			case kind == frameLog:
				// Write, not Line: output that is not kept is dropped here too.
				_, _ = log.Write(append(slices.Clone(p), '\n'))
			case kind == frameStage:
				// A stage a newer builder knows and this panel does not is left out.
				if slices.Contains(buildStages, string(p)) && !slices.Contains(stages, string(p)) {
					stages = append(stages, string(p))
					onStage(string(p))
				}
			case kind == frameFile && a.Read != "" && len(file)+len(p) <= maxReadFile:
				file = append(file, p...)
			case kind == frameFailure:
				var f buildFailure
				if json.Unmarshal(p, &f) != nil {
					return bad(agent.OpBuildRun, "failure")
				}
				// A code of a newer builder: the build failed, and its reason is kept.
				if !slices.Contains(failureCodes, f.Code) {
					f.Code = build.CodeBuild
				}
				failed = &build.Failure{Code: f.Code, Msg: log.Redact(agent.CleanText(f.Msg, 800)), Left: log.Redact(agent.CleanText(f.Left, 400))}
				if log.Withheld() {
					failed.Msg, failed.Left = msgWithheld, ""
				}
			case kind == frameWhole && delivered != nil && !whole:
				whole = true
				_ = pw.Close()
			case kind == frameArchive && sink != nil && !whole:
				if delivered == nil {
					delivered = make(chan delivery, 1)
					idle := cmp.Or(c.buildIdle, buildIdle)
					go func() {
						id, err := sink(sctx, pr)
						var t *time.Timer
						if err != nil {
							pr.CloseWithError(err)
							cancel(err)
						} else {
							_, _ = io.Copy(io.Discard, pr)
							// A builder that only shows signs of life must not hold the build's slot.
							t = time.AfterFunc(idle, func() { cancel(errBuilderIdle) })
						}
						delivered <- delivery{id, err, t}
					}()
				}
				if _, err := pw.Write(p); err != nil {
					return errSinkEnded // only the sink closes its end: it says why
				}
			default:
				return bad(agent.OpBuildRun, "frame")
			}
		}
	})
	if err != nil && whole && ctx.Err() == nil {
		err = nil // all of the image is here: the delivery alone decides
	} else if err != nil {
		cancel(err) // nothing is left to deliver, unless the delivery failed first
		pw.CloseWithError(err)
		err = context.Cause(sctx)
	} else {
		_ = pw.Close()
	}
	if delivered == nil {
		if err == nil && sink != nil {
			err = errNoImage
		}
		return file, found, "", err
	}
	d := <-delivered
	if d.idle != nil {
		d.idle.Stop()
	}
	// The image that arrived whole is delivered: losing the builder during its own tidying
	// does not fail the build. A build that was stopped stays stopped.
	if err == nil || errors.Is(err, errSinkEnded) && d.err != nil {
		err, id = d.err, d.id
	}
	return file, found, id, err
}
