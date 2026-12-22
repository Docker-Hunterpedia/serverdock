//go:build !testhooks

package agentops

import "log/slog"

// extraACMEDirectory is the one ACME directory, besides the two of Let's Encrypt, that a remote
// agent accepts. In every build except one made with -tags testhooks it is "": the hook is not
// compiled and its environment variable is never read (plan 0036 D2).
func extraACMEDirectory(*slog.Logger) string { return "" }
