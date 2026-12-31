package build

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
	"github.com/Docker-Hunterpedia/serverdock/internal/netpolicy"
)

// Docker is what the builder needs of the local Docker client (*dockerapi.Client).
type Docker interface {
	ContainerInspect(ctx context.Context, idOrName string) (dockerapi.ContainerInfo, error)
	BuilderCreate(ctx context.Context, s dockerapi.BuilderSpec) (string, error)
	BuilderRemove(ctx context.Context, id string) error
	ContainerStart(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, graceSeconds int) error
	BuildNetworkEnsure(ctx context.Context, name string, labels map[string]string) error
	VolumeCreate(ctx context.Context, name string, labels map[string]string) (dockerapi.VolumeInfo, error)
	ImageInspect(ctx context.Context, ref string) (dockerapi.ImageInfo, error)
	// ImageRemove removes an image by id and never forces (a build refused after its load).
	ImageRemove(ctx context.Context, id string) error
	// ImageUntag removes this build's own name after a load that failed.
	ImageUntag(ctx context.Context, ref string) error
	ImageStore(ctx context.Context) (dockerapi.ImageStore, error)
	ImagePullAuth(ctx context.Context, ref, auth string, onProgress func(dockerapi.PullProgress)) error
	ExecCreate(ctx context.Context, container string, argv, env []string) (string, error)
	ExecStart(ctx context.Context, id string, stdout, stderr io.Writer) (int, error)
	// The three below feed an upload to tar inside the builder (plan 0044).
	ExecCreateStdin(ctx context.Context, container string, argv, env []string) (string, error)
	ExecStdin(ctx context.Context, id string, stdin io.Reader, stdout, stderr io.Writer) error
	ExecExitCode(ctx context.Context, id string) (int, error)
	ImageLoad(ctx context.Context, r io.Reader) (dockerapi.LoadedImage, error)
	LogsSince(ctx context.Context, id string, tail int, since time.Time, w io.Writer) error
	VolumeInspect(ctx context.Context, name string) (dockerapi.VolumeInfo, error)
	VolumeRemove(ctx context.Context, name string) error
	VolumeListAll(ctx context.Context) (dockerapi.InvList[dockerapi.InvVolume], error)
}

// Labels of the BuildKit container. It deliberately carries NO serverdock.managed or
// serverdock.instance label: the reconciler's orphan rule only looks at those, so it
// never sees (or removes) the builder; the builder is found by name and checked by
// serverdock.builder before anything stops or removes it.
const (
	LabelBuilder       = "serverdock.builder"
	LabelBuilderConfig = "serverdock.builder.config"
)

// IdleStop is how long the BuildKit container stays up after the last build (plan
// 0002, Background work: the only timer of builds, and only while BuildKit runs).
const IdleStop = 5 * time.Minute

// Config configures a Builder.
type Config struct {
	Docker   Docker
	Instance string // the install id: names and labels
	// Settings reads the current build settings.
	Settings func(ctx context.Context) (Settings, error)
	// Policy builds rule 10's policy just before a build (this host's addresses, the
	// Docker networks); complete is false when part of it could not be read, and the
	// build is then refused (the check fails closed).
	Policy func(ctx context.Context) (p netpolicy.Policy, complete bool, err error)
	Log    *slog.Logger

	// Unpack is UnpackLayer on the panel, which checks the layers of what it loads. An agent
	// leaves it nil and never loads a build: its zstd decoder stays out of the slim agent
	// (ADR 0044).
	Unpack unpacker

	// InContainer says that ServerDock itself runs in a container.
	InContainer bool

	// Free reads the free space watched during a load; nil for the real one.
	Free DiskFree

	// Test hooks.
	idleStop   time.Duration
	readyWait  time.Duration
	diskEach   time.Duration
	freeDisk   func(path string) (free, total uint64, err error)
	freeInodes func(path string) (uint64, bool)
	// userNSRestricted replaces the kernel sysctl read (tests).
	userNSRestricted func() bool
}

// Builder runs builds on one BuildKit container.
type Builder struct {
	cfg Config

	mu     sync.Mutex
	active int
	id     string // the running container's full id ("" when not known running)
	idle   *time.Timer
	// leftover: a stopped build could not be ended, so the next one starts the builder anew.
	leftover bool
	// cut: an exec of the counted build ended with an error, so its process may still run.
	cut atomic.Bool
}

