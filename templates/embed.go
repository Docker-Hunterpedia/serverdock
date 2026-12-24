// Package catalogfiles holds the templates that come with ServerDock (plan 0044, E). The
// files of this folder are under the MIT licence; see LICENSE.
package catalogfiles

import "embed"

// FS has images.lock and, for each template, <name>/compose.yaml and <name>/template.toml.
//
//go:embed images.lock */compose.yaml */template.toml
var FS embed.FS
