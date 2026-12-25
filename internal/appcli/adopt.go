package appcli

import (
	"context"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/adopt"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0044, D6: the adoptions, from the command line. An API token may read them; checking,
// adopting, going back and finishing need a signed-in session, so they are done in the panel.

const adoptInPanel = "that needs a signed-in session, which an API token is not: open Docker, then Adopt running containers, in the panel. Nothing was changed"

// adopt is `serverdock app adopt list | status PROJECT`.
func (c *cli) adopt(ctx context.Context, args []string) error {
	var sub string
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list":
		return c.adoptList(ctx, args)
	case "status":
		return c.adoptStatus(ctx, args)
	case "plan", "start", "go-back", "close":
		return &codeError{code: exitFailed, text: adoptInPanel}
	}
	return usageError("say adopt list, or adopt status PROJECT (serverdock app help)")
}

func (c *cli) adoptList(ctx context.Context, args []string) error {
	if _, err := c.parse("adopt list", args, 0, nil); err != nil {
		return err
	}
	var out adopt.ListOut
	if done, err := c.ask(ctx, "adopt.list", m{}, &out); done || err != nil {
		return err
	}
	if len(out.Adoptions) == 0 {
		c.say("Nothing has been adopted.")
		return nil
	}
	rows := [][]string{{"PROJECT", "FROM", "STATE"}}
	for _, a := range out.Adoptions {
		rows = append(rows, []string{a.Project, a.Source, a.Stage})
	}
	c.table(rows)
	return nil
}

// adoptStatus is the newest adoption of a project. It exits 0 when the app was adopted or a
// person closed the case, 1 when it was not adopted, and 125 while ServerDock is still at it.
func (c *cli) adoptStatus(ctx context.Context, args []string) error {
	pos, err := c.parse("adopt status", args, 1, nil)
	if err != nil {
		return err
	}
	var out adopt.ListOut
	done, err := c.ask(ctx, "adopt.list", m{"project": pos[0]}, &out)
	if err != nil || done {
		return err // with --json the answer says the state; the exit code says it was read
	}
	if len(out.Adoptions) == 0 {
		return &codeError{code: exitFailed, text: "there is no adoption of that name"}
	}
	a := out.Adoptions[0]
	c.say("%s (from %s): %s", a.Project, a.Source, a.Stage)
	if a.State == jobs.AdoptionClosed {
		c.say("Closed by a person; look at the apps to see what runs.")
	}
	if a.Reason != "" {
		c.say("Reason: %s", a.Reason)
	}
	if a.StoppedAt != "" {
		c.say("Old app stopped: %s", a.StoppedAt)
	}
	rows := [][]string{{"OLD CONTAINER", "NEW APP", "NOTE"}}
	for _, s := range a.Services {
		note := ""
		if s.Gone {
			note = "gone"
		} else if !s.WasRunning {
			note = "was stopped"
		}
		rows = append(rows, []string{s.Container, s.Service, note})
	}
	c.table(rows)
	if len(a.Actions) > 0 {
		can := map[string]string{"go_back": "go back", "close": "finish"}
		var words []string
		for _, x := range a.Actions {
			words = append(words, can[x])
		}
		c.say("In the panel you can: %s.", strings.Join(words, ", "))
	}
	switch {
	case a.Working:
		return &codeError{code: exitNotRun}
	case a.State == jobs.AdoptionAdopted || a.State == jobs.AdoptionClosed:
		return nil
	}
	return &codeError{code: exitFailed}
}
