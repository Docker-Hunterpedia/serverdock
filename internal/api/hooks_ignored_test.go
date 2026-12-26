package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/sources/webhook"
)

type ignoringHooks struct{ fakeHooks }

func (*ignoringHooks) Generic(context.Context, string, http.Header, []byte) ([]webhook.Call, error) {
	return nil, webhook.IgnoredBranch
}

// A verified delivery that starts nothing is a 202 that says why, and runs nothing. It is
// no failed attempt, however often it comes.
func TestHookIgnoredDeliverySaysWhy(t *testing.T) {
	ra := &recordingActions{}
	srv := New(Config{Hooks: &ignoringHooks{}, Actions: ra})
	for range 40 {
		r := httptest.NewRequest("POST", "/api/v1/hooks/abc", strings.NewReader(`{}`))
		r.Host = "127.0.0.1:8443"
		r.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, r)
		if rec.Code != 202 || !strings.Contains(rec.Body.String(), `"accepted":0,"ignored":"another branch"`) {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if len(ra.names) != 0 {
		t.Fatal(ra.names)
	}
}
