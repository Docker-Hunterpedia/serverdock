package hostfw

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/hostchange"
)

// lockWait is how long an operation waits for the firewall lock: a unit or a Keep holds it
// for a moment only.
const lockWait = 30 * time.Second

func (h *Host) lock(ctx context.Context) (func(), error) {
	return hostchange.Lock(ctx, h.Sys.P(LockPath), lockWait)
}

// LockRead lets one root read run at a time: a second gets an error at once.
func (h *Host) LockRead(ctx context.Context) (func(), error) {
	return hostchange.Lock(ctx, h.Sys.P("/run/serverdock-firewall-read.lock"), 0)
}
