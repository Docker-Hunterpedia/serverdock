package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Plan 0040 step 40-S: the hooks do nothing and cost no allocation.
func TestAppPolicyStubsDoNothing(t *testing.T) {
	p := &appPolicy{}
	r := httptest.NewRequest("GET", "/", nil)
	w := httptest.NewRecorder()
	if n := testing.AllocsPerRun(100, func() {
		if w2, done := p.before(w, r, Visit{}); w2 != nil || done {
			t.Fatal("the skeleton answered")
		}
	}); n != 0 {
		t.Errorf("%v allocations a request", n)
	}
	h := http.Header{}
	p.setHeaders(h, r)
	if len(h) != 0 || w.Body.Len() != 0 {
		t.Errorf("%v %q", h, w.Body.String())
	}
}
