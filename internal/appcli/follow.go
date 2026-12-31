package appcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

var errAnswer = errors.New("the panel's answer could not be read: is this ServerDock older or newer than the panel?")

var errInterrupted = errors.New("interrupted")

// again asks for something until step says it is done. A panel that restarts or a network
// that is away for a moment is waited for. A signal ends it with errInterrupted.
func (c *cli) again(ctx context.Context, step func(context.Context) (bool, error)) error {
	c.listen()
	type answer struct {
		done bool
		err  error
	}
	var away time.Time
	for {
		// A signal also ends a request that hangs.
		sctx, cancel := context.WithCancel(ctx)
		got := make(chan answer, 1)
		go func() {
			done, err := step(sctx)
			got <- answer{done, err}
		}()
		var a answer
		select {
		case a = <-got:
			cancel()
		case <-c.signals:
			cancel()
			<-got
			return errInterrupted
		}
		done, err := a.done, a.err
		switch {
		case err == nil:
			away = time.Time{}
			if done {
				return nil
			}
		case !passing(err):
			return err
		case away.IsZero():
			away = time.Now()
			c.note("The panel does not answer; trying again.")
		case time.Since(away) > c.patience:
			return err
		}
		select {
		case <-c.signals:
			return errInterrupted
		case <-time.After(c.poll):
		}
	}
}

func ended(status string) bool { return status != "queued" && status != "running" }

func (c *cli) deploy(ctx context.Context, args []string) error {
	var image, commit string
	var noWait, start bool
	pos, err := c.parse("deploy", args, 1, func(fl *flag.FlagSet) {
		fl.BoolVar(&start, "start", false, "")
		fl.StringVar(&image, "image", "", "")
		fl.StringVar(&commit, "commit", "", "")
		fl.BoolVar(&noWait, "no-wait", false, "")
	})
	if err != nil {
		return err
	}
	cl, err := c.client()
	if err != nil {
		return err
	}
	var s deploy.ServiceOut
	if err := cl.call(ctx, "services.get", m{"service": pos[0]}, &s); err != nil {
		return err
	}
	switch {
	case s.Git == nil && commit != "":
		return usageError("--commit is for an app that is built from git")
	case s.Git != nil && image != "":
		return usageError("--image is for an app that runs an image; this one is built from git")
	case s.Git == nil:
		in := m{"service": pos[0]}
		if image != "" {
			in["image_ref"] = image
		}
		return c.started(ctx, cl, "services.deploy", alsoStart(in, start), noWait)
	}
	in := m{"service": pos[0]}
	if commit != "" {
		in["commit"] = commit
	}
	var b deploy.BuildStartOut
	if err := cl.call(ctx, "builds.start", alsoStart(in, start), &b); err != nil {
		return unsure(err)
	}
	if b.Status == "duplicate" {
		c.note("That commit was already built or is being built: build #%d.", b.Build)
	}
	if noWait {
		if c.json {
			return c.printValue(b)
		}
		c.say("Build #%d of %s is queued; its deploy follows when it succeeds.", b.Build, pos[0])
		return nil
	}
	return c.followBuild(ctx, cl, pos[0], b.Build)
}

// followBuild waits for a build and then for the deploy that it queues.
func (c *cli) followBuild(ctx context.Context, cl *client, service string, build int) error {
	var got deploy.BuildGetOut
	stage := ""
	err := c.again(ctx, func(ctx context.Context) (bool, error) {
		if err := cl.call(ctx, "builds.get", m{"service": service, "number": build}, &got); err != nil {
			return false, err
		}
		if s := first(got.Build.Stage, got.Build.Status); s != stage && !ended(got.Build.Status) {
			stage = s
			c.note("Build #%d: %s", build, stage)
		}
		return ended(got.Build.Status), nil
	})
	if errors.Is(err, errInterrupted) {
		return &codeError{exitStopped, fmt.Sprintf("no longer waiting; build #%d goes on", build)}
	} else if err != nil {
		return fmt.Errorf("%s. Build #%d may still go on; its end is not known", plain(err), build)
	}
	if got.Build.Status != "succeeded" || got.Build.Deploy == nil {
		return &codeError{exitFailed, agent.CleanText(fmt.Sprintf("build #%d %s: %s", build, got.Build.Status, first(got.Build.Reason, "no reason was recorded")), 1000)}
	}
	return c.follow(ctx, cl, service, *got.Build.Deploy)
}