// New returns a Builder. It starts nothing.
func New(cfg Config) *Builder {
	if cfg.diskEach == 0 {
		cfg.diskEach = diskEach
	}
	if cfg.freeDisk == nil {
		cfg.freeDisk = diskFree
	}
	if cfg.freeInodes == nil {
		cfg.freeInodes = freeInodes
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.idleStop == 0 {
		cfg.idleStop = IdleStop
	}
	if cfg.readyWait == 0 {
		cfg.readyWait = 90 * time.Second
	}
	if cfg.userNSRestricted == nil {
		cfg.userNSRestricted = userNSRestricted
	}
	return &Builder{cfg: cfg}
}

func (b *Builder) name() string    { return "serverdock-buildkit-" + short(b.cfg.Instance) }
func (b *Builder) network() string { return "serverdock-build-" + short(b.cfg.Instance) }
func (b *Builder) volume() string  { return CacheVolumeName(b.cfg.Instance) }

// CacheVolumeName is the name of the BuildKit cache volume of the install with this id.
func CacheVolumeName(instance string) string { return "serverdock-buildkit-cache-" + short(instance) }

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// Failure is a build that ended without an image. Code is a builds.reason_code;
// Msg is safe to show (cleaned and redacted).
type Failure struct {
	Code, Msg string
	// Left, when not "", says that what the build started may still run. Msg ends with it;
	// a caller that words the end itself adds it.
	Left string
}

func (f *Failure) Error() string { return f.Msg }

// Failure codes.
const (
	CodePrecheck = "precheck"        // the repository host resolves to a refused address, or the check could not run
	CodeBuilder  = "builder"         // the BuildKit container could not be started
	CodeBuild    = "build_failed"    // buildctl failed (the Dockerfile, the fetch...)
	CodeOOM      = "build_oom"       // the build ran out of memory under the cap
	CodeLoad     = "load_failed"     // the image could not be loaded into Docker
	CodeTransfer = "transfer_failed" // the image could not be sent to the app's server
	CodeDiskFull = "disk_full"       // no room for the image on the app's server, or the build filled the disk
	// CodeBuilderOffline is a builder server that cannot be reached, or was lost in a build.
	CodeBuilderOffline = "builder_offline"
	CodeTimeout        = "timeout" // the build ran past its time budget
	CodeCancelled      = "cancelled"
	CodeTokenLost      = "token_lost" // the git token was lost with the master key
	CodeSourceGone     = "source_gone"
	// CodeDeployNotQueued: the image was built, and its deploy could not be queued.
	CodeDeployNotQueued = "deploy_not_queued"
)

// Untag removes a name a build of this server left in Docker, by name and unforced; a name
// Docker does not have is fine.
func (b *Builder) Untag(ctx context.Context, ref string) error {
	err := b.cfg.Docker.ImageUntag(ctx, ref)
	if errors.Is(err, dockerapi.ErrNotFound) {
		return nil
	}
	return err
}

// Sweep stops and removes a BuildKit container left by an earlier process (its idle
// timer died with it, or an older version only stopped it), and with it an exported
// source, and removes the cache of a fork's build that was cut off. Called at start and by
// the daily job; one inspect and one list of volumes when there is nothing. When Docker
// cannot be asked or the container stays, the next build starts it anew.
func (b *Builder) Sweep(ctx context.Context) {
	forks := func() []string {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.active > 0 {
			return nil
		}
		sctx, cancel := context.WithTimeout(ctx, sweepBound)
		defer cancel()
		info, err := b.cfg.Docker.ContainerInspect(sctx, b.name())
		switch {
		case err == nil && info.Labels[LabelBuilder] == b.cfg.Instance:
			if err = b.retire(sctx, info); err == nil {
				b.id = ""
			}
		case errors.Is(err, dockerapi.ErrNotFound):
			err = nil
		}
		if err != nil {
			b.leftover = true
			b.cfg.Log.Warn("the builder an earlier run may have left could not be removed", "err", agent.CleanText(err.Error(), 200))
		}
		forks, err := b.staleForksLocked(sctx)
		if err != nil {
			b.cfg.Log.Warn(err.Error())
		}
		return forks
	}()
	if err := b.removeForks(ctx, forks); err != nil {
		b.cfg.Log.Warn(err.Error())
	}
}

// retire stops the BuildKit container gracefully and removes it (the cache is in its
// own volume, which stays; the next build creates the container again). buildkitd
// exits with code 1 on SIGTERM, so a container that was only stopped would show as
// "Exited (1)" in docker ps as if it had failed; removed, nothing is left to misread.
//
// It returns what went wrong, cleaned: stopIdle and Sweep log it and go on, ClearCache
// refuses to touch the cache volume (plan 0019 R9).
func (b *Builder) retire(ctx context.Context, info dockerapi.ContainerInfo) error {
	if info.State.Running {
		if err := b.cfg.Docker.Stop(ctx, info.ID, 10); err != nil {
			return errors.New("the idle BuildKit container could not be stopped: " + agent.CleanText(err.Error(), 200))
		}
	}
	if err := b.cfg.Docker.BuilderRemove(ctx, info.ID); err != nil {
		return errors.New("the stopped BuildKit container could not be removed: " + agent.CleanText(err.Error(), 200))
	}
	return nil
}

// start is Docker's ExecStart. An error (not an exit code) leaves it unknown whether the
// process has ended, for the build that release counts off.
func (b *Builder) start(ctx context.Context, execID string, stdout, stderr io.Writer) (int, error) {
	code, err := b.cfg.Docker.ExecStart(ctx, execID, stdout, stderr)
	if err != nil {
		b.cut.Store(true)
	}
	return code, err
}

// endBound bounds the stop of the builder after a build that was cancelled or timed out.
const endBound = 30 * time.Second

// acquire makes sure the BuildKit container runs with the current settings and
// counts one more build on it. release must be called once.
//
// Docker does not end an exec with its connection, so the buildctl of a build that was
// cancelled or timed out runs on, with its git token and build secrets, and so may one whose
// stream broke. release(true) says the build was stopped, and cut that a stream broke: then
// the container is retired under the same hold of b.mu that
// counts the build off, so no build can come to be counted in between, and one that waits
// gets a new container. left reports that it could not be stopped. fresh starts the
// container anew beforehand, for an upload, whatever an earlier process left in it.
func (b *Builder) acquire(ctx context.Context, set Settings, log *LogBuffer, fresh bool) (id string, release func(stopped bool) (left bool), err error) {
	return b.acquireCache(ctx, set, b.volume(), log, fresh)
}

// acquireCache is acquire with the cache volume the container must have.
func (b *Builder) acquireCache(ctx context.Context, set Settings, volume string, log *LogBuffer, fresh bool) (id string, release func(stopped bool) (left bool), err error) {
	if err := b.lockCtx(ctx); err != nil {
		return "", nil, err
	}
	defer b.mu.Unlock()
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
	if fresh || b.leftover {
		if err := b.endLocked(ctx); err != nil {
			b.armLocked()
			return "", nil, err
		}
		b.leftover = false
	}
	id, err = b.ensureLocked(ctx, set, volume, log)
	if err != nil {
		b.armLocked()
		return "", nil, err
	}
	b.active++
	b.cut.Store(false)
	var once sync.Once
	return id, func(stopped bool) (left bool) {
		once.Do(func() {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.active--
			if stopped || b.cut.Load() {
				left = !b.endStoppedLocked()
			}
			b.armLocked()
		})
		return left
	}, nil
}

// lockCtx takes b.mu, or gives up when ctx ends: caches are removed under it, which can
// take minutes, and a build that waits can still be cancelled. It looks again only while
// it waits.
func (b *Builder) lockCtx(ctx context.Context) error {
	for !b.mu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

// endStoppedLocked ends the builder after a stopped build and reports whether nothing of
// it runs any more. It does not use the build's context, which has ended (a shutdown too).
func (b *Builder) endStoppedLocked() bool {
	ctx, cancel := context.WithTimeout(context.Background(), endBound)
	defer cancel()
	// buildkitd waits for its clients before it exits, and Docker would have to kill it
	// after the whole grace time: end the client first. The stop below is what counts.
	// Not beside another build: its client would end too.
	if b.id != "" && b.active == 0 {
		kctx, kcancel := context.WithTimeout(ctx, 5*time.Second)
		_, _ = b.exec(kctx, b.id, endClientsArgv(), nil, io.Discard, io.Discard)
		kcancel()
	}
	err := b.endLocked(ctx)
	if err == nil {
		b.leftover = false
		return true
	}
	// The stop may have worked and only the removal failed.
	ictx, icancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer icancel()
	info, ierr := b.cfg.Docker.ContainerInspect(ictx, b.name())
	if errors.Is(ierr, dockerapi.ErrNotFound) || ierr == nil && !info.State.Running {
		return true
	}
	b.leftover = true
	b.cfg.Log.Warn("the builder could not be stopped after a stopped build", "err", err.Error())
	return false
}

// endLocked retires a running builder container, with whatever still runs in it. It
// refuses while a build is counted on it, which the job queue never lets happen.
func (b *Builder) endLocked(ctx context.Context) error {
	fail := func(msg string) error { return &Failure{Code: CodeBuilder, Msg: msg} }
	if b.active > 0 {
		return fail("another build is running; try again when it has ended")
	}
	info, err := b.cfg.Docker.ContainerInspect(ctx, b.name())
	switch {
	case errors.Is(err, dockerapi.ErrNotFound):
		return nil
	case err != nil:
		return fail("Docker could not be asked about the BuildKit container: " + agent.CleanText(err.Error(), 200))
	case info.Labels[LabelBuilder] != b.cfg.Instance || !info.State.Running:
		return nil // ensureLocked refuses a stranger and starts a stopped one
	}
	b.id = ""
	if err := b.retire(ctx, info); err != nil {
		return fail("the BuildKit container could not be started anew, so nothing was built; try again")
	}
	return nil
}

// armLocked starts the idle stop when no build runs and the container may be up.
func (b *Builder) armLocked() {
	if b.active > 0 || b.idle != nil {
		return
	}
	b.idle = time.AfterFunc(b.cfg.idleStop, b.stopIdle)
}

func (b *Builder) stopIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.idle = nil
	if b.active > 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := b.cfg.Docker.ContainerInspect(ctx, b.name())
	b.id = ""
	if err != nil || info.Labels[LabelBuilder] != b.cfg.Instance {
		return
	}
	if err := b.retire(ctx, info); err != nil {
		b.cfg.Log.Warn(err.Error())
	}
}

// IdleArmed reports whether the idle stop is armed (tests and the footprint check).
func (b *Builder) IdleArmed() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.idle != nil
}

