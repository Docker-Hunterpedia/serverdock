package hostjob

import (
	"encoding/json"
	"slices"
)

// What the agent answers to host_job and host_read (plan 0062 D5, D6). The other end may be
// taken over: states and reasons come from fixed lists, and data is read only by the decoder
// of the read that was asked for.

// StateUnreached: the helper's socket could not be connected to, so nothing was asked.
const StateUnreached = "unreached"

// Sent is what host_job says: Accepted means root recorded the job and goes on; else State
// and Reason say what came instead.
type Sent struct {
	Accepted bool   `json:"accepted,omitempty"`
	State    string `json:"state,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// RawReply is what host_read says, with the data as the helper sent it.
type RawReply struct {
	State  string          `json:"state"`
	Reason string          `json:"reason,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

// ReadReply is host_read decoded: at most the one field of the read that was asked for.
type ReadReply struct {
	State, Reason string
	Ping          *PingData
	Services      *ServicesData
	Journal       *JournalData
	Settings      *Settings
}

// maxSent bounds the answer of host_job.
const maxSent = 4 << 10

var sentStates = []string{StateSucceeded, StateFailed, StateRefused, StateUnknown, StateUnreached}

func knownReason(r string) string {
	if slices.Contains(reasons, r) {
		return r
	}
	return ""
}

// DecodeSent reads the answer of host_job.
func DecodeSent(b []byte) (Sent, error) {
	var s Sent
	if len(b) > maxSent || json.Unmarshal(b, &s) != nil {
		return Sent{}, errAnswer
	}
	// Accepted, or what came instead: never both, never neither.
	if s.Accepted != (s.State == "") || !s.Accepted && !slices.Contains(sentStates, s.State) {
		return Sent{}, errAnswer
	}
	if s.Accepted {
		return Sent{Accepted: true}, nil
	}
	s.Reason = knownReason(s.Reason)
	return s, nil
}

// DecodeReadReply reads the answer of host_read to the read that was asked for.
func DecodeReadReply(b []byte, read string) (ReadReply, error) {
	var in RawReply
	if len(b) > MaxAnswerData+1024 || json.Unmarshal(b, &in) != nil || !slices.Contains(sentStates, in.State) {
		return ReadReply{}, errAnswer
	}
	out := ReadReply{State: in.State, Reason: knownReason(in.Reason)}
	if in.State != StateSucceeded {
		return out, nil
	}
	var err error
	switch read {
	case ReadPing:
		var v PingData
		v, err = DecodePing(in.Data)
		out.Ping = &v
	case ReadServices:
		var v ServicesData
		v, err = DecodeServices(in.Data)
		out.Services = &v
	case ReadJournal:
		var v JournalData
		v, err = DecodeJournal(in.Data, MaxOutput, MaxAnswerData)
		out.Journal = &v
	case ReadSettings:
		var v Settings
		v, err = DecodeSettings(in.Data)
		out.Settings = &v
	default:
		err = errAnswer
	}
	if err != nil {
		return ReadReply{}, errAnswer
	}
	return out, nil
}
