package domaincheck

import (
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
)

// CAA is one CAA record (RFC 8659).
type CAA struct {
	Flag  uint8
	Tag   string
	Value string
}

// CAAResult is what the CAA pre-check found.
type CAAResult struct {
	// Blocked is true when a CAA record set allows other CAs and not the one ServerDock
	// asks.
	Blocked bool `json:"blocked"`
	// Zone is the name the records were found on (the checked name or a parent).
	Zone string `json:"zone,omitempty"`
	// CAs are the CAs the records allow, cleaned and cut, for the message.
	CAs []string `json:"cas,omitempty"`
}

const (
	maxCAAQueries = 8
	maxCAAShown   = 5
)

// caaParents lists the names RFC 8659 climbs: the name, then each parent while at
// least two labels remain (the TLD itself is never asked), at most maxCAAQueries.
func caaParents(name string) []string {
	var out []string
	for len(out) < maxCAAQueries {
		out = append(out, name)
		i := strings.IndexByte(name, '.')
		if i < 0 || strings.IndexByte(name[i+1:], '.') < 0 {
			break
		}
		name = name[i+1:]
	}
	return out
}

// evalCAA reads one record set for the CA that is asked (a domain such as
// letsencrypt.org). No "issue" record means any CA may issue. A record with an
// "accounturi" or another parameter still names the CA; the account is not checked
// (ServerDock cannot tell which account the CA will see). Unknown tags, even critical
// ones, give no verdict (false): ServerDock cannot know what the CA will do with it, and
// saying "fine" or "blocked" would be a guess.
func evalCAA(zone string, recs []CAA, ca string) (CAAResult, bool) {
	var issuers []string
	any := false
	for _, r := range recs {
		if r.Flag&0x80 != 0 && !knownCAATag(r.Tag) {
			return CAAResult{}, false
		}
	}
	for _, r := range recs {
		if !strings.EqualFold(r.Tag, "issue") {
			continue
		}
		any = true
		d, _, _ := strings.Cut(r.Value, ";")
		d = strings.ToLower(strings.TrimSpace(d))
		if d == ca {
			return CAAResult{Zone: zone}, true
		}
		if d != "" {
			issuers = append(issuers, agent.CleanText(d, 60))
		}
	}
	if !any {
		return CAAResult{Zone: zone}, true
	}
	if len(issuers) > maxCAAShown {
		issuers = issuers[:maxCAAShown]
	}
	return CAAResult{Blocked: true, Zone: zone, CAs: issuers}, true
}

// knownCAATag lists the tags RFC 8659 and the RFCs after it define.
func knownCAATag(t string) bool {
	switch strings.ToLower(t) {
	case "issue", "issuewild", "iodef", "issuemail", "issuevmc", "contactemail", "contactphone":
		return true
	}
	return false
}
