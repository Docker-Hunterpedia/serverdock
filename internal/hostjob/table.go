package hostjob

import (
	"encoding/json"
	"regexp"
	"slices"
	"sync"
	"time"
)

// The list of jobs (D4). A job is added only with a security review, and a test pins the list.

// The jobs of D4 built so far, and the reads.
const (
	JobUnitStart   = "unit.start"
	JobUnitStop    = "unit.stop"
	JobUnitRestart = "unit.restart"
	JobTimeZone    = "timezone.set"
	JobDiskClean   = "disk.clean"
	JobSwapMake    = "swap.make"
	JobSwapRemove  = "swap.remove"
	JobAutoUpdates = "autoupdates.set"
	JobUpdatesSet  = "updates.set"
	JobKeyAdd      = "sshkeys.add"
	JobKeyRemove   = "sshkeys.remove"
	JobTerminalSet = "terminal.set"
	JobFolderAdd   = "folder.allow"
	JobFolderDrop  = "folder.remove"
	JobRepair      = "repair.serverdock"
	JobPackages    = "repair.packages"

	// RootReadCheck is root's part of "Check everything": a read, though it takes a moment.
	RootReadCheck = "check.run"

	// RootReadKeys is a read that only root can answer: it is asked of the job socket, and
	// is no job: nothing is recorded and nothing changes.
	RootReadKeys = "sshkeys.list"

	// The firewall (plan 0050 D7). firewall.set is a job; firewall.read is a read of the
	// job socket; keep, back and sync are quick changes of it, under the firewall lock only.
	JobFirewallSet   = "firewall.set"
	RootReadFirewall = "firewall.read"
	QuickKeep        = "firewall.keep"
	QuickBack        = "firewall.back"
	QuickSync        = "firewall.sync"

	// SSH protection (plan 0060 D6). ssh.set is a job; keep and back are quick changes of
	// the job socket, under the SSH lock only, so that Keep is not held up.
	JobSSHSet    = "ssh.set"
	QuickSSHKeep = "ssh.keep"
	QuickSSHBack = "ssh.back"

	UnitServerDock = "serverdock.service"

	// ReadPing says which user read the request; the others are what the pages show.
	ReadPing     = "ping"
	ReadServices = "services"
	ReadJournal  = "journal"
	ReadSettings = "settings"
	ReadKeyUses  = "key_uses"
	ReadSignIns  = "ssh.signins"
)

// The values of the jobs.
const (
	// AllowImportant says the panel asked for a code before it sent the job: without it root
	// refuses a unit that needs one, under whatever name it was asked for.
	AllowImportant = "important"

	CleanLogs     = "logs"
	CleanPackages = "packages"

	On  = "on"
	Off = "off"
	Yes = "yes"
	No  = "no"

	DayDaily = "daily"
)

// SwapSizes are the sizes of a swap file in GiB, and Days the days of automatic updates.
var (
	SwapSizes = []string{"1", "2", "4"}
	Days      = []string{DayDaily, "mon", "tue", "wed", "thu", "fri", "sat", "sun"}
)

// Job is one entry of the table.
type Job struct {
	Name string
	// Timeout bounds the job's program.
	Timeout time.Duration
	// values checks what the request holds and returns it as fixed text.
	values func(map[string]json.RawMessage) (map[string]string, bool)
}