func (c *cli) redeploy(ctx context.Context, args []string) error {
	var noWait, start bool
	pos, err := c.parse("redeploy", args, 1, func(fl *flag.FlagSet) {
		fl.BoolVar(&noWait, "no-wait", false, "")
		fl.BoolVar(&start, "start", false, "")
	})
	if err != nil {
		return err
	}
	cl, err := c.client()
	if err != nil {
		return err
	}
	return c.started(ctx, cl, "services.redeploy", alsoStart(m{"service": pos[0]}, start), noWait)
}

func (c *cli) rollback(ctx context.Context, args []string) error {
	var to int
	var noWait, start bool
	pos, err := c.parse("rollback", args, 1, func(fl *flag.FlagSet) {
		fl.BoolVar(&start, "start", false, "")
		fl.IntVar(&to, "to", 0, "")
		fl.BoolVar(&noWait, "no-wait", false, "")
	})
	if err != nil {
		return err
	}
	if to < 1 {
		return usageError("say which version with --to N (serverdock app call deploys.list lists them)")
	}
	cl, err := c.client()
	if err != nil {
		return err
	}
	return c.started(ctx, cl, "services.rollback", alsoStart(m{"service": pos[0], "to": to}, start), noWait)
}

func (c *cli) restart(ctx context.Context, args []string) error {
	pos, err := c.parse("restart", args, 1, nil)
	if err != nil {
		return err
	}
	var out deploy.RestartOut
	if done, err := c.ask(ctx, "services.restart", m{"service": pos[0]}, &out); done || err != nil {
		return unsure(err)
	}
	c.say("The restart of %s is queued.", pos[0])
	return nil
}

// alsoStart adds what --start says: a stopped app is deployed and started. It is sent only
// when asked for, so that a panel that does not know it still takes the rest.
func alsoStart(in m, start bool) m {
	if start {
		in["start"] = true
	}
	return in
}

// started queues a deploy and follows it.
func (c *cli) started(ctx context.Context, cl *client, action string, in m, noWait bool) error {
	var d deploy.DeployOut
	if err := cl.call(ctx, action, in, &d); err != nil {
		return unsure(err)
	}
	if d.Warning != "" {
		c.note("Warning: %s", d.Warning)
	}
	if !noWait {
		return c.follow(ctx, cl, d.Service, d.Deploy)
	}
	if c.json {
		return c.printValue(d)
	}
	c.say("Deploy #%d of %s is queued.", d.Deploy, d.Service)
	return nil
}

func (c *cli) follow(ctx context.Context, cl *client, service string, number int) error {
	var got deploy.DeploysGetOut
	stage := ""
	err := c.again(ctx, func(ctx context.Context) (bool, error) {
		if err := cl.call(ctx, "deploys.get", m{"service": service, "number": number}, &got); err != nil {
			return false, err
		}
		if s := first(got.Deploy.Stage, got.Deploy.Status); s != stage && !ended(got.Deploy.Status) {
			stage = s
			c.note("Deploy #%d: %s", number, strings.ReplaceAll(stage, "_", " "))
		}
		return ended(got.Deploy.Status), nil
	})
	if errors.Is(err, errInterrupted) {
		return &codeError{exitStopped, fmt.Sprintf("no longer waiting; deploy #%d goes on", number)}
	} else if err != nil {
		return fmt.Errorf("%s. Deploy #%d may still go on; its end is not known", plain(err), number)
	}
	if c.json {
		if err := c.printValue(got); err != nil {
			return err
		}
	}
	d := got.Deploy
	if d.Status == "succeeded" {
		if !c.json {
			c.say("Deploy #%d of %s is live.", number, service)
		}
		return nil
	}
	text := fmt.Sprintf("deploy #%d %s: %s", number, d.Status, first(d.Reason, "no reason was recorded"))
	switch d.AppSafe {
	case "yes":
		text += " The version before it still runs."
	case "no":
		text += " The app may be down."
	}
	return &codeError{exitFailed, agent.CleanText(text, 1200)}
}