func (b *Builder) ensureLocked(ctx context.Context, set Settings, volume string, log *LogBuffer) (string, error) {
	d := b.cfg.Docker
	restricted := b.cfg.userNSRestricted()
	armor := apparmorOpt(restricted)
	// The AppArmor option is part of the container: a host whose restriction changed
	// gets a new builder (the cache volume stays). So does another cache.
	configKey := set.configKey() + ";" + armor + ";" + volume
	info, err := d.ContainerInspect(ctx, b.name())
	switch {
	case err == nil && info.Labels[LabelBuilder] != b.cfg.Instance:
		return "", &Failure{Code: CodeBuilder, Msg: "a container named " + b.name() + " exists but is not ServerDock's builder; remove it"}
	case err == nil && (info.Labels[LabelBuilderConfig] != configKey || !imageMatches(ctx, d, info.ImageID)):
		// Settings, the cache or the pinned image changed: recreate (the volumes stay).
		if b.active > 0 {
			return "", &Failure{Code: CodeBuilder, Msg: "another build is running; try again when it has ended"}
		}
		log.Line("== another cache or other settings: recreating the BuildKit container")
		// A clean stop, also of one that still runs: it costs little when nothing runs.
		if err := b.retire(ctx, info); err != nil {
			return "", &Failure{Code: CodeBuilder, Msg: "the old BuildKit container could not be removed: " + agent.CleanText(err.Error(), 200)}
		}
	case err == nil && info.State.Running:
		b.id = info.ID
		return info.ID, nil
	case err == nil:
		log.Line("== starting the BuildKit container")
		if err := d.ContainerStart(ctx, info.ID); err != nil && !errors.Is(err, dockerapi.ErrNotModified) {
			return "", &Failure{Code: CodeBuilder, Msg: "the BuildKit container could not be started: " + agent.CleanText(err.Error(), 200)}
		}
		return b.readyLocked(ctx, info.ID, log)
	case !errors.Is(err, dockerapi.ErrNotFound):
		return "", &Failure{Code: CodeBuilder, Msg: "Docker could not be asked about the BuildKit container: " + agent.CleanText(err.Error(), 200)}
	}
	labels := map[string]string{LabelBuilder: b.cfg.Instance}
	if err := d.BuildNetworkEnsure(ctx, b.network(), labels); err != nil {
		return "", &Failure{Code: CodeBuilder, Msg: "the build network could not be created: " + agent.CleanText(err.Error(), 200)}
	}
	b.trimPreviewCaches(ctx, volume)
	if _, err := d.VolumeCreate(ctx, volume, labels); err != nil {
		return "", &Failure{Code: CodeBuilder, Msg: "the build cache volume could not be created: " + agent.CleanText(err.Error(), 200)}
	}
	if _, err := d.ImageInspect(ctx, BuildKitImage); err != nil {
		log.Line("== pulling the BuildKit image (first build only)")
		if err := d.ImagePullAuth(ctx, BuildKitImage, "", nil); err != nil {
			return "", &Failure{Code: CodeBuilder, Msg: "the BuildKit image could not be pulled: " + agent.CleanText(err.Error(), 200)}
		}
	}
	labels[LabelBuilderConfig] = configKey
	gcMB := set.CacheMB
	id, err := d.BuilderCreate(ctx, dockerapi.BuilderSpec{
		Name: b.name(), Image: BuildKitImage, Labels: labels, Network: b.network(),
		// No --oci-worker-no-process-sandbox: each RUN step gets its own PID namespace,
		// so it cannot signal or trace buildkitd (unmasked system paths allow that).
		Cmd: []string{"--oci-worker-gc=true",
			fmt.Sprintf("--oci-worker-gc-keepstorage=%d,0,%d", gcMB/2, gcMB)},
		Memory: int64(set.MemoryMB) << 20, NanoCPUs: int64(set.CPUsMilli) * 1_000_000, PidsLimit: PidsLimit,
		// apparmor=unconfined, or where the kernel restricts unprivileged user
		// namespaces, the serverdock-buildkit profile (unconfined plus userns).
		SecurityOpt: []string{"seccomp=unconfined", armor},
		// The API form of the CLI's --security-opt systempaths=unconfined.
		UnmaskSystemPaths: true,
		VolumeName:        volume, VolumeTarget: cacheTarget,
		OomScoreAdj: OOMScoreAdj,
	})
	if err != nil {
		if restricted && strings.Contains(strings.ToLower(err.Error()), "apparmor") {
			return "", &Failure{Code: CodeBuilder, Msg: "this server restricts unprivileged user namespaces (Ubuntu 23.10 and later), so BuildKit needs the " + AppArmorProfile +
				" AppArmor profile, and Docker could not use it. Load it with: sudo serverdock upgrade --reinstall (or: sudo apparmor_parser -r " + AppArmorProfilePath + "). Docker said: " + agent.CleanText(err.Error(), 200)}
		}
		return "", &Failure{Code: CodeBuilder, Msg: "the BuildKit container could not be created: " + agent.CleanText(err.Error(), 200)}
	}
	// `builder off` runs in a process of its own and may have run meanwhile: what was just
	// made goes again.
	if _, err := b.settings(ctx); err != nil {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sweepBound)
		defer cancel()
		if rerr := errors.Join(d.BuilderRemove(rctx, id), d.VolumeRemove(rctx, volume)); rerr != nil {
			b.cfg.Log.Warn("the builder that is off now could not be removed", "err", agent.CleanText(rerr.Error(), 200))
		}
		return "", err
	}
	log.Line("== starting the BuildKit container")
	if err := d.ContainerStart(ctx, id); err != nil {
		return "", &Failure{Code: CodeBuilder, Msg: "the BuildKit container could not be started: " + agent.CleanText(err.Error(), 200)}
	}
	return b.readyLocked(ctx, id, log)
}

