// Package adopt moves an app that already runs on this server under ServerDock, and gives it
// back (plan 0044, D). The rules that hold its services while it does, and the one way back,
// are in package jobs (Held, ReturnTx). What is here so far is what the server wires up.
package adopt

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// Deps is what the adoption actions need.
type Deps struct{}

// Register adds the adoption actions: none yet.
func Register(*actions.Registry, Deps) {}

// ErrNotBuilt is why an adoption job fails: nothing can queue one yet, and one that is in the
// database (a restored one) must not look done. A return that fails leaves the adoption in
// attention, its services held.
var ErrNotBuilt = errors.New("adoption is not available in this version of ServerDock")

// Run runs the jobs adopt and adopt_return.
func Run(context.Context, jobs.Job) error { return ErrNotBuilt }
