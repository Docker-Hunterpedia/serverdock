package domains

import "time"

// Certificate states of a domain (plan 0006 D10). The word is shown with its symbol;
// Code is the row of the copy table that explains it.
const (
	StateSecure      = "secure"       // ● Secure
	StateSettingUp   = "setting_up"   // … Setting up HTTPS
	StateTest        = "test"         // ◇ Test certificate
	StateNotPublic   = "not_public"   // ◇ Not publicly trusted
	StatePaused      = "paused"       // ⏸ Paused
	StateNeedsAction = "needs_action" // Needs action (the warning icon in the web panel)
	StateExpired     = "expired"      // ✕ Expired
	StateUnknown     = "unknown"      // ◌ Unknown
)

// Codes that are not CA errors.
const (
	CodeNone          = ""
	CodeTestCert      = "test_cert"
	CodeNotPublic     = "not_public"
	CodeNoRoots       = "no_roots"
	CodePaused        = "acme_paused"
	CodePausedUntried = "acme_paused_untried" // paused by the restart budget before any failure was recorded (M4a Y4)
	CodeNoResult      = "acme_no_result"
	CodeConfigFailed  = "proxy_config_failed"
	CodeBYOWaiting    = "byo_waiting"
	CodeBYOExpiring   = "byo_expiring"
	CodeBYOExpired    = "byo_expired"
	CodeKeyLost       = "cert_key_lost"
	CodePutRefused    = "cert_put_refused"
	CodeStatusMissing = "status_unavailable"
	// CodeWaitsForPorts is a domain of a server that runs beside another panel (plan 0056):
	// ports 80 and 443 are that panel's, so nothing is asked for and nothing is failing.
	CodeWaitsForPorts = "waits_for_ports"
)

// SettingUpLimit is how long "Setting up" waits for an event before it becomes
// "No result yet" (D10), counted from acme_started_at.
const SettingUpLimit = 15 * time.Minute

// Facts are everything the read rules look at. Nothing here is a timer: the state is
// computed when it is read (D10, no timer).
type Facts struct {
	Now time.Time

	Upload bool // cert_source = 'upload'
	Test   bool

	// From the row.
	StartedAt       time.Time
	ErrCode         string
	ErrAt           time.Time
	RetryAfter      time.Time
	ObtainedAt      time.Time
	Paused          bool // acme_paused in the database
	LEPaused        bool
	Untried         bool // no failure time is recorded for the name (cert_fail_times is empty); false is the safe default
	PausedUntil     time.Time
	KeyLost         bool
	PutRefused      bool
	HasUploadedCert bool
	UploadNotAfter  time.Time

	// What the applier last loaded successfully (never read from the column, D10).
	AppliedPaused bool
	InApplied     bool
	ConfigFailed  bool

	// From the agent's cert_status. AgentKnown is false when the agent could not be asked.
	AgentKnown bool
	Present    bool
	Trusted    bool
	NotBefore  time.Time
	NotAfter   time.Time
	NoRoots    bool

	// Tunnel: the name has no certificate here (plan 0041), and nothing else is known yet.
	Tunnel bool
	// Guest: this server does not hold ports 80 and 443 (plan 0056).
	Guest bool
}

// State is the result of Derive.
type State struct {
	Kind string
	Code string
	// Expiry notes for an upload: days left when 30 or fewer.
	DaysLeft int
}

// Derive applies the D10 read rules.
func Derive(f Facts) State {
	if f.Tunnel {
		return State{Kind: StateUnknown}
	}
	if f.Guest {
		return State{Kind: StateSettingUp, Code: CodeWaitsForPorts}
	}
	if f.Upload {
		return deriveUpload(f)
	}
	if f.ConfigFailed && !f.InApplied {
		return State{Kind: StateNeedsAction, Code: CodeConfigFailed}
	}
	if !f.AgentKnown {
		return State{Kind: StateUnknown, Code: CodeStatusMissing}
	}
	// An error older than the certificate being served is hidden (D10).
	errCode := f.ErrCode
	if errCode != "" && f.Present && !f.NotBefore.IsZero() && f.ErrAt.Before(f.NotBefore) {
		errCode = ""
	}
	if f.Present {
		switch {
		case f.NoRoots:
			return State{Kind: StateUnknown, Code: CodeNoRoots}
		case f.Test:
			return State{Kind: StateTest, Code: CodeTestCert}
		case !f.Trusted:
			return State{Kind: StateNotPublic, Code: CodeNotPublic}
		}
		// A renewal that failed with less than a sixth of the lifetime left.
		if errCode != "" && !f.NotAfter.IsZero() && !f.NotBefore.IsZero() {
			life := f.NotAfter.Sub(f.NotBefore)
			if f.NotAfter.Sub(f.Now) < life/6 {
				return State{Kind: StateNeedsAction, Code: errCode}
			}
		}
		return State{Kind: StateSecure}
	}
	if f.LEPaused {
		return State{Kind: StateNeedsAction, Code: CodeIdentifierPause}
	}
	if f.Paused && f.AppliedPaused {
		return State{Kind: StatePaused, Code: pauseCode(f)}
	}
	if errCode != "" {
		return State{Kind: StateNeedsAction, Code: errCode}
	}
	if !f.StartedAt.IsZero() && f.Now.Sub(f.StartedAt) >= SettingUpLimit {
		return State{Kind: StateNeedsAction, Code: CodeNoResult}
	}
	return State{Kind: StateSettingUp}
}

// pauseCode is acme_rate_limited for a name paused by a rate limit, acme_paused_untried for
// a name paused before any failure was recorded or any error was seen (the restart budget
// ran out first, so no check ran), else acme_paused.
func pauseCode(f Facts) string {
	if f.ErrCode == CodeRateLimited && f.RetryAfter.After(f.Now) {
		return CodeRateLimited
	}
	if f.ErrCode == "" && f.Untried {
		return CodePausedUntried
	}
	return CodePaused
}

func deriveUpload(f Facts) State {
	switch {
	case f.KeyLost:
		return State{Kind: StateNeedsAction, Code: CodeKeyLost}
	case f.PutRefused:
		return State{Kind: StateNeedsAction, Code: CodePutRefused}
	case !f.HasUploadedCert:
		return State{Kind: StateSettingUp, Code: CodeBYOWaiting}
	}
	left := f.UploadNotAfter.Sub(f.Now)
	switch {
	case left <= 0:
		return State{Kind: StateExpired, Code: CodeBYOExpired}
	case left <= 14*24*time.Hour:
		return State{Kind: StateNeedsAction, Code: CodeBYOExpiring, DaysLeft: int(left / (24 * time.Hour))}
	case left <= 30*24*time.Hour:
		return State{Kind: StateSecure, Code: CodeBYOExpiring, DaysLeft: int(left / (24 * time.Hour))} // ◇ note under Secure
	}
	return State{Kind: StateSecure}
}