// imageMatches reports whether the container runs the pinned image (by id).
func imageMatches(ctx context.Context, d Docker, imageID string) bool {
	info, err := d.ImageInspect(ctx, BuildKitImage)
	return err == nil && info.ID == imageID
}

// readyLocked waits until buildkitd answers (half-second steps, only while a build
// waits for it). When it does not (the container exited, or the wait ran out), the
// failure carries the container's last output lines, and the build log gets more of
// them: that output is the only place that says why (a user namespace the host
// refuses, for example).
func (b *Builder) readyLocked(ctx context.Context, id string, log *LogBuffer) (string, error) {
	deadline := time.Now().Add(b.cfg.readyWait)
	for {
		code, err := b.exec(ctx, id, readyArgv(), nil, io.Discard, io.Discard)
		if err == nil && code == 0 {
			b.id = id
			return id, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		exited := false
		var started time.Time
		if info, ierr := b.cfg.Docker.ContainerInspect(ctx, id); ierr == nil {
			exited, started = !info.State.Running, info.State.StartedAt
		}
		if exited || time.Now().After(deadline) {
			msg := "BuildKit did not become ready in time"
			if exited {
				msg = "the BuildKit container exited before it became ready"
			}
			tail := b.containerTail(ctx, id, readyLogLines, started, log.Redact)
			for _, l := range tail {
				log.Line("buildkitd: " + l)
			}
			if short := lastBytes(tail, readyMsgBytes); short != "" {
				msg += "; its last output: " + log.Redact(short)
			}
			return "", &Failure{Code: CodeBuilder, Msg: msg}
		}
		t := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return "", ctx.Err()
		case <-t.C:
		}
	}
}