// command is `run`: a one-off command, its output and its exit code.
func (c *cli) command(ctx context.Context, args []string) error {
	var argv []string
	for i, a := range args {
		if a == "--" {
			args, argv = args[:i], args[i+1:]
			break
		}
	}
	var timeout time.Duration
	pos, err := c.parse("run", args, -1, func(fl *flag.FlagSet) { fl.DurationVar(&timeout, "timeout", time.Hour, "") })
	if err != nil {
		return err
	}
	if len(pos) != 1 || len(argv) == 0 {
		return usageError("put the command after --, like: serverdock app run shop/web -- npm run migrate")
	}
	if timeout < 10*time.Second || timeout%time.Second != 0 {
		return usageError("--timeout must be whole seconds, at least 10, like 10s or 5m")
	}
	notRun := func(err error) error { return &codeError{exitNotRun, plain(err)} }
	cl, err := c.client()
	if err != nil {
		return notRun(err)
	}
	var started deploy.RunCommandOut
	c.listen() // a Ctrl-C from here on stops the command, even one that came while it was being started
	if err := cl.call(ctx, "services.run_command", m{"service": pos[0], "command": argv, "timeout_s": int(timeout / time.Second)}, &started); err != nil {
		return notRun(unsure(err))
	}
	id := started.Run.ID
	ref := m{"service": pos[0], "run": id}
	c.note("Run %d started in %s. Ctrl-C stops it.", id, pos[0])

	run, stopping := started.Run, false
	for {
		err = c.again(ctx, func(ctx context.Context) (bool, error) {
			var l deploy.CommandRunsOut
			if err := cl.call(ctx, "services.command_runs", ref, &l); err != nil {
				return false, err
			}
			if len(l.Runs) != 1 {
				return false, errors.New("the run's record is gone, so its end is not known")
			}
			run = l.Runs[0]
			return run.State != deploy.TaskRunning, nil
		})
		if !errors.Is(err, errInterrupted) {
			break
		}
		left := fmt.Sprintf("run %d was left running in %s", id, pos[0])
		if stopping {
			return &codeError{exitStopped, left}
		}
		stopping = true
		if serr := cl.call(ctx, "services.command_stop", ref, nil); serr != nil {
			c.note("It could not be stopped: %s. Ctrl-C again to leave it running.", plain(serr))
		} else {
			c.note("Stopping it. Ctrl-C again to stop waiting.")
		}
	}
	if err != nil {
		return &codeError{exitNotRun, fmt.Sprintf("run %d may still be going: %s", id, plain(err))}
	}
	var o deploy.CommandOutputOut
	if err := cl.call(ctx, "services.command_output", ref, &o); err != nil {
		c.note("Its output could not be read: %s", plain(err))
	}
	if c.json {
		if err := c.printValue(m{"run": run, "text": o.Text, "cut": o.Cut}); err != nil {
			return err
		}
	} else {
		if o.Cut {
			c.note("(only the end of the output is kept)")
		}
		if text := agent.CleanLogText(o.Text, 64<<10); text != "" {
			fmt.Fprintln(c.out, strings.TrimSuffix(text, "\n"))
		}
	}
	reason := agent.CleanText(run.Reason, 600)
	switch {
	case run.State == deploy.TaskSucceeded:
		return nil
	case run.State == deploy.TaskTimedOut:
		return &codeError{exitTimedOut, first(reason, "it took too long and was stopped")}
	case run.State == deploy.TaskCancelled:
		return &codeError{exitStopped, first(reason, "it was stopped")}
	case run.State == deploy.TaskFailed && run.ExitCode != nil && *run.ExitCode > 0 && *run.ExitCode < 256:
		return &codeError{*run.ExitCode, ""}
	}
	return &codeError{exitNotRun, first(reason, "it did not run")}
}

// sentence is what an error says, ready for another sentence after it.
func sentence(err error) string { return strings.TrimSuffix(plain(err), ".") }

// unsure adds what a lost answer means for a call that starts something: it is not tried
// again, because it may have worked.
func unsure(err error) error {
	var ae *apiError
	if err == nil || errors.As(err, &ae) || !passing(err) {
		return err
	}
	return errors.New(sentence(err) + ". It may have started all the same: look before you try again")
}

func first(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}
