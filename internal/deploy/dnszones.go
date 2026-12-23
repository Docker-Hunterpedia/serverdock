package deploy

import (
	"log/slog"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/secretbox"
	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// DNS is the DNS provider side of the domain actions (plan 0041, track 41-A and 41-B): the
// zones, their sealed tokens and the records. A nil DNS does nothing, as before the plan.
type DNS struct {
	DB  *store.Store
	Box *secretbox.Box
	Log *slog.Logger
	Now func() time.Time
}
