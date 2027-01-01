package hostjob

import (
	"cmp"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Sign-ins of SSH from sshd's own lines (plan 0060 D5). Strangers write into those lines:
// the account name of a failed try is theirs, so the address is read from the fixed end of
// the line and the name of a failed try is never kept.

const (
	// The bounds: nothing of the journal is kept but these counts.
	maxSignInAddresses = 10000
	maxSignInOpen      = 20000
	maxSignInKeys      = 50
	maxSignInGuessed   = 20
	topSignIns         = 10
	// GuessedAfter failed tries from an address that then signs in with a password raise
	// the loud alert.
	GuessedAfter = 10
)

// SignInEvent is what one line says.
type SignInEvent struct {
	// Accepted: the sign-in worked. Otherwise it is a failed try.
	Accepted bool
	// Method is "password", "publickey" or "keyboard-interactive/pam" of an accepted one.
	Method  string
	Account string
	// Fingerprint is the key of an accepted publickey.
	Fingerprint string
	Address     string
	Port        int
}

var failedStarts = []string{"Failed ", "Invalid user ", "error: maximum authentication attempts exceeded for ",
	"Connection closed by authenticating user ", "Connection closed by invalid user ",
	"Disconnected from authenticating user ", "Disconnected from invalid user ",
	"Connection reset by authenticating user ", "Connection reset by invalid user "}

// ParseSignIn reads one message of sshd. ok is false for every other line.
func ParseSignIn(msg string) (ev SignInEvent, ok bool) {
	rest, accepted := strings.CutPrefix(msg, "Accepted ")
	if !accepted && !slices.ContainsFunc(failedStarts, func(p string) bool { return strings.HasPrefix(msg, p) }) {
		return ev, false
	}
	end := strings.TrimSuffix(msg, " [preauth]")
	// A key is named after "ssh2: ".
	if i := strings.LastIndex(end, " ssh2: "); i >= 0 {
		f := strings.Fields(end[i+len(" ssh2: "):])
		if len(f) == 2 && ValidFingerprint(f[1]) {
			ev.Fingerprint, end = f[1], end[:i]
		}
	}
	end = strings.TrimSuffix(end, " ssh2")
	f := strings.Fields(end)
	if len(f) < 3 || f[len(f)-2] != "port" {
		return SignInEvent{}, false
	}
	port, err := strconv.Atoi(f[len(f)-1])
	addr, aerr := netip.ParseAddr(f[len(f)-3])
	if err != nil || aerr != nil || port < 0 || port > 65535 {
		return SignInEvent{}, false
	}
	ev.Address, ev.Port = addr.Unmap().WithZone("").String(), port
	if !accepted {
		ev.Fingerprint = ""
		return ev, true
	}
	a := strings.Fields(rest)
	// "METHOD for NAME from ADDRESS port N": the name of an accepted sign-in is a real one.
	if len(a) < 6 || a[1] != "for" || !ValidAccount(a[2]) || a[3] != "from" {
		return SignInEvent{}, false
	}
	ev.Accepted, ev.Method, ev.Account = true, a[0], a[2]
	return ev, true
}

// AddressCount is an address and its failed connections.
type AddressCount struct {
	Address string `json:"address"`
	Count   int    `json:"count"`
}

// GuessedSignIn is a sign-in with a password after many failed tries from the same address.
type GuessedSignIn struct {
	Address string `json:"address"`
	Account string `json:"account"`
}

// KeySignIn is a sign-in with a key.
type KeySignIn struct {
	At int64 `json:"at"`
	// Mono is the journal's monotonic time of it, in microseconds since the boot Boot.
	Mono        int64  `json:"mono"`
	Boot        string `json:"boot"`
	PID         int    `json:"pid"`
	Account     string `json:"account"`
	Address     string `json:"address"`
	Fingerprint string `json:"fingerprint"`
}

// SSHSignIns is the read "ssh.signins". No name of a failed try is in it.
type SSHSignIns struct {
	// Known: the journal was read. Since is where what was counted begins.
	Known  bool           `json:"known"`
	Since  int64          `json:"since"`
	Failed int            `json:"failed"`
	More   bool           `json:"more" doc:"a limit was reached: more than failed"`
	Top    []AddressCount `json:"top"`
	// Judged: every address could be followed, so an empty Guessed means none.
	Judged  bool            `json:"judged"`
	Guessed []GuessedSignIn `json:"guessed"`
	Keys    []KeySignIn     `json:"keys"`
	// PasswordAccounts signed in with a password since PasswordSince (0: not known).
	PasswordAccounts []string `json:"password_accounts"`
	PasswordSince    int64    `json:"password_since"`
}

type signInConn struct {
	address string
	port    int
}

// SignInCounter counts while the lines stream by, oldest first. Connections are counted, not
// lines, and loopback is left out: ServerDock's own check of SSH is there.
type SignInCounter struct {
	failed  int
	lost    bool
	byAddr  map[string]int
	open    map[signInConn]bool
	order   []signInConn
	next    int
	guessed []GuessedSignIn
	keys    []KeySignIn
}

// NewSignInCounter is an empty count.
func NewSignInCounter() *SignInCounter {
	return &SignInCounter{byAddr: map[string]int{}, open: map[signInConn]bool{}}
}

// Add takes one event, with what the journal says of its line.
func (c *SignInCounter) Add(ev SignInEvent, at, mono int64, boot string, pid int) {
	conn := signInConn{ev.Address, ev.Port}
	if ev.Accepted && ev.Method == "publickey" && ev.Fingerprint != "" {
		if len(c.keys) == maxSignInKeys {
			c.keys = c.keys[1:]
		}
		c.keys = append(c.keys, KeySignIn{At: at, Mono: mono, Boot: boot, PID: pid, Account: ev.Account, Address: ev.Address, Fingerprint: ev.Fingerprint})
	}
	if a, err := netip.ParseAddr(ev.Address); err != nil || a.IsLoopback() {
		return
	}
	switch {
	case ev.Accepted:
		if c.open[conn] { // it failed first and got in: not a failed connection
			c.failed--
			c.byAddr[ev.Address]--
			delete(c.open, conn)
		}
		if ev.Method != "publickey" && c.byAddr[ev.Address] >= GuessedAfter && len(c.guessed) < maxSignInGuessed {
			g := GuessedSignIn{Address: ev.Address, Account: ev.Account}
			if !slices.Contains(c.guessed, g) {
				c.guessed = append(c.guessed, g)
			}
		}
	case !c.open[conn]:
		c.failed++
		c.remember(conn)
		if _, seen := c.byAddr[ev.Address]; !seen && len(c.byAddr) == maxSignInAddresses {
			c.lost = true
			return
		}
		c.byAddr[ev.Address]++
	}
}

func (c *SignInCounter) remember(conn signInConn) {
	if len(c.order) < maxSignInOpen {
		c.order = append(c.order, conn)
	} else {
		delete(c.open, c.order[c.next])
		c.order[c.next] = conn
		c.next = (c.next + 1) % maxSignInOpen
	}
	c.open[conn] = true
}

// Result is the count. complete says every line was seen.
func (c *SignInCounter) Result(complete bool) SSHSignIns {
	out := SSHSignIns{Known: true, Failed: c.failed, More: !complete, Judged: complete && !c.lost, Top: []AddressCount{},
		Guessed: append([]GuessedSignIn{}, c.guessed...), Keys: append([]KeySignIn{}, c.keys...), PasswordAccounts: []string{}}
	for a, n := range c.byAddr {
		if n > 0 {
			out.Top = append(out.Top, AddressCount{a, n})
		}
	}
	slices.SortFunc(out.Top, func(a, b AddressCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Address, b.Address))
	})
	out.Top = out.Top[:min(len(out.Top), topSignIns)]
	return out
}
