package hostjob

import (
	"encoding/json"
	"slices"
	"strconv"
	"unicode"
	"unicode/utf8"
)

// What the read helper is asked and what it answers. The answers are its words: it runs as a
// user of its own, and every text in them it has cleaned and cut.

// The sources of the logs (D11).
const (
	SourceServerDock = "serverdock"
	SourceDocker     = "docker"
	SourceSignins    = "signins"
	SourceKernel     = "kernel"
	SourceService    = "service"
)

// The time ranges and levels of the logs.
var (
	LogRanges = []string{"15m", "1h", "24h", "7d", "30d", "all"}
	LogLevels = []string{"all", "warning", "error"}
	sources   = []string{SourceServerDock, SourceDocker, SourceSignins, SourceKernel, SourceService}
)

// The limits of one page of logs (D11) and of the list of services.
const (
	MaxLogLines = 500
	MaxLogRead  = 20000
	MaxSearch   = 200
	MaxServices = 1000
	// MaxJournalText bounds one entry's text before the panel hides and cuts it.
	MaxJournalText = 64 << 10
	// wideOutput is the text of a wide read, which the panel then searches.
	wideOutput = 4 * MaxOutput
)

// WideOutput is the most text a read asked to be wide gives.
const WideOutput = wideOutput

// journalValues takes source, range and level, the unit of the source "service", and for
// following a cursor or a time in seconds. The helper is never given the search text: it
// does not know the secrets, so what it matched could tell them. With wide it gives up to
// MaxLogRead lines, and the panel searches them after hiding.
func journalValues(v map[string]json.RawMessage) (map[string]string, bool) {
	out, ok := strs(v, "source", "unit", "range", "level", "wide", "after", "since")
	if !ok || !slices.Contains(sources, out["source"]) || !slices.Contains(LogRanges, out["range"]) || !slices.Contains(LogLevels, out["level"]) {
		return nil, false
	}
	if unit, has := out["unit"]; has != (out["source"] == SourceService) || has && !ValidUnit(unit) {
		return nil, false
	}
	if w, has := out["wide"]; has && w != Yes {
		return nil, false
	}
	if c, has := out["after"]; has && !ValidCursor(c) {
		return nil, false
	}
	if s, has := out["since"]; has {
		if _, err := strconv.ParseUint(s, 10, 40); err != nil {
			return nil, false
		}
	}
	return out, true
}