// What a readiness failure shows of the BuildKit container's output: lines in the
// build log, and bytes (the last lines, joined) in the failure message.
const (
	readyLogLines = 30
	readyMsgBytes = 600
)

// containerTail returns the container's last n output lines since it last started
// (an earlier run's lines may come from another app's build), cleaned (G13), or
// nothing when Docker cannot give them. It is bounded by its own short deadline.
func (b *Builder) containerTail(ctx context.Context, id string, n int, since time.Time, redact func(string) string) []string {
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var buf limitedBuffer
	buf.max = 64 << 10
	_ = b.cfg.Docker.LogsSince(lctx, id, n, since, &buf)
	var out []string
	for _, l := range buf.redacted(redact) {
		out = append(out, agent.CleanText(l, 400))
	}
	if len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// lastBytes joins the last lines with " | ", keeping at most max bytes from the end.
func lastBytes(lines []string, max int) string {
	s := ""
	for i := len(lines) - 1; i >= 0; i-- {
		next := lines[i]
		if s != "" {
			next += " | " + s
		}
		if len(next) > max {
			if s == "" {
				return agent.CleanText(lines[i][len(lines[i])-max:], max)
			}
			break
		}
		s = next
	}
	return s
}

// limitedBuffer keeps at most max bytes and drops the rest without failing.
type limitedBuffer struct {
	b    strings.Builder
	max  int
	full bool // something was dropped
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	room := max(l.max-l.b.Len(), 0)
	l.full = l.full || len(p) > room
	l.b.Write(p[:min(len(p), room)])
	return len(p), nil
}

// redacted is what was kept, line by line, cleaned and then redacted, so that a later cut
// of a line leaves no start of a secret. A last line that the limit cut is left out: a
// secret cut in two is not recognised.
func (l *limitedBuffer) redacted(redact func(string) string) (out []string) {
	said := l.b.String()
	if l.full {
		said = said[:strings.LastIndexByte(said, '\n')+1]
	}
	for _, line := range strings.Split(said, "\n") {
		line = agent.CleanLogText(bundle.StripANSI(line), 3*len(line))
		if line = strings.TrimSpace(redact(line)); line != "" {
			out = append(out, line)
		}
	}
	return out
}

func (b *Builder) exec(ctx context.Context, id string, argv, env []string, stdout, stderr io.Writer) (int, error) {
	eid, err := b.cfg.Docker.ExecCreate(ctx, id, argv, env)
	if err != nil {
		return -1, err
	}
	return b.start(ctx, eid, stdout, stderr)
}

// Precheck resolves the repository host inside the BuildKit container's network
// namespace and judges every answer with rule 10 (plan 0002 M5). The remaining gap:
// BuildKit resolves the name again when it fetches, so a rebinding between this
// check and the fetch is possible (ADR 0021); the build network limits what it can
// reach.
func (b *Builder) precheck(ctx context.Context, id string, repo Repo) error {
	if testGitURL() != "" { // the test's own server, which no name resolves to
		return nil
	}
	if b.cfg.Policy == nil {
		return &Failure{Code: CodePrecheck, Msg: "the address check is not available on this server"}
	}
	pol, complete, err := b.cfg.Policy(ctx)
	if err != nil || !complete {
		return &Failure{Code: CodePrecheck, Msg: "this server's networks could not be read, so the repository address could not be checked; try again"}
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(repo.Host); err == nil {
		addrs = []netip.Addr{a}
	} else {
		addrs, err = b.resolve(ctx, id, repo.Host)
		if err != nil {
			return err
		}
	}
	if err := pol.CheckAll(addrs); err != nil {
		return &Failure{Code: CodePrecheck, Msg: "the repository host resolves to an address ServerDock does not fetch from (a private, local or metadata address)"}
	}
	return nil
}

// resolve runs getent (musl) and, if it is not there, busybox nslookup.
func (b *Builder) resolve(ctx context.Context, id, host string) ([]netip.Addr, error) {
	var out bytes.Buffer
	code, err := b.exec(ctx, id, resolveArgv(host), nil, &limitWriter{w: &out, n: 64 << 10}, io.Discard)
	if err == nil && code == 0 {
		return parseGetent(out.String()), nil
	}
	if err == nil && code == 2 { // getent: not found
		return nil, &Failure{Code: CodePrecheck, Msg: "the repository host name does not resolve"}
	}
	out.Reset()
	code, err = b.exec(ctx, id, []string{"nslookup", host}, nil, &limitWriter{w: &out, n: 64 << 10}, io.Discard)
	if err != nil || code != 0 {
		return nil, &Failure{Code: CodePrecheck, Msg: "the repository host name could not be resolved"}
	}
	return parseNslookup(out.String()), nil
}

// parseGetent reads "ADDRESS ..." lines.
func parseGetent(s string) []netip.Addr {
	var out []netip.Addr
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) == 0 {
			continue
		}
		if a, err := netip.ParseAddr(f[0]); err == nil {
			out = append(out, a)
		}
	}
	return out
}