var jobTable = []Job{
	{Name: JobUnitStart, Timeout: 5 * time.Minute, values: unitValues},
	{Name: JobUnitStop, Timeout: 5 * time.Minute, values: unitValues},
	{Name: JobUnitRestart, Timeout: 5 * time.Minute, values: unitValues},
	{Name: JobTimeZone, Timeout: time.Minute, values: zoneValues},
	{Name: JobDiskClean, Timeout: 30 * time.Minute, values: oneOf("what", CleanLogs, CleanPackages)},
	{Name: JobSwapMake, Timeout: 30 * time.Minute, values: oneOf("size", SwapSizes...)},
	{Name: JobSwapRemove, Timeout: 30 * time.Minute, values: noValues},
	{Name: JobAutoUpdates, Timeout: 40 * time.Minute, values: autoValues},
	{Name: JobUpdatesSet, Timeout: 5 * time.Minute, values: oneOf("state", On, Off)},
	{Name: JobKeyAdd, Timeout: 2 * time.Minute, values: keyAddValues},
	{Name: JobKeyRemove, Timeout: 2 * time.Minute, values: keyRemoveValues},
	{Name: JobTerminalSet, Timeout: 5 * time.Minute, values: terminalValues},
	{Name: JobFolderAdd, Timeout: 10 * time.Minute, values: folderValues},
	{Name: JobFolderDrop, Timeout: 10 * time.Minute, values: folderValues},
	{Name: JobRepair, Timeout: 30 * time.Minute, values: noValues},
	// Long: stopping dpkg half way is worse than waiting.
	{Name: JobPackages, Timeout: 90 * time.Minute, values: noValues},
	// It may install the package nftables.
	{Name: JobFirewallSet, Timeout: 10 * time.Minute, values: firewallValues},
	{Name: JobSSHSet, Timeout: 3 * time.Minute, values: sshSetValues},
}

var quickTable = []Job{
	{Name: QuickKeep, Timeout: 40 * time.Second, values: keepValues},
	{Name: QuickBack, Timeout: 40 * time.Second, values: backValues},
	{Name: QuickSync, Timeout: 40 * time.Second, values: noValues},
	{Name: QuickSSHKeep, Timeout: 40 * time.Second, values: sshKeepValues},
	{Name: QuickSSHBack, Timeout: 40 * time.Second, values: sshBackValues},
}

var rootReadTable = []Job{
	{Name: RootReadKeys, Timeout: 8 * time.Second, values: noValues},
	{Name: RootReadCheck, Timeout: 8 * time.Second, values: noValues},
	{Name: RootReadFirewall, Timeout: 8 * time.Second, values: noValues},
}

var readTable = []Job{
	{Name: ReadPing, Timeout: 10 * time.Second, values: noValues},
	{Name: ReadServices, Timeout: 8 * time.Second, values: noValues},
	// D11: 5 seconds of reading; it says when it stopped early.
	{Name: ReadJournal, Timeout: 5 * time.Second, values: journalValues},
	{Name: ReadSettings, Timeout: 8 * time.Second, values: noValues},
	{Name: ReadKeyUses, Timeout: 5 * time.Second, values: noValues},
	// It streams 24 hours of sshd's lines and says when it stopped early.
	{Name: ReadSignIns, Timeout: 5 * time.Second, values: noValues},
}

// strs reads every value as a text, and accepts no key that is not listed.
func strs(v map[string]json.RawMessage, keys ...string) (map[string]string, bool) {
	out := map[string]string{}
	for k, raw := range v {
		var s string
		if !slices.Contains(keys, k) || string(raw) == "null" || json.Unmarshal(raw, &s) != nil {
			return nil, false
		}
		out[k] = s
	}
	return out, true
}

func unitValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "unit", "allow")
	if !ok || !ValidUnit(out["unit"]) {
		return nil, false
	}
	if a, has := out["allow"]; has && a != AllowImportant {
		return nil, false
	}
	return out, true
}

// ValidZone says z has the shape of a time zone's name; root also asks systemd for its list.
func ValidZone(z string) bool { return len(z) <= 64 && zoneName().MatchString(z) }