// ValidSearch says s is a plain text to look for: it is compared, never taken as a pattern.
func ValidSearch(s string) bool {
	if len(s) > MaxSearch || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// ServiceInfo is one unit of the list, with what may be done to it.
type ServiceInfo struct {
	Name        string `json:"name"`
	Description string `json:"description" doc:"ours for well-known services, the unit's own, cleaned, for the others"`
	Active      string `json:"active" doc:"systemd's ActiveState"`
	Sub         string `json:"sub" doc:"systemd's SubState"`
	FileState   string `json:"file_state,omitempty" doc:"systemd's UnitFileState: a unit that is not enabled may not be startable again once stopped"`
	Important   bool   `json:"important" doc:"change it with host.service_control_important, which asks for a code"`
	CanStart    bool   `json:"can_start"`
	CanStop     bool   `json:"can_stop"`
	CanRestart  bool   `json:"can_restart"`
	CutsOff     bool   `json:"cuts_off" doc:"Docker or ServerDock is this unit or needs it: restarting it is refused while other jobs run"`
}

// ServicesData is the answer of the read "services".
type ServicesData struct {
	Services []ServiceInfo `json:"services"`
	More     bool          `json:"more" doc:"there were more units than are listed"`
}

// JournalData is the answer of the read "journal". Cursor, or Since when there was nothing to
// take a cursor from, is where following goes on.
type JournalData struct {
	Lines     []LogLine `json:"lines"`
	Cursor    string    `json:"cursor,omitempty"`
	Since     uint64    `json:"since,omitempty"`
	Truncated bool      `json:"truncated"`
	// Persistent: the server keeps its logs over a restart.
	Persistent bool `json:"persistent"`
}

// SwapInfo is swap that is not ServerDock's: shown and left alone.
type SwapInfo struct {
	Path      string `json:"path"`
	SizeBytes uint64 `json:"size_bytes"`
}

// SwapState is the server's swap.
type SwapState struct {
	Active    bool       `json:"active" doc:"ServerDock's swap file is in use"`
	SizeBytes uint64     `json:"size_bytes,omitempty" doc:"the size of ServerDock's file"`
	Leftover  bool       `json:"leftover" doc:"ServerDock's file is there and not in use: removing it frees the space"`
	Other     []SwapInfo `json:"other"`
	Supported bool       `json:"supported" doc:"the file system can hold a swap file (ext4 or XFS)"`
	Memory    uint64     `json:"memory_bytes"`
	Free      uint64     `json:"free_bytes"`
}

// AutoState is what updates by itself, as apt says it is in force.
type AutoState struct {
	Installed    bool     `json:"installed" doc:"unattended-upgrades is installed; turning this on installs it"`
	On           bool     `json:"on"`
	SecurityOnly bool     `json:"security_only" doc:"only the sources ServerDock names are used"`
	ByHand       bool     `json:"by_hand" doc:"set by hand on the server: changing it needs take_over"`
	Ours         bool     `json:"ours" doc:"ServerDock's files are there"`
	Masked       []string `json:"masked_timers" doc:"timers of apt that are masked: turning on is refused until systemctl unmask ran for them on the server"`
	Origins      []string `json:"origins" doc:"the sources in force"`
	Day          string   `json:"day,omitempty"`
	Hour         string   `json:"hour,omitempty"`
	Reboot       bool     `json:"reboot" doc:"the server restarts by itself when an update needs it"`
	DockerDistro bool     `json:"docker_from_distribution" doc:"the distribution's docker.io is installed: its security updates restart every app"`
}

// TerminalSetting is the shell on the server, as root's files say.
type TerminalSetting struct {
	State   string `json:"state" doc:"on, off or off_console (only the console turns it on)"`
	Account string `json:"account,omitempty"`
}

// FolderInfo is one backup folder the dashboard allowed.
type FolderInfo struct {
	Path    string `json:"path"`
	Problem string `json:"problem,omitempty" doc:"why ServerDock does not use it since its last start (a disk that is not mounted, the folder's modes)"`
}

// Settings is the answer of the read "settings", and of host.server_settings, which adds
// what the panel knows itself.
type Settings struct {
	TimeZone     string    `json:"time_zone"`
	TimeZones    []string  `json:"time_zones"`
	Swap         SwapState `json:"swap"`
	AutoUpdates  AutoState `json:"auto_updates"`
	JournalBytes uint64    `json:"journal_bytes" doc:"what the journal takes on the disk, 0 when unknown"`
	CacheBytes   uint64    `json:"package_cache_bytes" doc:"the downloaded packages apt keeps"`
	// What follows the panel fills in.
	Read          bool            `json:"read" doc:"false: the server could not be asked, so only the fields of the disk and of updates are set"`
	Updates       string          `json:"updates" doc:"server updates from the dashboard: on, off, off_console (only the console turns them on), not_set_up or unavailable"`
	DiskFreeBytes uint64          `json:"disk_free_bytes" doc:"free space where ServerDock keeps its data"`
	DiskFull      bool            `json:"disk_full" doc:"less than 100 MB is free: cleaning from the panel may not work, show clean_commands"`
	CleanCommands []string        `json:"clean_commands" doc:"what to run on the server to free space"`
	Terminal      TerminalSetting `json:"terminal"`
	Folders       []FolderInfo    `json:"backup_folders" doc:"the folders the dashboard allowed for backups"`
}
