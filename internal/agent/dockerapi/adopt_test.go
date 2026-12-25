package dockerapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// With more containers than can be judged, sharing cannot be checked, so the list fails
// rather than being cut.
func TestAdoptPeersRefusesTooManyContainers(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, "["+strings.Repeat(`{"Id":"x"},`, AdoptMaxContainers)+`{"Id":"y"}]`)
	})
	if _, err := startHKDocker(t, mux).AdoptPeers(context.Background()); !errors.Is(err, ErrTooMany) {
		t.Fatal(err)
	}
}
