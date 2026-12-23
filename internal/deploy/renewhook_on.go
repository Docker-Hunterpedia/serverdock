//go:build testhooks

package deploy

import (
	"os"
	"time"
)

// renewStable is RenewStable, or in a test build the value of SERVERDOCK_TESTHOOK_RENEW_STABLE
// (1 s to 10 min), so that a test need not wait ten minutes (plan 0046 E1).
func renewStable() time.Duration {
	d, err := time.ParseDuration(os.Getenv("SERVERDOCK_TESTHOOK_RENEW_STABLE"))
	if err != nil || d < time.Second || d > 10*time.Minute {
		return RenewStable
	}
	return d
}

// renewPause is a one-shot armed pause inside the exchange. It is not a pausePoint: those are the
// stage boundaries of a deploy, and each needs a row in the kill matrix.
func renewPause(point string) {
	if os.Getenv("SERVERDOCK_TESTHOOK_ARMED") == "1" {
		armedPause(point)
	}
}
