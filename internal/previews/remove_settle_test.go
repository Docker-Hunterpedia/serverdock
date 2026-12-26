package previews

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"time"
)

func (s *settleRig) close(at int) {
	s.t.Helper()
	if got := s.event(ev{"closed", shaA, at, false}); got != "" {
		s.t.Fatal(got)
	}
	s.settle()
}

func (s *settleRig) reopen(at int) {
	s.t.Helper()
	if got := s.event(ev{"reopened", shaA, at, false}); got != "" {
		s.t.Fatal(got)
	}
	s.settle()
}

// gone runs the deletes to the end and wants the preview closed and its project gone.
func (s *settleRig) gone() {
	s.t.Helper()
	s.end("service_delete", ok) // the programs
	s.settle()
	s.end("service_delete", ok) // then the database
	s.settle()
	if got := s.state() + "|" + s.count("projects") + " " + s.count("services") + " " + s.count("domains WHERE kind = 'app'") + " " + s.pending(); got != "closed|1 2 1 " {
		s.t.Fatal(got)
	}
}

// Closed by the event, the age, the button and a base project that is gone: the same way.
func TestRemovalFourWays(t *testing.T) {
	for name, end := range map[string]func(*settleRig){
		"event": func(s *settleRig) { s.close(2) },
		"age": func(s *settleRig) {
			s.now = s.now.Add(30 * 24 * time.Hour)
			s.p.Daily(context.Background())
		},
		"button": func(s *settleRig) {
			if _, err := s.removeButton(); err != nil {
				s.t.Fatal(err)
			}
			s.settle()
		},
		"the base project is gone": func(s *settleRig) {
			s.exec(`DELETE FROM preview_settings`)
			s.settle()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSettleRig(t, nil)
			s.activate()
			end(s)
			// The programs first; the database after them.
			if got := s.pending(); got != "service_delete shop-pr-1/web" {
				t.Fatal(got, s.state())
			}
			s.gone()
			if len(s.alerts) != 0 {
				t.Error(s.alerts)
			}
		})
	}
}

// A failed delete is not repeated until a start, the daily run or the button; it raises the
// one alert there is.
func TestRemovalFailedDeleteRunsOnce(t *testing.T) {
	for name, again := range map[string]func(*settleRig){
		"the daily run": func(s *settleRig) { s.p.Daily(context.Background()) },
		"a start":       func(s *settleRig) { s.boot() },
		"the button": func(s *settleRig) {
			if _, err := s.removeButton(); err != nil {
				s.t.Fatal(err)
			}
			s.settle()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSettleRig(t, nil)
			s.activate()
			s.close(2)
			s.now = s.now.Add(time.Second)
			s.end("service_delete", failed) // its server is offline
			s.settle()
			s.settle()
			if got := s.pending(); got != "" {
				t.Fatal(got)
			}
			if got := s.state(); !strings.HasPrefix(got, "removing: removing web failed") {
				t.Fatal(got)
			}
			if len(s.alerts) == 0 || !strings.Contains(s.alerts[0], "Removal of a preview failed: shop-pr-1: ") || !strings.Contains(s.alerts[0], "removing web failed") ||
				!strings.Contains(s.alerts[0], "Still there: the services db, web of project shop-pr-1, with their volumes") {
				t.Fatal(s.alerts)
			}
			// The page says why (systems S4); the alert does not carry the job's words.
			var why string
			if err := s.st.R.QueryRow(`SELECT error FROM jobs WHERE kind = 'service_delete' AND state = 'failed'`).Scan(&why); err != nil {
				t.Fatal(err)
			}
			if got := s.state(); !strings.Contains(got, "(web: "+why+")") || strings.Contains(s.alerts[0], why) {
				t.Fatal(got, why)
			}
			s.now = s.now.Add(time.Second)
			again(s)
			if got := s.pending(); got != "service_delete shop-pr-1/web" {
				t.Fatal(got, s.state())
			}
			s.gone()
		})
	}
}

// A crash in the middle of a removal (crash point 9): a start goes on.
func TestRemovalResumes(t *testing.T) {
	s := newSettleRig(t, nil)
	s.activate()
	s.event(ev{"closed", shaA, 2, false}) // no settle: the process died
	s.boot()
	if got := s.pending(); got != "service_delete shop-pr-1/web" {
		t.Fatal(got, s.state())
	}
	s.end("service_delete", interrupted)
	s.boot()
	s.end("service_delete", ok)
	s.boot()
	s.end("service_delete", ok)
	s.boot()
	if got := s.state() + " " + s.count("projects"); got != "closed 1" {
		t.Fatal(got)
	}
}

func TestRemovalRefusesAnotherProject(t *testing.T) {
	for name, set := range map[string]string{
		"not an environment":  `environment = 'production', environment_of = NULL`,
		"another environment": `environment = 'pr-2'`,
		"of another project":  `environment_of = 'blog'`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newSettleRig(t, nil)
			s.activate()
			s.exec(`UPDATE projects SET ` + set + ` WHERE name = 'shop-pr-1'`)
			s.close(2)
			s.p.Daily(context.Background())
			if got := s.pending() + "|" + s.count("services") + "|" + s.state(); got != "|4|removing: the project is not this preview's: nothing was deleted" {
				t.Fatal(got)
			}
			if len(s.alerts) == 0 {
				t.Error("no alert")
			}
		})
	}
}

