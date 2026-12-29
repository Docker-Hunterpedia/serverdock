package hostjob

import "maps"

// What a connected server has (plan 0062 D2, D4): every name, jobs and reads, with the lowest
// level that may ask for it. serverdock-host refuses every other name, and the agent passes on
// no other. A name is added only with a security review; a test in hostroot pins the list.
const (
	LowestUpdates = "updates"
	LowestCare    = "care"
)

var connected = map[string]string{
	ReadPing:        LowestUpdates,
	ReadServices:    LowestUpdates,
	JobHelperUpdate: LowestUpdates,
	ReadJournal:     LowestCare,
	ReadSettings:    LowestCare,
	JobUnitStart:    LowestCare,
	JobUnitStop:     LowestCare,
	JobUnitRestart:  LowestCare,
	JobTimeZone:     LowestCare,
	JobDiskClean:    LowestCare,
	JobSwapMake:     LowestCare,
	JobSwapRemove:   LowestCare,
	JobAutoUpdates:  LowestCare,
}

// Connected is a copy of the list.
func Connected() map[string]string { return maps.Clone(connected) }

// IsConnected says a connected server has this name.
func IsConnected(name string) bool { _, ok := connected[name]; return ok }
