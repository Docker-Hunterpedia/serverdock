// Package edgepolicy is the protection of one app as plain data (plan 0040, section A): the
// hub builds it, the agent checks it again and enforces it. Policy 0 holds the rules for all
// apps. Until step 40-A adds the fields there is nothing to enforce.
package edgepolicy

import "errors"

// MaxBytes bounds one policy as JSON; MaxService is the largest service a policy may name.
const (
	MaxBytes   = 48 << 10
	MaxService = 1 << 53
)

// Policy is the protection of one app, or of all apps.
type Policy struct {
	Version int64 `json:"version"`
}

// Validate checks a policy at both ends. It refuses every policy until step 40-A.
func (p *Policy) Validate() error { return errors.New("edgepolicy: app protection is not built yet") }

// Restricts reports whether the policy limits who may visit ("Only these", "Only through
// Cloudflare"), so that an app without it has to stay closed. No policy restricts nothing;
// until step 40-A every other one counts as restricting.
func (p *Policy) Restricts() bool { return p != nil }
