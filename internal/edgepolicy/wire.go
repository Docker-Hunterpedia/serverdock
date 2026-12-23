package edgepolicy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// The arguments and answers of the guard's ops, as the hub sends them and the agent reads
// them. Both ends decode strictly (unknown and repeated keys are refused).

// PutArgs is guard_put. Policy nil removes the service's policy.
type PutArgs struct {
	Service int64   `json:"service"`
	Version int64   `json:"version"`
	Policy  *Policy `json:"policy"`
}

// PutResult answers guard_put. The policy is in force when it arrives; Saved says whether it
// is also on disk, so that it is there after a restart.
type PutResult struct {
	Saved  bool   `json:"saved"`
	Reason string `json:"reason,omitempty"`
}

// ReadArgs is guard_read. Cursor continues the list of bans (track 40-C).
type ReadArgs struct {
	Cursor string `json:"cursor,omitempty"`
}

// ReadResult answers guard_read. Track 40-A needs the policies the agent holds; track 40-C
// adds the state of the apps and the bans.
type ReadResult struct {
	Policies   []Held       `json:"policies"`
	Unreadable []Unreadable `json:"unreadable,omitempty"`

	// The first page (no cursor) has the apps, the suggestions and the data.
	Apps   []AppGuard        `json:"apps,omitempty"`
	Ranges []RangeSuggestion `json:"ranges,omitempty"`
	Data   *NetData          `json:"data,omitempty"`
	// Bans in the order of their keys; Next continues the list, "" at its end.
	Bans []Ban  `json:"bans,omitempty"`
	Next string `json:"next,omitempty"`
}

// Unreadable is a saved policy that is not in force. Service -1: not one app's (the
// directory). Reason is ServerDock's own words and never quotes the file.
type Unreadable struct {
	Service int64  `json:"service"`
	Reason  string `json:"reason"`
}

// Held is one policy in force on a server.
type Held struct {
	Service   int64 `json:"service"`
	Version   int64 `json:"version"`
	Restricts bool  `json:"restricts,omitempty"`
	// Hash is Policy.Hash of what is saved on disk; "" when it is not saved, or the agent
	// does not say: the hub then sends the policy again.
	Hash string `json:"hash,omitempty"`
}

// Hash names the content of a policy: the hex SHA-256 of its JSON.
func (p *Policy) Hash() string {
	b, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// MaxHeld and MaxHeldBytes bound the policies one server holds, in number and as JSON.
const (
	MaxHeld      = 512
	MaxHeldBytes = 8 << 20
)
