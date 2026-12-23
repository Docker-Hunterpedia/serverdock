//go:build !testhooks

package deploy

import "time"

// renewStable is how long a session must have been attached before it is asked to renew.
func renewStable() time.Duration { return RenewStable }

// renewPause is a test build's pause inside the renewal exchange; here it does nothing.
func renewPause(string) {}