var zoneName = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+-]*(/[A-Za-z0-9_+-]+){0,2}$`)
})

func zoneValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "zone")
	if !ok || !ValidZone(out["zone"]) {
		return nil, false
	}
	return out, true
}

// ValidHour says h is 00 to 23.
func ValidHour(h string) bool {
	return len(h) == 2 && h[0] >= '0' && h[0] <= '2' && h[1] >= '0' && h[1] <= '9' && h <= "23"
}

func autoValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "state", "day", "hour", "reboot", "take_over")
	if !ok || out["take_over"] != Yes && out["take_over"] != No {
		return nil, false
	}
	switch out["state"] {
	case Off:
		return out, len(out) == 2
	case On:
		return out, len(out) == 5 && slices.Contains(Days, out["day"]) && ValidHour(out["hour"]) &&
			(out["reboot"] == Yes || out["reboot"] == No)
	}
	return nil, false
}

// newKey says a text is a key that may be added. internal/hostssh sets it; a program without
// it (serverdock-host, the agent) cannot add keys.
var newKey func(string) bool

// SetNewKeyCheck is called once, by internal/hostssh when it is linked.
func SetNewKeyCheck(f func(string) bool) { newKey = f }

func keyAddValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "account", "key")
	if !ok || !ValidAccount(out["account"]) {
		return nil, false
	}
	if newKey == nil || !newKey(out["key"]) {
		return nil, false
	}
	return out, true
}

func keyRemoveValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "account", "fingerprint")
	if !ok || !ValidAccount(out["account"]) || !ValidFingerprint(out["fingerprint"]) {
		return nil, false
	}
	return out, true
}

func terminalValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "state", "account", "allow_root")
	switch {
	case !ok:
		return nil, false
	case out["state"] == Off:
		return out, len(out) == 1
	case out["state"] == On:
		return out, len(out) == 3 && ValidAccount(out["account"]) && (out["allow_root"] == Yes || out["allow_root"] == No)
	}
	return nil, false
}

func folderValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "path")
	if !ok || !ValidFolder(out["path"]) {
		return nil, false
	}
	return out, true
}

// Jobs, Reads and RootReads are the names of the three tables.
func Jobs() []string      { return names(jobTable) }
func Reads() []string     { return names(readTable) }
func RootReads() []string { return names(rootReadTable) }

func names(t []Job) []string {
	var out []string
	for _, j := range t {
		out = append(out, j.Name)
	}
	return out
}

func noValues(v map[string]json.RawMessage) (map[string]string, bool) {
	return map[string]string{}, len(v) == 0
}

// oneOf takes exactly one value, key, that is one of allowed.
func oneOf(key string, allowed ...string) func(map[string]json.RawMessage) (map[string]string, bool) {
	return func(v map[string]json.RawMessage) (map[string]string, bool) {
		var s string
		if len(v) != 1 || json.Unmarshal(v[key], &s) != nil {
			return nil, false
		}
		for _, a := range allowed {
			if s == a {
				return map[string]string{key: a}, true
			}
		}
		return nil, false
	}
}

func check(t []Job, r Request) (Job, map[string]string, error) {
	for _, j := range t {
		if j.Name != r.Job {
			continue
		}
		v, ok := j.values(r.Values)
		if !ok {
			return Job{}, nil, &Refusal{ReasonBadValue}
		}
		return j, v, nil
	}
	return Job{}, nil, &Refusal{ReasonUnknownJob}
}

// Quicks are the names of the quick changes.
func Quicks() []string { return names(quickTable) }

// CheckQuick is CheckJob for the quick changes.
func CheckQuick(r Request) (Job, map[string]string, error) { return check(quickTable, r) }

// CheckRootRead is CheckJob for the reads that the job socket answers.
func CheckRootRead(r Request) (Job, map[string]string, error) { return check(rootReadTable, r) }

// CheckJob and CheckRead are the root side's decision about a request.
func CheckJob(r Request) (Job, map[string]string, error)  { return check(jobTable, r) }
func CheckRead(r Request) (Job, map[string]string, error) { return check(readTable, r) }

// Values puts text values into a request.
func Values(v map[string]string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for k, s := range v {
		b, _ := json.Marshal(s)
		out[k] = b
	}
	return out
}
