package release

import "strings"

// OwnRepositories are ServerDock's own published image repositories, normalised as
// internal/policy does (host and path, lower case). ServerDock updates itself only
// through the signed self-update (ADR 0017, ADR 0018), so an auto-update policy on one
// of these is refused (plan 0021 D2, ADR 0024).
var OwnRepositories = []string{
	"ghcr.io/docker-hunterpedia/serverdock",
	"docker.io/docker-hunterpedia/serverdock",
}

// IsOwnRepository reports whether the normalised repository is one of ServerDock's own.
func IsOwnRepository(repo string) bool {
	repo = strings.ToLower(repo)
	for _, r := range OwnRepositories {
		if repo == r {
			return true
		}
	}
	return false
}
