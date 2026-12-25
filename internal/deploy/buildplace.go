package deploy

import (
	"context"
	"errors"

	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
)

// BuildRecorded builds the recorded commit of the service app again, for the server of the
// service newApp and under its name (plan 0045, used by plan 0046). next is what the
// transaction that ends a good build queues; it goes into the build job's payload
// (jobs.NewBuild.Next), so that a restart does not lose it. Track 45-C fills this in.
func (e *BuildEngine) BuildRecorded(ctx context.Context, app int64, commit string, newApp int64, next jobs.BuildNext) error {
	return errors.New("building for another server is not built yet")
}
