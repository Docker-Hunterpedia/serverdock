package main

import "github.com/Docker-Hunterpedia/serverdock/internal/databases"

// wirePooler is track E's (plan 0042): it sets Hooks.DeleteFirst and Hooks.Cloned, and
// registers the pooler actions.
func wirePooler(t *tracks, d trackDeps) {
	var ops databases.PoolerOps
	if d.Ops != nil { // never a typed nil in the interface
		ops = d.Ops
	}
	p := databases.RegisterPooler(d.Reg, databases.PoolerDeps{DB: d.DB, Box: d.Box, Registry: d.Reg, Ops: ops, Log: d.Log})
	t.Hooks.DeleteFirst, t.Hooks.Cloned = p.DeleteFirst, p.Cloned
}
