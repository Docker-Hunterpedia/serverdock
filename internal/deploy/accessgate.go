package deploy

import (
	"context"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// accessGate refuses, while the database of the service is open from outside, a change
// that runs something with its password, unless a person with a fresh code asks (plan
// 0043, "While access is open"). Track 43-D builds it; until then nothing can open one.
func accessGate(_ context.Context, _ queryer, _ actions.Call, _ int64, _ time.Time) error { return nil }
