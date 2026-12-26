package adopt

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// Plan 0044, D: M5 and D3-6. One check, after the old containers are stopped, after their data
// is copied, before each deploy and before the adoption is adopted: nothing that writes to the
// old data has come back or arrived. It uses the plan's own sharing rule.

// oldContainer is what the database says of one container that was stopped.
type oldContainer struct {
	ID, Name  string
	StartedAt string // written again after the stop
}

// stillStopped judges a fresh read of the old containers, asked for together. allowed are the
// ids a person accepted: the containers left alone, and those ticked as reading the data.
// Anything else goes back.
func stillStopped(read agentops.AdoptReadResult, old []oldContainer, allowed map[string]bool) error {
	if len(read.Containers) != len(old) {
		return errors.New("the old containers could not all be read")
	}
	for i, c := range read.Containers {
		name := old[i].Name
		switch {
		case c.ID != old[i].ID || c.ImageID == "":
			return fmt.Errorf("%s is gone, or was made again", name)
		case c.Running || slices.ContainsFunc(c.Refused, func(f agentops.AdoptFinding) bool { return f.Field == "state" }):
			return fmt.Errorf("%s runs again", name)
		case c.StartedAt != old[i].StartedAt:
			return fmt.Errorf("%s was started again since it was stopped", name)
		case c.Restart != "no":
			return fmt.Errorf("the restart policy of %s was changed again", name)
		}
		var newcomers []string
		for _, n := range c.Newcomers {
			if !allowed[n.ID] {
				newcomers = append(newcomers, n.Name)
			}
		}
		if len(newcomers) > 0 {
			return fmt.Errorf("a new container of the same app runs beside %s and may write to its data: %s. Stop it before the old app is used again", name, strings.Join(newcomers, ", "))
		}
		for _, m := range c.Mounts {
			switch {
			case m.Refused != "":
				return fmt.Errorf("%s of %s: %s", m.Target, name, m.Refused)
			case len(m.SharedWith) > 0:
				return fmt.Errorf("other containers can change the data at %s of %s now: %s", m.Target, name, strings.Join(m.SharedWith, ", "))
			case m.OthersMore || slices.ContainsFunc(m.Others, func(id string) bool { return !allowed[id] }):
				return fmt.Errorf("a container that was not there before uses the data at %s of %s: %s", m.Target, name, strings.Join(slices.Concat(m.ReadBy, m.Unchecked), ", "))
			}
		}
	}
	return nil
}
