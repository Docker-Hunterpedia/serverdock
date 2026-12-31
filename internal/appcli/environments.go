package appcli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// envs prints environments.get.
func (c *cli) envs(ctx context.Context, args []string) error {
	pos, err := c.parse("envs", args, 1, nil)
	if err != nil {
		return err
	}
	var out deploy.EnvironmentsGetOut
	if done, err := c.ask(ctx, "environments.get", m{"project": pos[0]}, &out); done || err != nil {
		return err
	}
	if out.ProductionMissing {
		c.say("The production project %s was deleted.", out.Project)
	}
	rows := [][]string{{"ENVIRONMENT", "APP", "STATE", "VERSION", "COMMIT", "SERVER", "IMAGE"}}
	for _, e := range out.Environments {
		for _, s := range e.Services {
			v := ""
			if s.Deploy != nil {
				v = "#" + strconv.Itoa(*s.Deploy)
			}
			commit := s.Commit
			if len(commit) > 12 {
				commit = commit[:12]
			}
			rows = append(rows, []string{e.Environment, e.Project + "/" + s.Name, s.State, v, commit, e.Server, s.Image})
		}
	}
	if len(rows) > 1 {
		c.table(rows)
	}
	return nil
}

// promote is services.promote; without --to the target is the app of the same name in production.
func (c *cli) promote(ctx context.Context, args []string) error {
	var to string
	var noWait, start bool
	pos, err := c.parse("promote", args, 1, func(fl *flag.FlagSet) {
		fl.BoolVar(&start, "start", false, "")
		fl.StringVar(&to, "to", "", "")
		fl.BoolVar(&noWait, "no-wait", false, "")
	})
	if err != nil {
		return err
	}
	from := pos[0]
	cl, err := c.client()
	if err != nil {
		return err
	}
	if to == "" {
		if to, err = productionApp(ctx, cl, from); err != nil {
			return err
		}
	}
	c.note("Promoting %s to %s", from, to)
	var d deploy.PromoteOut
	if err := cl.call(ctx, "services.promote", alsoStart(m{"from": from, "to": to}, start), &d); err != nil {
		var ae *apiError
		if errors.As(err, &ae) && ae.Code == deploy.CodeOtherImage {
			said := *ae // the message is what is printed
			said.Message += fmt.Sprintf(". This command does not acknowledge that; an administrator can with: app call services.promote '{\"from\":%q,\"to\":%q,\"deploy\":%d,\"ack_other_image\":true}'", from, to, namedDeploy(ae.Message))
			return &said
		}
		return unsure(err)
	}
	if d.Notice != "" {
		c.note("%s", d.Notice)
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

// namedDeploy is the number of the version the other_image refusal named, so that the command
// printed acknowledges that one and no later one. 0 (which the server refuses) when it names none.
func namedDeploy(message string) int {
	_, rest, _ := strings.Cut(message, "It would be deploy #")
	digits, _, _ := strings.Cut(rest, " ")
	n, _ := strconv.Atoi(digits)
	return n
}

// productionApp is the app of the same name in the production of from's environment.
func productionApp(ctx context.Context, cl *client, from string) (string, error) {
	project, name, ok := strings.Cut(from, "/")
	if !ok || project == "" || name == "" {
		return "", usageError("an app is PROJECT/NAME")
	}
	var out deploy.ProjectsOut
	if err := cl.call(ctx, "projects.list", m{}, &out); err != nil {
		return "", err
	}
	of, found := "", false
	exists := map[string]bool{}
	for _, p := range out.Projects {
		exists[p.Name] = true
		if p.Name == project {
			of, found = p.EnvironmentOf, true
		}
	}
	switch {
	case !found:
		return "", errors.New("no project " + project)
	case of == "":
		return "", usageError(from + " is in production already: say where with --to PROJECT/NAME")
	case !exists[of]:
		return "", fmt.Errorf("the production project %s was deleted: say where with --to PROJECT/NAME", of)
	}
	return of + "/" + name, nil
}
