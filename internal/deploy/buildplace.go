package deploy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// NextDeploy is the BuildNext kind that is the ordinary deploy of what was built.
const NextDeploy = "deploy"

// FollowUp queues, inside the transaction that records a good build, what was to follow it
// (plan 0045, for 0046). An error rolls both back.
type FollowUp func(ctx context.Context, tx *sql.Tx, next jobs.BuildNext, built Built) error

// Built is the image a build made.
type Built struct {
	Service      int64
	Tag, ImageID string
	// What the build was made from, for a deploy of it: the commit, the row of its
	// serverdock.toml (0 for none) and the folder of the repository the image holds.
	Commit string
	Config int64
	Folder string
}

// followUp ends a good build and queues what next says, in one transaction: once, and never
// after another end.
func (e *BuildEngine) followUp(b buildRow, next jobs.BuildNext, res build.Result, log *build.LogBuffer) error {
	run := e.FollowUps[next.Kind]
	if run == nil {
		return fmt.Errorf("nothing handles what follows of the kind %q", next.Kind)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return e.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		// A cancel, or a newer build, that arrived since: nothing follows after another end.
		var asked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM builds b JOIN jobs j ON j.id = b.job_id WHERE b.id = ? AND j.cancel_requested = 1)`, b.id).Scan(&asked); err != nil {
			return err
		}
		if asked {
			return errStopped
		}
		r, err := tx.ExecContext(ctx, `UPDATE builds SET status = 'succeeded', reason_code = NULL, reason = NULL, finished_at = ? WHERE id = ? AND status = 'running'`, e.stamp(), b.id)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return errors.New("the build is no longer running")
		}
		if err := run(ctx, tx, next, Built{Service: b.service, Tag: res.Tag, ImageID: res.ImageID, Commit: b.commit, Config: b.configID, Folder: b.folder}); err != nil {
			return err
		}
		return e.storeLogTx(ctx, tx, b, log)
	})
}

// CheckRecorded asks, without starting anything, whether the recorded commit of the app app
// can be built for the app newApp: the commit was built, newApp builds from Git, and there
// is a place for the build and its image (plan 0045).
func (e *BuildEngine) CheckRecorded(ctx context.Context, app int64, commit string, newApp int64) error {
	no := func(msg string) error { return &build.Failure{Code: build.CodePrecheck, Msg: msg} }
	if build.ValidCommit(commit) != nil || commit == "" {
		return no("the app has no recorded commit to build again")
	}
	var built, git bool
	var server sql.NullString
	err := e.DB.R.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM builds WHERE service_id = ?1 AND commit_sha = ?2 AND status = 'succeeded'),
		EXISTS (SELECT 1 FROM git_sources WHERE service_id = s.id), p.server_name
		FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?3`, app, commit, newApp).Scan(&built, &git, &server)
	switch {
	case err != nil:
		return no("the apps could not be read")
	case !built:
		return no("that commit was never built for this app")
	case !git:
		return no("the new app has no Git source to build from")
	}
	return e.checkPlace(ctx, server.String)
}

// checkPlace asks whether there is a place for a build of an app on server ("": this one) and
// for its image to go. A move asks it before the new app exists (plan 0046).
func (e *BuildEngine) checkPlace(ctx context.Context, server string) error {
	target, arch := LocalServer(), runtime.GOARCH
	if server != "" {
		target = RemoteServer(server)
		var err error
		if arch, err = e.checkTarget(ctx, target); err != nil {
			return err
		}
	}
	_, err := e.place(ctx, target, arch, false, nil)
	return err
}

// BuildRecorded builds the recorded commit of the service app again, for the server of the
// service newApp and under its name (plan 0045, used by plan 0046): an ordinary build of
// newApp, which sends no commit status. next is what the transaction that ends a good build
// queues; it goes into the build job's payload, so that a restart does not lose it.
func (e *BuildEngine) BuildRecorded(ctx context.Context, c actions.Call, app int64, commit string, newApp int64, next jobs.BuildNext) (jobs.BuildEnqueued, error) {
	if next.Kind != NextDeploy && e.FollowUps[next.Kind] == nil {
		return jobs.BuildEnqueued{}, fmt.Errorf("nothing handles what follows of the kind %q", next.Kind)
	}
	if err := e.CheckRecorded(ctx, app, commit, newApp); err != nil {
		return jobs.BuildEnqueued{}, err
	}
	n, err := recordedBuild(ctx, e.DB.R, c, newApp, commit, next)
	if err != nil {
		return jobs.BuildEnqueued{}, err
	}
	return e.Jobs.EnqueueBuild(ctx, n)
}

