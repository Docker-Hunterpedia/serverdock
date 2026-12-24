// Package templates installs and updates apps from the catalog that comes with ServerDock
// (plan 0044, E). What is here so far is what the server wires up.
package templates

import "github.com/Docker-Hunterpedia/serverdock/internal/actions"

// Ref names one version of a template, as compose_stacks records it.
type Ref struct{ Name, Version string }

// Deps is what the template actions need.
type Deps struct{}

// Register adds the template actions: none yet.
func Register(*actions.Registry, Deps) {}
