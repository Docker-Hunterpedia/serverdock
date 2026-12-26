package dockerview

import (
	"context"
	"slices"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent/dockerapi"
	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
)

// What an adoption still needs, the old containers and the volumes copied from, is neither
// offered nor removed until it is given back or closed (plan 0044, D5).
func TestPruneKeepsWhatAnAdoptionNeeds(t *testing.T) {
	p := newPruneRig(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := p.st.W.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	hold := func(state, container, volume string) {
		exec(`INSERT INTO adoptions(project_name, source_name, digest, choices_json, state, created_at) VALUES ('p', 's', 'd', '{}', ?, 'x')`, state)
		exec(`INSERT INTO adoption_containers(adoption_id, container_id, container_name, created, started_at, position, image_id, image_digest, was_running, restart_name)
			VALUES ((SELECT max(id) FROM adoptions), ?, 'old', 'x', 'x', 0, 'i', 'd', 1, 'always')`, container)
		exec(`INSERT INTO adoption_mounts(adoption_id, container_id, target, kind, source) VALUES ((SELECT max(id) FROM adoptions), ?, '/d', 'volume', ?)`, container, volume)
	}
	statuses := func(kind string, n int) []string {
		t.Helper()
		in := PruneIn{Kind: kind, Items: items(kind, n)}
		res, err := p.run(p.admin(true), in, pruneTarget(in))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, o := range res.Out.(PruneOut).Outcomes {
			got = append(got, o.Status)
		}
		return got
	}
	for _, state := range []string{"queued", "adopted", "returning", "attention"} {
		exec(`DELETE FROM adoptions`)
		hold(state, hid(1), "vol1")
		for _, kind := range []string{"containers", "volumes"} {
			if got := statuses(kind, 2); !slices.Equal(got, []string{StatusKept, StatusRemoved}) {
				t.Errorf("%s, %s: %v", state, kind, got)
			}
		}
	}
	for _, state := range []string{"returned", "closed"} {
		exec(`DELETE FROM adoptions`)
		hold(state, hid(1), "vol1")
		if got := statuses("containers", 1); !slices.Equal(got, []string{StatusRemoved}) {
			t.Errorf("%s: %v", state, got)
		}
	}
	// An adoption that starts while a removal runs keeps what has not been removed yet.
	exec(`DELETE FROM adoptions`)
	p.fo.removeFn = func(a agentops.RemoveForeignArgs) (agentops.RemoveForeignResult, error) {
		if a.Ref == hid(1) {
			hold("stopping", hid(2), "vol2")
		}
		return agentops.RemoveForeignResult{Outcome: agentops.OutcomeRemoved}, nil
	}
	if got := statuses("containers", 2); !slices.Equal(got, []string{StatusRemoved, StatusKept}) {
		t.Errorf("mid run: %v", got)
	}

	// And the lists do not offer it.
	facts, err := loadFacts(context.Background(), p.st, install, func(context.Context) (map[string]string, error) { return nil, nil }, "")
	if err != nil {
		t.Fatal(err)
	}
	s := newSnapshot(agentops.InventoryResult{}, facts)
	old := dockerapi.InvContainer{ID: hid(2), State: "exited"}
	vol := dockerapi.InvVolume{Name: "vol2", Driver: "local", CreatedAt: created}
	if s.containerEligible(old) || s.volumeStructural(vol) || s.notOffered(vol) == "" {
		t.Error("offered")
	}
	old.ID, vol.Name = hid(3), "vol3"
	if !s.containerEligible(old) || !s.volumeStructural(vol) {
		t.Error("nothing else is kept")
	}
}