// errStopped is what follows a build that was asked to stop.
var errStopped = errors.New("the build was stopped")

// recordedBuild is the build of commit that BuildRecorded queues for newApp. A move queues it
// in the transaction that makes newApp (plan 0046).
func recordedBuild(ctx context.Context, q rowQuerier, c actions.Call, newApp int64, commit string, next jobs.BuildNext) (jobs.NewBuild, error) {
	g, ok, err := loadGit(ctx, q, newApp)
	if err != nil || !ok {
		return jobs.NewBuild{}, errors.New("the new app's source could not be read")
	}
	set, err := build.LoadSettings(ctx, q)
	if err != nil {
		return jobs.NewBuild{}, err
	}
	return jobs.NewBuild{ServiceID: newApp, Ref: g.branch, Commit: commit, Trigger: jobs.TriggerUser, Actor: jobs.ActorOf(c.Actor),
		TimeoutS: BuildJobTimeout(set), Next: &next}, nil
}

// place picks where the build of an app on target, a server with the processor arch, runs
// (plan 0045). A builder that cannot be used fails the build: it does not fall back to this
// server, whose memory the person wanted to spare.
func (e *BuildEngine) place(ctx context.Context, target Server, arch string, upload bool, p *build.Preview) (Server, error) {
	no := func(format string, a ...any) (Server, error) {
		return Server{}, &build.Failure{Code: build.CodeBuilder, Msg: fmt.Sprintf(format, a...)}
	}
	if p != nil && p.Fork {
		// A fork's work runs on the server kept for forks and nowhere else, never here. That
		// server and the preview on it are made by plan 0045's 45-B.
		kept := false
		if !target.Local {
			var err error
			if kept, err = ForkServer(ctx, e.DB.R, target.Name); err != nil {
				return no("the servers kept for forks could not be read")
			}
		}
		if !kept {
			return no("a fork's pull request is built only on the server kept for the previews of forks")
		}
		return e.usableBuilder(ctx, target, arch)
	}
	if upload {
		if arch != runtime.GOARCH {
			return no("a folder you send is built on this server, which is %s; %s is %s: build it from Git on an %s builder, or in GitHub Actions", runtime.GOARCH, target.Name, arch, arch)
		}
		return LocalServer(), nil
	}
	name, err := build.DefaultBuilder(ctx, e.DB.R, arch)
	switch {
	case err != nil:
		return no("the build settings could not be read")
	case name != "":
		// A second lock: neither setting lets one server be both.
		if kept, err := ForkServer(ctx, e.DB.R, name); err != nil {
			return no("the servers kept for forks could not be read")
		} else if kept {
			return no("%s is kept for the previews of forks, so it builds nothing else: choose another %s builder in Settings › Builds", name, arch)
		}
		return e.usableBuilder(ctx, RemoteServer(name), arch)
	case arch == runtime.GOARCH:
		return LocalServer(), nil
	}
	return no("%s needs an %s build: choose an %s builder in Settings › Builds, or build in GitHub Actions", target.Name, arch, arch)
}

// usableBuilder asks a builder server, before anything starts, whether it can build for arch.
func (e *BuildEngine) usableBuilder(ctx context.Context, srv Server, arch string) (Server, error) {
	got, err := e.builderArch(ctx, srv)
	if errors.Is(err, ErrAgentTooOld) {
		return Server{}, &build.Failure{Code: build.CodeBuilder, Msg: notBuilder(srv.Name)}
	}
	if err != nil {
		return Server{}, &build.Failure{Code: build.CodeBuilderOffline, Msg: builderLost(srv.Name, "cannot be used", agent.CleanText(err.Error(), 300))}
	}
	if got != arch {
		return Server{}, &build.Failure{Code: build.CodeBuilder, Msg: fmt.Sprintf("the builder server %s is %s, and this build needs %s", srv.Name, agent.CleanText(got, 16), arch)}
	}
	return srv, nil
}

// builderArch is the processor of a server that is connected and a builder.
func (e *BuildEngine) builderArch(ctx context.Context, srv Server) (string, error) {
	if e.Servers == nil {
		return "", errors.New("builder servers are not wired on this server")
	}
	lease, err := e.Servers.For(ctx, srv, agent.CapBuild)
	if err != nil {
		return "", err
	}
	defer lease.Release()
	info, _, err := lease.Ops.ServerInfo(ctx)
	if err != nil {
		return "", err
	}
	return info.Arch, nil
}

