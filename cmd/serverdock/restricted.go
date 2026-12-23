package main

import "io"

// confirmRestricted asks before the database goes back to one that may not know which apps
// are restricted (plan 0040, "Upgrade and rollback"): `state restore` and `upgrade
// --downgrade-to` call it, and --yes does not answer it. ask puts a question to the person
// and reports whether there was an answer. False: change nothing. Track 40-G fills it in;
// until then no app can be restricted.
func confirmRestricted(_ /*data*/ string, _ /*ask*/ func(question string) (string, bool), _ io.Writer) bool {
	return true
}
