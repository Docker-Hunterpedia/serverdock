// Package catalogfiles holds the templates that come with ServerDock (plan 0044, E). The
// files of this folder are under the MIT licence; see LICENSE.
package catalogfiles

import "embed"

// FS has images.lock and the templates that are ready. A folder that is not listed here is
// not in the binary:
//
//   - gitea, ntfy: the digests of their images are not in images.lock yet (CI prints them);
//   - umami: it starts with the password admin/umami, and its pages sign in with the
//     Authorization header, which the site login in front of an unclaimed app needs too.
//
//go:embed images.lock
//go:embed actual/compose.yaml actual/template.toml
//go:embed listmonk/compose.yaml listmonk/template.toml
//go:embed uptime-kuma/compose.yaml uptime-kuma/template.toml
//go:embed vaultwarden/compose.yaml vaultwarden/template.toml
//go:embed wordpress/compose.yaml wordpress/template.toml
var FS embed.FS
