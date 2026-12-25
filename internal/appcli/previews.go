package appcli

import (
	"context"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/previews"
)

// previews prints previews.list, or asks for one preview to be built again (plan 0045). Approving a
// commit is not here: it needs a signed-in administrator in the panel.
func (c *cli) previews(ctx context.Context, args []string) error {
	pos, err := c.parse("previews", args, -1, nil)
	if err != nil {
		return err
	}
	switch {
	case len(pos) == 1:
		return c.previewList(ctx, pos[0])
	case len(pos) == 3 && pos[1] == "rebuild":
		number, err := strconv.Atoi(pos[2])
		if err != nil || number < 1 {
			return usageError("the number of the pull request, such as: previews " + pos[0] + " rebuild 12")
		}
		return c.previewRebuild(ctx, pos[0], number)
	}
	return usageError("see serverdock app help")
}

func (c *cli) previewList(ctx context.Context, project string) error {
	var out previews.ListOut
	if done, err := c.ask(ctx, "previews.list", m{"project": project}, &out); done || err != nil {
		return err
	}
	if len(out.Previews) == 0 {
		c.say("%s has no previews.", project)
		return nil
	}
	rows := [][]string{{"PR", "STATE", "COMMIT", "FROM", "SERVER", "ADDRESS", "NOTE"}}
	for _, p := range out.Previews {
		from, note, server := "own branch", p.Reason, p.Server
		if p.Fork {
			from = "fork or bot"
		}
		if p.NeedsApproval {
			note = strings.TrimSpace("needs approval in the panel. " + note)
		}
		if server == "" {
			server = "local"
		}
		commit := p.Commit
		if len(commit) > 12 {
			commit = commit[:12]
		}
		rows = append(rows, []string{strconv.Itoa(p.Number), p.State, commit, from, server, strings.Join(p.Addresses, ", "), note})
	}
	c.table(rows)
	return nil
}

func (c *cli) previewRebuild(ctx context.Context, project string, number int) error {
	cl, err := c.client()
	if err != nil {
		return err
	}
	var out previews.PreviewOut
	if err := cl.call(ctx, "previews.rebuild", m{"project": project, "number": number}, &out); err != nil {
		return unsure(err)
	}
	if c.json {
		return c.printValue(out)
	}
	// What the server answered: a fork's commit waits for an approval, a full server says limit.
	state := out.State
	if out.Reason != "" {
		state += ": " + out.Reason
	}
	if out.NeedsApproval {
		state += " (needs approval in the panel)"
	}
	if out.ReasonCode == "reopened" {
		state += " and starts again when the removal is done"
	}
	c.say("The preview of pull request %d is now %s. See it with: serverdock app previews %s", number, state, project)
	return nil
}
