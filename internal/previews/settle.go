// Package previews is the preview of a pull request (docs/plans/0045).
package previews

import (
	"context"
	"log/slog"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// Previews moves previews. cmd/serverdock makes the one.
type Previews struct {
	DB   *store.Store
	Jobs *jobs.Scheduler // the Enqueue…Tx methods of the preview path
	// CreateEnvironment copies the base project in settle's transaction.
	CreateEnvironment deploy.CreateEnvironment
	Log               *slog.Logger
}

// Settle brings the preview with this id in step with its row. It does nothing until track
// 45-B fills it in.
func (p *Previews) Settle(context.Context, int64) error { return nil }
