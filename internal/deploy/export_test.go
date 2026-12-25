package deploy

import (
	"context"
	"runtime"
	"testing"

	"github.com/Docker-Hunterpedia/serverdock/internal/build"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// PlaceForTest is where a build of an app on target ("": this server) runs, asked of builder
// servers that all answer.
func PlaceForTest(t *testing.T, st *store.Store, target string, p *build.Preview) (string, error) {
	srv := LocalServer()
	if target != "" {
		srv = RemoteServer(target)
	}
	e := &BuildEngine{DB: st, Servers: newSendTarget(t, t.TempDir())}
	got, err := e.place(context.Background(), srv, runtime.GOARCH, false, p)
	return got.String(), err
}
