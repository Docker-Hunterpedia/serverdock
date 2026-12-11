package autoupdate

import "slices"

// The one weakening check of auto-update (plan 0021 D12, in the spirit of ADR 0022).
// Classify compares the stored policy with a proposed one. The audit row and the alert
// read this one result. It is pure: its caller reads the stored policy inside the same
// write transaction as the change, so a verdict is never about a state that has since
// changed. An unknown difference widens.

// Reason codes of a verdict (fixed words, safe to store and show).
const (
	ReasonOn            = "auto_update.on"
	ReasonOff           = "auto_update.off"
	ReasonLevelWider    = "level.minor"
	ReasonLevelNarrower = "level.patch"
	ReasonWindowAdded   = "window.added"
	ReasonWindowRemoved = "window.removed"
	ReasonWindowLonger  = "window.longer"
	ReasonWindowShorter = "window.shorter"
	ReasonWindowMoved   = "window.moved"
	ReasonNotifyLoud    = "notify.loud"
	ReasonNotifyQuiet   = "notify.quiet"
	ReasonRepoChanged   = "approved_repo.changed"
	ReasonResume        = "resume"
	ReasonUnknown       = "unknown"
)

// State is the part of a policy Classify judges. A nil *State is "off" (no policy, or
// enabled = 0).
type State struct {
	Level        Level
	Window       *Window
	Loud         bool // notify = loud
	ApprovedRepo string
}

// Verdict is the result.
type Verdict struct {
	Widens  bool // more can happen unattended than before
	Narrows bool // less can
	Reasons []string
}

// Classify judges the change from stored to proposed. resume marks the acknowledgement
// of a pause (stored and proposed are then the same policy): it widens, because a human
// accepts unattended updates again.
func Classify(stored, proposed *State, resume bool) Verdict {
	var v Verdict
	add := func(widen bool, reason string) {
		if widen {
			v.Widens = true
		} else {
			v.Narrows = true
		}
		v.Reasons = append(v.Reasons, reason)
	}
	switch {
	case stored == nil && proposed == nil:
		if resume {
			add(true, ReasonResume)
		}
		return v
	case stored == nil:
		add(true, ReasonOn)
		return v
	case proposed == nil:
		add(false, ReasonOff)
		return v
	}
	if resume {
		add(true, ReasonResume)
	}
	switch {
	case stored.Level == proposed.Level:
	case stored.Level == LevelPatch && proposed.Level == LevelMinor:
		add(true, ReasonLevelWider)
	case stored.Level == LevelMinor && proposed.Level == LevelPatch:
		add(false, ReasonLevelNarrower)
	default:
		add(true, ReasonUnknown)
	}
	switch sw, pw := stored.Window, proposed.Window; {
	case sw == nil && pw == nil:
	case sw == nil:
		add(false, ReasonWindowAdded)
	case pw == nil:
		add(true, ReasonWindowRemoved)
	case *sw == *pw:
	case pw.Length() > sw.Length():
		add(true, ReasonWindowLonger)
	case pw.Length() < sw.Length():
		add(false, ReasonWindowShorter)
	default:
		// The same length at another time: not known to be narrower.
		add(true, ReasonWindowMoved)
	}
	switch {
	case stored.Loud == proposed.Loud:
	case proposed.Loud:
		add(false, ReasonNotifyLoud)
	default:
		add(true, ReasonNotifyQuiet)
	}
	if stored.ApprovedRepo != proposed.ApprovedRepo {
		add(true, ReasonRepoChanged)
	}
	return v
}

// Has reports whether the verdict names reason.
func (v Verdict) Has(reason string) bool { return slices.Contains(v.Reasons, reason) }
