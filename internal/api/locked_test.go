package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Plan 0074, D6: only the REST error writer adds who locked a service and why.
func TestTheRESTErrorOfALockSaysWhoAndWhy(t *testing.T) {
	for rollback, want := range map[bool]string{
		false: "shop/web is locked by Anna since 23 December: 'No deploys before the fair'.",
		true:  jobs.LockedRollbackMessage + " shop/web is locked by Anna since 23 December: 'No deploys before the fair'.",
	} {
		rec := httptest.NewRecorder()
		e := &jobs.LockedError{Service: "shop/web", By: "Anna", At: "2026-12-23T10:00:00Z", Reason: "No deploys before the fair", Rollback: rollback}
		(&Server{}).actionError(rec, "r", e)
		var out struct {
			Error struct {
				Code, Message string
			}
			Service, Public string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if rec.Code != 409 || out.Error.Code != jobs.LockedCode || out.Error.Message != want || out.Service != "shop/web" || out.Public != e.Error() || strings.Contains(out.Public, "fair") {
			t.Errorf("%d %s", rec.Code, rec.Body)
		}
	}
}

// The answer to a CI hook says only that the service is locked, and the app notes the push.
func TestACIPushToALockedServiceIsRefused(t *testing.T) {
	const marker = "MARKER-7c1d"
	g := newCIRig(t)
	g.exec(`UPDATE services SET locked_at = 'x', lock_reason = '` + marker + `', locked_by = '1'`)
	commit := strings.Repeat("c", 40)
	status, answer := g.postBody("push-locked-1", `{"image":"`+ciRepo+"@"+digestA+`","commit":"`+commit+`"}`)
	if status != 202 || !strings.Contains(answer, jobs.LockedMessage) || strings.Contains(answer, marker) || strings.Contains(answer, "admin") {
		t.Fatalf("%d %s", status, answer)
	}
	if n := g.count(`SELECT count(*) FROM deploys`); n != 0 {
		t.Fatalf("%d deploys", n)
	}
	if n := g.count(`SELECT count(*) FROM services WHERE refused_push_locked = 1 AND refused_push_commit = '` + commit + `'`); n != 1 {
		t.Fatal("the refused push is not noted on the app")
	}
	for _, a := range g.noticed() {
		if strings.Contains(a.Detail+a.Title, marker) {
			t.Errorf("notice: %+v", a)
		}
	}
	if n := g.count(`SELECT count(*) FROM audit_log WHERE coalesce(args_json, '') || coalesce(target, '') LIKE '%` + marker + `%'`); n != 0 {
		t.Error("the reason is in the log of a hook call")
	}
}
