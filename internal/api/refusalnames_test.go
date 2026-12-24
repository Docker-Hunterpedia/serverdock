package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// Plan 0041: names_covered answers its list in a field, so the SPA does not read it out of the words.
func TestARefusalAnswersItsNames(t *testing.T) {
	w := httptest.NewRecorder()
	(&Server{}).actionError(w, "r", &actions.UserError{Kind: actions.ErrConflict, Code: "names_covered", Msg: "covered", Names: []string{"a.example.com"}})
	if w.Code != 409 || !strings.Contains(w.Body.String(), `"names":["a.example.com"]`) {
		t.Fatal(w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	(&Server{}).actionError(w, "r", actions.Conflict("no"))
	if strings.Contains(w.Body.String(), "names") {
		t.Fatal(w.Body.String())
	}
}
