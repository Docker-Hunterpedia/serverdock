package deploy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
)

// A person confirms what a plan said, not only which ticks it had: moves.plan and
// moves.back_plan answer a short hash of it, and the action that acts on it asks for the same
// hash of what it finds now. Sizes and times are not in it.

// codePlanChanged is the refusal of a plan that is not the one that was read.
const codePlanChanged = "plan_changed"

func errPlanChanged() error {
	return actions.ConflictCode(codePlanChanged, "The plan has changed: read it again")
}

// shortHash is the hash of a plan's parts. They are strings, numbers and flags.
func shortHash(parts ...any) string {
	raw, err := json.Marshal(parts)
	if err != nil {
		return "" // no plan matches: fail closed
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:8])
}

// movePlanHash is MovePlanOut.Plan: the target, what is made there, the image, both machines,
// what is copied and left, the names, what is said about the outage, and what else was said.
func movePlanHash(out MovePlanOut, s moveSubject, keepName bool) string {
	return shortHash(s.app, out.Service, s.to, s.newName, keepName, out.CanKeepName, s.ref, out.Image,
		s.fromPin.instance, s.fromPin.serial, s.toPin.instance, s.toPin.serial, out.Blocks, out.Ticks,
		s.snap.ConfigFileID, s.shared.project, s.shared.environment, s.destShared.project, s.destShared.environment, out.Domains, out.Covered, out.Volumes, out.Outage, out.Stays, out.Variables, out.Secrets, out.Files)
}

// copyPlanHash is MovePlanOut.Plan of a copy: that of a move, the project the copy goes into,
// and by name what goes along and what stays, which `names` changes.
func copyPlanHash(out MovePlanOut, s moveSubject) string {
	return shortHash(movePlanHash(out, s, false), s.newProject, s.secrets, out.Goes, out.Stays)
}
