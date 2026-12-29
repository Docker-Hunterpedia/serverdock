package agentupgrade

import "github.com/Docker-Hunterpedia/serverdock/internal/release"

// The rule for the root-owned key set of an installed agent is release's, which the root
// helper of a connected server uses too.

// RetiredName is the retired list's file name inside the key directory.
const RetiredName = release.RetiredName

// ValidKeyID reports whether s has the shape of a key id.
func ValidKeyID(s string) bool { return release.ValidKeyID(s) }

// ReadRetired reads a retired-keys list.
func ReadRetired(path string) (map[string]bool, error) { return release.ReadRetired(path) }

// RootTrusts requires keyID to have its file in the root key set dir and not be retired.
func RootTrusts(dir, keyID string) error { return release.RootTrusts(dir, keyID) }
