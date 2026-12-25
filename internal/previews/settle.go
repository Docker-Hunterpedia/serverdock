// Package previews is the preview of a pull request (docs/plans/0045).
package previews

import "context"

// Settle brings the preview with this id in step with its row. It does nothing until track
// 45-B fills it in.
func Settle(context.Context, int64) error { return nil }
