package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Plan 0021 D16: the auto-update policies in `serverdock status`, read-only, at most 20.
func TestStatusAutoUpdateSection(t *testing.T) {
	dir, s := openLive(t)
	run := func(asJSON bool) string {
		var out, errb bytes.Buffer
		printStatus(shieldStatusEnv(dir), asJSON, &out, &errb)
		return out.String()
	}
	if got := run(false); strings.Contains(got, "Auto-update") {
		t.Fatalf("no policies, but a section:\n%s", got)
	}
	exec := func(q string, a ...any) {
		t.Helper()
		if _, err := s.W.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects(id, name, created_at) VALUES (1, 'shop', 'x')`)
	for i := 1; i <= 25; i++ {
		exec(fmt.Sprintf(`INSERT INTO services(id, project_id, name, image_ref, health_kind, health_timeout_s, health_passes, strategy, drain_s, stop_grace_s, created_at, updated_at)
			VALUES (%d, 1, 'svc%02d', 'acme/api:1.2.3', 'running', 60, 3, 'blue_green', 10, 10, 'x', 'x')`, i, i))
		exec(fmt.Sprintf(`INSERT INTO auto_update_policies(service_id, enabled, level, approved_repo, set_by_kind, set_by_id, set_at, candidate_ref, candidate_digest, last_outcome, last_at)
			VALUES (%d, 1, 'patch', 'docker.io/acme/api', 'user', '1', 1, 'acme/api:1.2.4', 'sha256:aa', 'succeeded', 1000)`, i))
	}
	exec(`UPDATE auto_update_policies SET paused_at = 5 WHERE service_id = 2`)
	text := run(false)
	for _, want := range []string{"Auto-update: 25 service(s) with a policy", "shop/svc01: on (patch), next acme/api:1.2.4, last succeeded", "shop/svc02: paused (patch)", "and 5 more"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "shop/svc21") {
		t.Errorf("listed more than 20:\n%s", text)
	}
	var rep struct {
		AutoUpdate     []map[string]any `json:"auto_update"`
		AutoUpdateMore int              `json:"auto_update_more"`
	}
	if err := json.Unmarshal([]byte(run(true)), &rep); err != nil || len(rep.AutoUpdate) != 20 || rep.AutoUpdateMore != 5 {
		t.Fatalf("json: %v %d %d", err, len(rep.AutoUpdate), rep.AutoUpdateMore)
	}
}
