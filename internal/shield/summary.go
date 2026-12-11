package shield

import "time"

// Summary is ShieldDock's stored state as `serverdock status` shows it: read from the
// meta rows a read-only look at the database returns, without a server, a lock or a
// write.
type Summary struct {
	// Allowlist is "off", "active", "trial" or "unreadable".
	Allowlist string
	// Entries counts the active list; Pending the list on trial.
	Entries, Pending int
	Deadline         time.Time
	HooksStrict      bool
	Episodes         []Episode
}

// Summarize builds a Summary from the raw meta values. accessRaw is meta panel_access
// (haveAccess false: no row, so the allowlist is off), accessErr says the row could not
// be read, hooks is meta panel_access_hooks_strict and episodes is meta shield_episodes
// ("" when absent). A value that does not decode is "unreadable" for the allowlist and
// no episodes, as the server treats it. A pending list whose deadline passed at now is
// shown as the active list: it is what the next request reverts to.
func Summarize(accessRaw string, haveAccess, accessErr bool, hooks, episodes string, now time.Time) Summary {
	sum := Summary{Allowlist: "off", HooksStrict: hooks == "1"}
	switch {
	case accessErr:
		sum.Allowlist = "unreadable"
	case haveAccess:
		var st AccessState
		if _, err := decodeState(accessRaw, &st); err != nil {
			sum.Allowlist = "unreadable"
			break
		}
		sum.Entries = len(st.Active)
		switch {
		case len(st.Pending) > 0 && now.Before(st.Deadline):
			sum.Allowlist, sum.Pending, sum.Deadline = "trial", len(st.Pending), st.Deadline
		case len(st.Active) > 0:
			sum.Allowlist = "active"
		}
	}
	if episodes != "" {
		if list, ok := ParseEpisodes(episodes); ok {
			sum.Episodes = list
		}
	}
	return sum
}

// Urgency says whether an open episode needs action and whether it is handled (it
// healed itself and goes into the daily digest).
func (e Episode) Urgency() (needsAction, handled bool) {
	handled = e.Source == SourceAllowlistReverted
	return !e.Quiet && !handled, handled
}