func TestRemovalWhileCreating(t *testing.T) {
	for name, reach := range map[string]func(*settleRig){
		"the database deploys": func(s *settleRig) { s.open() },
		"the data is copied": func(s *settleRig) {
			s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
			s.open()
			s.end("deploy", ok)
			s.settle()
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSettleRig(t, nil)
			reach(s)
			s.close(2)
			// The copy of the data is stopped; a waiting deploy goes with its service.
			if got := s.count("jobs WHERE kind = 'preview_seed' AND state IN ('queued', 'running')"); got != "0" {
				t.Fatal(got, s.pending())
			}
			s.gone()
		})
	}
}

// Reopened at the same commit, during the removal and after it: a new project, and the data
// is copied again.
func TestRemovalThenReopened(t *testing.T) {
	for _, during := range []bool{true, false} {
		t.Run("during="+strconv.FormatBool(during), func(t *testing.T) {
			s := newSettleRig(t, nil)
			s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
			s.backup()
			s.open()
			s.end("deploy", ok)
			s.settle()
			s.end("preview_seed", ok)
			s.settle()
			before := s.text(`SELECT project_id FROM previews`)
			s.close(2)
			if during {
				s.reopen(3)
				if got := s.pending(); got != "service_delete shop-pr-1/web" {
					t.Fatal(got, s.state())
				}
			}
			s.end("service_delete", ok)
			s.settle()
			s.end("service_delete", ok)
			s.settle()
			if !during {
				s.reopen(3)
			}
			if got := s.pending() + "|" + s.state(); got != "deploy shop-pr-1/db|creating" {
				t.Fatal(got)
			}
			if got := s.text(`SELECT project_id || ' ' || ifnull(seeded_at, '-') FROM previews`); got == before+" -" || !strings.HasSuffix(got, " -") {
				t.Fatal(got, before)
			}
			s.end("deploy", ok)
			s.settle()
			if got := s.pending(); got != "preview_seed" {
				t.Fatal(got)
			}
		})
	}
}

// The last delete ends a fork's approval: reopened or rebuilt while it was still being
// removed, at the same commit or a new one, it waits.
func TestRemovalEndsTheApproval(t *testing.T) {
	for _, head := range []string{shaA, shaB} {
		for reason, want := range map[string]string{"reopened": "waiting -", "closed": "closed -"} {
			s := newSettleRig(t, nil)
			s.event(ev{"opened", shaA, 1, false})
			s.exec(`UPDATE previews SET state = 'removing', reason_code = ?, fork = 1, approved_sha = head_sha, approved_by = 1, approved_at = 'x', head_sha = ?`, reason, head)
			s.exec(`UPDATE preview_settings SET server_name = NULL`)
			s.settle()
			if got := s.text(`SELECT state || ' ' || ifnull(approved_sha || approved_at, '-') FROM previews`) + s.pending(); got != want {
				t.Errorf("%s at %.1s: %q, want %q", reason, head, got, want)
			}
		}
	}
}

type caches struct {
	kept     [][]int64
	err      error
	deadline time.Duration
}

func (c *caches) RemoveUnused(ctx context.Context, keep []int64) error {
	if d, ok := ctx.Deadline(); ok {
		c.deadline = time.Until(d)
	}
	c.kept = append(c.kept, keep)
	return c.err
}

// The daily run removes old closed rows, and the builder is told which projects have an open
// preview: every other cache goes, also that of a deleted project.
func TestDaily(t *testing.T) {
	s := newSettleRig(t, nil)
	c := &caches{err: errors.New("busy")}
	s.p.Caches = c
	s.open()
	s.p.Daily(context.Background())
	if c.deadline <= 0 || c.deadline > dailyBound {
		t.Error("the previews' part of the daily run has no limit: ", c.deadline)
	}
	s.close(2)
	s.gone()
	s.p.Daily(context.Background())
	if got := fmt.Sprint(c.kept); got != "[[1] []]" || s.count("previews") != "1" {
		t.Fatal(got, s.state())
	}
	s.now = s.now.Add(31 * 24 * time.Hour)
	s.p.Daily(context.Background())
	if got := s.count("previews"); got != "0" {
		t.Fatal(got)
	}
}

// Security L2: removing a preview stops a running copy, also when there is no program whose
// delete would stop it.
func TestRemovalStopsARunningCopy(t *testing.T) {
	for _, programs := range []bool{true, false} {
		s := newSettleRig(t, nil)
		s.exec(`UPDATE preview_settings SET seed_json = '["db"]', login_user = 'u', login_hash = 'h'`)
		s.backup()
		s.open()
		s.end("deploy", ok)
		s.settle()
		s.exec(`UPDATE jobs SET state = 'running' WHERE kind = 'preview_seed'`)
		if !programs {
			s.exec(`DELETE FROM services WHERE name = 'web' AND project_id IN (SELECT project_id FROM previews)`)
		}
		s.close(2)
		if got := s.count("jobs WHERE kind = 'preview_seed' AND cancel_requested = 1 AND cancel_reason = ?", jobs.ReasonDeleted); got != "1" {
			t.Fatal(programs, got, s.pending())
		}
		// Its database stays until the copy has ended.
		if s.count("services WHERE name = 'db' AND project_id IN (SELECT project_id FROM previews)") != "1" || strings.Contains(s.pending(), "service_delete shop-pr-1/db") {
			t.Fatal(programs, s.pending())
		}
	}
}
