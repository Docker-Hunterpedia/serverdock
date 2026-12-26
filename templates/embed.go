// Package catalogfiles holds the templates that come with ServerDock (plan 0044, E). The
// files of this folder are under the MIT licence; see LICENSE.
package catalogfiles

import "embed"

// FS has images.lock and the templates that are ready. A folder that is not listed here is
// not in the binary.
//
//go:embed images.lock community.zip
//go:embed actual/compose.yaml actual/template.toml
//go:embed gitea/compose.yaml gitea/template.toml
//go:embed listmonk/compose.yaml listmonk/template.toml
//go:embed ntfy/compose.yaml ntfy/template.toml
//go:embed umami/compose.yaml umami/template.toml
//go:embed uptime-kuma/compose.yaml uptime-kuma/template.toml
//go:embed vaultwarden/compose.yaml vaultwarden/template.toml
//go:embed wordpress/compose.yaml wordpress/template.toml
var FS embed.FS
