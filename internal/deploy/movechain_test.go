package deploy

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// chain is an app moved twice: A on this server to B on web2 and from there to C, here
// again. Each move takes the project's name and the domain along.
type chain struct {
	*moveRig
	a, b, c       int64
	first, second int64 // the moves
}

func newChain(t *testing.T) *chain {
	t.Helper()
	m := newMoveRig(t)
	m.domain(t, "shop.example.com", m.old, "")
	c := &chain{moveRig: m, a: m.old}
	move := func(service int64, server string) (to, move int64) {
		ref := c.ref(t, service)
		in := m.planned("moves.plan", `{"service":"`+ref+`","server":"`+server+`","keep_name":true}`)
		res, err := m.reg.Invoke(context.Background(), adminActor(), "moves.move", []byte(in), actions.Options{Confirm: ref})
		if err != nil {
			t.Fatal(err)
		}
		out := res.Out.(MoveOut)
		if err := m.st.R.QueryRow(`SELECT to_service_id FROM app_moves WHERE id = ?`, out.Move).Scan(&to); err != nil {
			t.Fatal(err)
		}
		mustExec(t, m.st, `UPDATE app_moves SET state = 'running' WHERE id = ?`, out.Move)
		if err := m.st.WriteTx(context.Background(), func(tx *sql.Tx) error {
			return m.runner.moveCommit(context.Background(), tx, DataDeploy{Job: out.Job, Service: to, Snapshot: Snapshot{Move: out.Move}})
		}); err != nil {
			t.Fatal(err)
		}
		mustExec(t, m.st, `UPDATE services SET active_deploy_id = (SELECT id FROM deploys WHERE service_id = ?1) WHERE id = ?1`, to)
		mustExec(t, m.st, `UPDATE deploys SET status = 'succeeded', image_id = ?, repo_digest = ? WHERE service_id = ?`,
			"sha256:"+strings.Repeat("d", 64), moveDigest, to)
		mustExec(t, m.st, `UPDATE jobs SET state = 'succeeded' WHERE id = ?`, out.Job)
		// The new app's volume has a size too: the next move asks for it.
		m.ops.volSizes = append(m.ops.volSizes, dockerapi.VolumeSize{Name: volumeName(instance, to, "data", ""), Size: 100, SizeKnown: true})
		return to, out.Move
	}
	c.b, c.first = move(c.a, "web2")
	c.c, c.second = move(c.b, "local")
	return c
}

func (c *chain) ref(t *testing.T, service int64) (ref string) {
	t.Helper()
	if err := c.st.R.QueryRow(`SELECT p.name || '/' || s.name FROM services s JOIN projects p ON p.id = s.project_id WHERE s.id = ?`, service).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	return ref
}

func (c *chain) plan(t *testing.T, service int64) GoBackPlanOut {
	t.Helper()
	out, err := c.invoke(adminActor(), "moves.back_plan", map[string]any{"service": c.ref(t, service)})
	if err != nil {
		t.Fatal(err)
	}
	return out.(GoBackPlanOut)
}

// goBack goes back from service, ticking what is asked, and waits for it.
func (c *chain) goBack(t *testing.T, service int64) error {
	t.Helper()
	p := c.plan(t, service)
	accept := []string{}
	for _, tick := range p.Ticks {
		accept = append(accept, `"`+tick.Key+`"`)
	}
	ref := c.ref(t, service)
	in := c.planned("moves.back_plan", `{"service":"`+ref+`","accept":[`+strings.Join(accept, ",")+`]}`)
	res, err := c.reg.Invoke(context.Background(), adminActor(), "moves.go_back", []byte(in), actions.Options{Confirm: ref})
	if err != nil {
		return err
	}
	c.sched.OpenGate()
	if state := c.wait(res.Out.(GoBackOut).Job); state != jobs.StateSucceeded {
		t.Fatal(state)
	}
	return nil
}

func (c *chain) holder(t *testing.T) (service int64) {
	t.Helper()
	if err := c.st.R.QueryRow(`SELECT service_id FROM domains WHERE name = 'shop.example.com'`).Scan(&service); err != nil {
		t.Fatal(err)
	}
	return service
}

// An app that was moved twice goes back one move at a time, the newest first, and the first
// app of the chain is told where to start.
func TestGoBackAlongAChainOfMoves(t *testing.T) {
	for name, from := range map[string]func(*chain) int64{"from the middle": func(c *chain) int64 { return c.b }, "from the end": func(c *chain) int64 { return c.c }} {
		t.Run(name, func(t *testing.T) {
			c := newChain(t)
			project := c.ref(t, c.c) // the name the app is known by
			for _, service := range []int64{c.b, c.c} {
				if p := c.plan(t, service); p.Move != c.second || len(p.Domains) != 1 || c.holder(t) != c.c {
					t.Fatalf("%s: move %d, want %d: %+v", c.ref(t, service), p.Move, c.second, p)
				}
			}
			if p := c.plan(t, c.a); p.Ready || !slices.ContainsFunc(p.Blocks, func(b string) bool { return strings.Contains(b, "go back there first") }) {
				t.Fatalf("%+v", p)
			}
			if err := c.goBack(t, c.a); err == nil || !strings.Contains(err.Error(), "go back there first") {
				t.Fatal(err)
			}
			if err := c.goBack(t, from(c)); err != nil {
				t.Fatal(err)
			}
			if c.holder(t) != c.b || c.ref(t, c.b) != project {
				t.Fatal("after one step:", c.holder(t), c.ref(t, c.b), project)
			}
			// Now the first move is the one of the middle app.
			if p := c.plan(t, c.b); p.Move != c.first || !p.Ready {
				t.Fatalf("%+v", p)
			}
			if err := c.goBack(t, c.a); err != nil {
				t.Fatal(err)
			}
			if c.holder(t) != c.a || c.ref(t, c.a) != project {
				t.Fatal("after both:", c.holder(t), c.ref(t, c.a), project)
			}
		})
	}
}

// The first move of a chain waits for no name: the domain is where the second one took it,
// and nobody may be told to point it back, also while the first still has it unpointed.
func TestMovedOnNameIsNotListedAsWaiting(t *testing.T) {
	c := newChain(t)
	mustExec(t, c.st, `UPDATE app_moves SET finished_at = ?, choices_json = json_set(choices_json, '$.unpointed', json('["shop.example.com"]'))`,
		jobs.FormatTime(time.Now().Add(-72*time.Hour)))
	out, err := c.invoke(adminActor(), "moves.list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range out.(AppMovesOut).Moves {
		if want := m.ID == c.second; (len(m.Waiting) == 1) != want {
			t.Error(m.ID, m.Waiting)
		}
	}
}