// runOn builds on a builder server and hands the image to req.Sink, or loads it into this
// server's Docker. The builder's lease is held for the whole build and transfer. An upload
// is built here whatever the builder is: a folder you send is built on this server.
func (e *BuildEngine) runOn(ctx context.Context, builder Server, req build.Request, log *build.LogBuffer, onStage func(string)) (build.Result, error) {
	if req.Source != nil {
		log.Line("== A folder you send is built on this server.")
		return e.Builder.Run(ctx, req, log, onStage)
	}
	if e.Servers == nil {
		return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: "builder servers are not wired on this server"}
	}
	var ours error // what this server's own Docker or disk said
	if req.Sink == nil {
		l, ok := e.Builder.(interface {
			LoadSink(tag string, log *build.LogBuffer) build.Sink
		})
		if !ok {
			return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: "this server cannot load an image a builder sends"}
		}
		load := l.LoadSink(req.Tag, log)
		req.Sink = func(ctx context.Context, archive io.Reader) (string, error) {
			id, err := load(ctx, archive)
			if err != nil {
				ours = build.LocalLoadFailure(err, log)
				err = ours
			}
			return id, err
		}
	}
	// The time limit is the panel's; the other limits are the builder's own.
	if req.TimeoutS == 0 {
		set, err := build.LoadSettings(ctx, e.DB.R)
		if err != nil {
			return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: "the build settings could not be read"}
		}
		req.TimeoutS = set.TimeoutS
	}
	lease, err := e.Servers.For(ctx, builder, agent.CapBuild)
	if errors.Is(err, ErrAgentTooOld) { // turned off since it was chosen
		return build.Result{}, &build.Failure{Code: build.CodeBuilder, Msg: notBuilder(builder.Name)}
	}
	if err != nil {
		return build.Result{}, &build.Failure{Code: build.CodeBuilderOffline, Msg: builderLost(builder.Name, "cannot be used", agent.CleanText(err.Error(), 300))}
	}
	defer lease.Release()
	// The builder is told the limit and is not trusted to keep it: a builder that only shows
	// signs of life must not hold the build's slot. The limit ends with the first byte of the
	// image, from where the sending's own limits hold.
	limit := e.builderLimit
	if limit <= 0 {
		limit = time.Duration(req.TimeoutS)*time.Second + builderMargin
	}
	bctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	timer := time.AfterFunc(limit, func() { cancel(errBuilderLate) })
	defer timer.Stop()
	sink := req.Sink
	req.Sink = func(ctx context.Context, src io.Reader) (string, error) {
		timer.Stop()
		return sink(ctx, src)
	}
	res, err := lease.Ops.RunBuild(bctx, req, log, onStage)
	if err != nil && ctx.Err() == nil && errors.Is(context.Cause(bctx), errBuilderLate) {
		return build.Result{}, &build.Failure{Code: build.CodeTimeout, Msg: errBuilderLate.Error()}
	}
	var f *build.Failure
	if errors.As(err, &f) && err != ours && f.Code == build.CodeBuilderOffline {
		return res, &build.Failure{Code: f.Code, Msg: builderLost(builder.Name, "was lost during the build", f.Msg), Left: f.Left}
	}
	if errors.As(err, &f) && err != ours && (f.Code == build.CodeBuilder || f.Code == build.CodeDiskFull) {
		return res, &build.Failure{Code: f.Code, Msg: builder.Name + ": " + f.Msg, Left: f.Left}
	}
	return res, err
}

// builderLost words a builder that is away: what to do first, the technical detail after it.
func builderLost(name, what, detail string) string {
	return "The builder server " + name + " " + what + ". Build again when it is connected. Details: " + sentence(detail)
}

// sentence ends a message with a full stop, and begins it with a capital where its first
// word is not a name.
func sentence(msg string) string {
	for _, w := range []string{"a ", "the ", "this ", "no "} {
		if strings.HasPrefix(msg, w) {
			msg = strings.ToUpper(msg[:1]) + msg[1:]
		}
	}
	if msg != "" && !strings.ContainsAny(msg[len(msg)-1:], ".!?") {
		msg += "."
	}
	return msg
}

// builderMargin is what a builder has on top of the build's time limit, for the fetch and for
// starting BuildKit.
const builderMargin = 5 * time.Minute

var errBuilderLate = errors.New("the builder server did not finish within the build's time limit")

// notBuilder words a server that lacks the capability of a builder: most often it was never
// turned on, or has been turned off.
func notBuilder(name string) string {
	return name + " is not a builder: run `serverdock-agent builder on` there and restart its agent, or upgrade the agent"
}
