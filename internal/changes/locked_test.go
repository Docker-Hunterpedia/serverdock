package changes_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/changes"
)

// Plan 0074: an approved change request runs as the person who approves, so the lock refuses
// it. Nothing an AI client is told says why: only services_get holds the reason, as data.
func TestAnAIClientSeesTheReasonOfALockAsDataOnly(t *testing.T) {
	const marker = "MARKER-7c1d"
	r := newRig(t)
	r.exec(`UPDATE users SET username = 'anna-marker' WHERE id = 1`)
	if _, err := call[any](r, r.admin, "services.lock_deploys", m{"service": "shop/web", "reason": marker}); err != nil {
		t.Fatal(err)
	}
	text := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	got := text(r.post("asker", "tools/call", m{"name": "services_get", "arguments": m{"service": "shop/web"}}))
	if !strings.Contains(got, `"reason":"`+marker+`"`) || strings.Contains(got, "anna-marker") || !strings.Contains(got, "untrusted") {
		t.Errorf("services_get: %s", got)
	}
	// Asking is not refused (the approval is), and no answer to the client holds the reason.
	var answers []string
	for _, c := range []m{
		{"name": "propose_change", "arguments": m{"action": "services.deploy", "input": m{"service": "shop/web"}, "reason": "why"}},
		{"name": "propose_change", "arguments": m{"action": "services.lock_deploys", "input": m{"service": "shop/web", "reason": "x"}, "reason": "why"}},
		{"name": "propose_change", "arguments": m{"action": "services.unlock_deploys", "input": m{"service": "shop/web"}, "reason": "why"}},
		{"name": "services_lock_deploys", "arguments": m{"service": "shop/web", "reason": "x"}},
		{"name": "services_unlock_deploys", "arguments": m{"service": "shop/web"}},
		{"name": "services_deploy", "arguments": m{"service": "shop/web"}},
	} {
		answers = append(answers, text(r.post("asker", "tools/call", c)))
	}
	var id int64
	if err := r.st.R.QueryRow(`SELECT id FROM change_requests WHERE action = 'services.deploy'`).Scan(&id); err != nil {
		t.Fatal(err, answers[0])
	}
	d, err := r.approve(r.admin, id, "")
	if err != nil {
		answers = append(answers, err.Error())
	} else if d.State != changes.Failed {
		t.Errorf("%+v", d)
	}
	if q := r.shown(id); !strings.Contains(q.Result+q.Blocked, "locked") {
		t.Errorf("%+v", q)
	}
	answers = append(answers, text(r.post("asker", "tools/call", m{"name": "describe_change", "arguments": m{"request": id}})))
	for _, a := range answers {
		if strings.Contains(a, marker) || strings.Contains(a, "anna-marker") {
			t.Errorf("the reason or the name: %s", a)
		}
	}
	if n := r.count(`SELECT COUNT(*) FROM deploys`); n != 1 {
		t.Errorf("%d deploys", n)
	}
	if n := r.count(`SELECT COUNT(*) FROM change_requests WHERE action LIKE 'services.%lock%'`); n != 0 {
		t.Error("a lock can be asked for")
	}
}
