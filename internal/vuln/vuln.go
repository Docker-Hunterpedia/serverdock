// Package vuln finds the known vulnerabilities of this server's own packages (plan 0059):
// it reads dpkg's status file and the distribution's list, in a short-lived child process.
// An old, missing or unreadable list is "unknown", never "no known problems".
//
// Nothing here runs at package load or starts anything by itself.
package vuln

import (
	"cmp"
	"errors"
	"sort"
	"strings"
)

// The limits of one check.
const (
	MaxFindings  = 2000
	MaxSummary   = 200
	maxBinaries  = 8
	maxNames     = 50
	maxUnpacked  = 1 << 30
	maxToken     = 1 << 20
	maxBlock     = 4 << 20
	maxStatus    = 64 << 20
	maxList      = 512 << 20 // one apt list; read as a stream
	maxPackages  = 20000
	maxTests     = 500000
	MaxAnswer    = 2 << 20
	MaxCISABytes = 8 << 20
)

// The fixed words a check ends with.
var (
	ErrFormat  = errors.New("the list is not in the expected form")
	ErrTooBig  = errors.New("the list is too large")
	ErrRelease = errors.New("the list is for another release")
)

// Task is what the panel asks the child.
type Task struct {
	Distro  string `json:"distro"`  // "ubuntu" or "debian"
	Release string `json:"release"` // the code name: jammy, noble, resolute, bookworm, trixie
	Number  string `json:"number"`  // VERSION_ID, as "24.04" or "13"
	List    string `json:"list"`    // the distribution's file, as downloaded
	Status  string `json:"status"`  // dpkg's status file
	AptDir  string `json:"apt_dir"` // apt's lists, to know other repositories
	Kernel  string `json:"kernel"`  // the running kernel release
	CISA    string `json:"cisa"`    // the reduced list of problems used in attacks; "" none
}

// Known is the reduced CISA list: its date, and the short name of each problem.
type Known struct {
	Date  string            `json:"date"`
	Known map[string]string `json:"known"`
}

// Finding is one known problem in one installed source package.
type Finding struct {
	ID       string   `json:"id"` // a CVE, or the source's own name for a problem
	Source   string   `json:"source"`
	Binaries []string `json:"binaries,omitempty"`
	// Installed is the installed version of the first binary (for the kernel, the running one).
	Installed string `json:"installed"`
	Fixed     string `json:"fixed,omitempty"` // "": no fix is listed
	// Priority is the distribution's word: critical, high, medium, low, negligible or "".
	Priority string `json:"priority,omitempty"`
	Pro      bool   `json:"pro,omitempty"` // the fix is in Ubuntu Pro
	Kernel   bool   `json:"kernel,omitempty"`
	// Flavour is the running kernel's, as "generic" or "amd64".
	Flavour string `json:"flavour,omitempty"`
	// Restart: a fixed kernel is installed and not running.
	Restart bool   `json:"restart,omitempty"`
	Summary string `json:"summary,omitempty"` // from outside: untrusted text
	// Used: listed by CISA as used in attacks. Name is CISA's short name of it.
	Used bool   `json:"used,omitempty"`
	Name string `json:"name,omitempty"`
}

// Answer is what the child says.
type Answer struct {
	Error    string `json:"error,omitempty"`
	Packages int    `json:"packages"`
	// Entries is the size of the list: definitions (Ubuntu) or rows (Debian).
	Entries  int       `json:"entries"`
	Findings []Finding `json:"findings"`
	More     int       `json:"more,omitempty"` // findings left out of the list
	// NotChecked are packages from other repositories: at most 50 names, and the count.
	NotChecked      []string `json:"not_checked,omitempty"`
	NotCheckedCount int      `json:"not_checked_count,omitempty"`
	// CISARead: the list of problems used in attacks was read and marked.
	CISARead bool `json:"cisa_read,omitempty"`
	// OtherUnknown: apt's lists could not be read, so other repositories are not known.
	OtherUnknown bool   `json:"other_unknown,omitempty"`
	ListDate     string `json:"list_date,omitempty"` // RFC 3339; the source's own time, when its file has one
}

// Rank orders priorities, worst first.
func Rank(p string) int {
	switch p {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	case "negligible":
		return 5
	}
	return 4 // not rated
}

// Sort puts the findings worst first: used in attacks, then priority, then with a fix.
func Sort(f []Finding) {
	no := func(b bool) int {
		if b {
			return 0
		}
		return 1
	}
	sort.Slice(f, func(i, j int) bool {
		a, b := f[i], f[j]
		return cmp.Or(cmp.Compare(no(a.Used), no(b.Used)), cmp.Compare(Rank(a.Priority), Rank(b.Priority)),
			cmp.Compare(no(a.Fixed != ""), no(b.Fixed != "")), strings.Compare(a.Source, b.Source), strings.Compare(b.ID, a.ID)) < 0
	})
}