// parseNslookup reads busybox nslookup output: the addresses after the "Name:" line
// (the lines before it describe the resolver).
func parseNslookup(s string) []netip.Addr {
	var out []netip.Addr
	seen := false
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "Name:") {
			seen = true
			continue
		}
		if !seen || !strings.HasPrefix(l, "Address") {
			continue
		}
		_, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		if a, err := netip.ParseAddr(f[0]); err == nil {
			out = append(out, a)
		}
	}
	return out
}

type limitWriter struct {
	w io.Writer
	n int
}

func (l *limitWriter) Write(p []byte) (int, error) {
	n := len(p)
	if l.n <= 0 {
		return n, nil
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	l.n -= len(p)
	_, err := l.w.Write(p)
	return n, err
}

// clearCacheRemoveBound bounds the volume removal of ClearCache.
const clearCacheRemoveBound = 5 * time.Minute

// ErrBuildActive is ClearCache while a build runs.
var ErrBuildActive = errors.New("a build is running; try again when it ends")

// CacheError is a ClearCache refusal: Conflict (the volume is in use, or is not ServerDock's)
// or Docker could not do it (a 503). Msg is cleaned and safe to show.
type CacheError struct {
	Conflict bool
	Msg      string
}

func (e *CacheError) Error() string { return e.Msg }

// ClearCache empties ServerDock's BuildKit caches (plan 0019 D10): it retires the BuildKit
// container, then removes the cache volumes (production's and the previews'), never forced
// and only after each volume's builder label is checked. It is refused while a build runs.
// removed is false when there was no cache volume (nothing to empty: not an error). A volume
// that is still in use is a conflict, never reported as success. A build that comes after
// takes b.mu when this returns and creates its volume again.
func (b *Builder) ClearCache(ctx context.Context) (removed bool, err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.active > 0 {
		return false, ErrBuildActive
	}
	if err := b.stopForClearLocked(ctx); err != nil {
		return false, err
	}
	others, lerr := b.cacheVolumes(ctx, b.volume()+"-")
	// Every cache is tried: one that stays does not keep the others.
	var failed *CacheError
	var stayed []string
	allConflicts := true // only then is it known that what stayed is still there
	for _, vol := range append([]string{b.volume()}, others...) {
		did, err := b.removeCacheVolumeLocked(ctx, vol)
		removed = removed || did
		var ce *CacheError
		if errors.As(err, &ce) {
			stayed = append(stayed, ce.Msg)
			allConflicts = allConflicts && ce.Conflict
			if failed == nil {
				failed = ce
			}
		}
	}
	if lerr != nil {
		b.cfg.Log.Warn("clear cache: the volumes could not be listed", "err", agent.CleanText(lerr.Error(), 200))
		stayed = append(stayed, "Docker could not list the volumes, so the caches of previews were not removed")
		allConflicts = false
		if failed == nil {
			failed = &CacheError{}
		}
	}
	if failed == nil {
		return removed, nil
	}
	msg := strings.Join(stayed, "; ")
	switch {
	case removed:
		msg += ". The other build caches were removed."
	case allConflicts:
		msg += ". Nothing was removed."
	default:
		msg += "."
	}
	return removed, &CacheError{Conflict: failed.Conflict, Msg: agent.CleanText(msg, 480)}
}

// stopForClearLocked retires the builder before a cache volume is removed.
func (b *Builder) stopForClearLocked(ctx context.Context) error {
	if b.idle != nil {
		b.idle.Stop()
		b.idle = nil
	}
	// No later call may reuse the id of a container that is about to be removed.
	b.id = ""
	d := b.cfg.Docker
	info, ierr := d.ContainerInspect(ctx, b.name())
	switch {
	case ierr == nil && info.Labels[LabelBuilder] == b.cfg.Instance:
		if rerr := b.retire(ctx, info); rerr != nil {
			b.cfg.Log.Warn("clear cache: " + rerr.Error())
			return &CacheError{Msg: "the BuildKit container could not be stopped or removed, so the cache was not touched"}
		}
	case ierr == nil:
		// A container with that name that is not ServerDock's builder: left alone.
	case !errors.Is(ierr, dockerapi.ErrNotFound):
		b.cfg.Log.Warn("clear cache: the BuildKit container could not be inspected", "err", agent.CleanText(ierr.Error(), 200))
		return &CacheError{Msg: "Docker could not be asked about the BuildKit container, so the cache was not touched"}
	}
	return nil
}

// removeCacheVolumeLocked removes one cache volume that carries our label.
func (b *Builder) removeCacheVolumeLocked(ctx context.Context, vol string) (bool, error) {
	d := b.cfg.Docker
	vi, verr := d.VolumeInspect(ctx, vol)
	switch {
	case errors.Is(verr, dockerapi.ErrNotFound):
		return false, nil
	case verr != nil:
		b.cfg.Log.Warn("clear cache: the volume could not be inspected", "err", agent.CleanText(verr.Error(), 200))
		return false, &CacheError{Msg: "Docker could not be asked about the build cache volume"}
	case vi.LabelsDropped || vi.Labels[LabelBuilder] != b.cfg.Instance:
		return false, &CacheError{Conflict: true, Msg: "the volume " + vol + " exists but is not ServerDock's build cache, so it was not removed"}
	}
	// A big cache can take minutes to delete, but never forever: an explicit bound.
	rctx, cancel := context.WithTimeout(ctx, clearCacheRemoveBound)
	defer cancel()
	switch rerr := d.VolumeRemove(rctx, vol); {
	case rerr == nil:
		return true, nil
	case errors.Is(rerr, dockerapi.ErrNotFound):
		return false, nil
	case errors.Is(rerr, dockerapi.ErrConflict):
		return false, &CacheError{Conflict: true, Msg: "Docker kept the build cache volume " + vol + ": a container still uses it"}
	default:
		b.cfg.Log.Warn("clear cache: the volume could not be removed", "err", agent.CleanText(rerr.Error(), 200))
		return false, &CacheError{Msg: "Docker could not remove the build cache volume, or did not answer in time: the cache may or may not be gone"}
	}
}

// Remove takes away everything this builder made: the container, the caches and the build
// network (`builder off`). The network goes only when it carries this builder's label.
func (b *Builder) Remove(ctx context.Context) error {
	if _, err := b.ClearCache(ctx); err != nil {
		return err
	}
	n, ok := b.cfg.Docker.(interface {
		NetworkRemoveIf(ctx context.Context, name string, check func(dockerapi.NetworkInfo) error) error
	})
	if !ok {
		return nil
	}
	err := n.NetworkRemoveIf(ctx, b.network(), func(i dockerapi.NetworkInfo) error {
		if i.Labels[LabelBuilder] != b.cfg.Instance {
			return errors.New("the network is not this builder's")
		}
		return nil
	})
	if errors.Is(err, dockerapi.ErrNotFound) {
		return nil
	}
	return err
}
