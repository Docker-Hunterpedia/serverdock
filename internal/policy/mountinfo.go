package policy

import (
	"bufio"
	"errors"
	"io"
	"path"
	"strconv"
	"strings"
)

// Host mount facts for the bind roots (plan 0005 step 8). Both functions read an
// io.Reader the caller opened (/proc/self/mountinfo, /etc/group), so they have no
// package-level work and are tested with text.

// MountFlags are the options of the mount a path lives on.
type MountFlags struct {
	// MountPoint is the mount's own path.
	MountPoint string
	// NoSuid and NoDev are the "nosuid" and "nodev" options (per-mount options,
	// field 6 of a mountinfo line).
	NoSuid, NoDev bool
}

// MountOf reads mountinfo (proc(5), /proc/self/mountinfo) and returns the mount
// that holds p: the one with the longest mount point that p is within. Escaped
// characters in a mount point (\040 and the like) are decoded. It returns an
// error when no line is usable or none contains p.
func MountOf(mountinfo io.Reader, p string) (MountFlags, error) {
	sc := bufio.NewScanner(mountinfo)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	best, found := MountFlags{}, false
	for sc.Scan() {
		// id parent major:minor root mount-point options [optional fields...] - type source super-options
		f := strings.Fields(sc.Text())
		if len(f) < 7 {
			continue
		}
		mp := unescapeMountField(f[4])
		if !path.IsAbs(mp) || !within(p, mp) {
			continue
		}
		if found && len(mp) < len(best.MountPoint) {
			continue
		}
		opts := map[string]bool{}
		for _, o := range strings.Split(f[5], ",") {
			opts[o] = true
		}
		best, found = MountFlags{MountPoint: mp, NoSuid: opts["nosuid"], NoDev: opts["nodev"]}, true
	}
	if err := sc.Err(); err != nil {
		return MountFlags{}, err
	}
	if !found {
		return MountFlags{}, errors.New("no mount holding the path was found in the mount table")
	}
	return best, nil
}

// unescapeMountField decodes the octal escapes mountinfo uses for space, tab,
// newline and backslash (\040, \011, \012, \134).
func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && len(s) >= i+4 && isOct(s[i+1]) && isOct(s[i+2]) && isOct(s[i+3]) {
			b.WriteByte((s[i+1]-'0')<<6 | (s[i+2]-'0')<<3 | (s[i+3] - '0'))
			i += 3
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func isOct(c byte) bool { return c >= '0' && c <= '7' }

// GroupMembers reads /etc/group text and returns the member names listed for the
// group with this numeric id (the members of a user's primary group are not
// listed there; only supplementary members are). It returns nil when the group
// has none or is not found.
func GroupMembers(group io.Reader, gid uint32) []string {
	sc := bufio.NewScanner(group)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	want := strconv.FormatUint(uint64(gid), 10)
	for sc.Scan() {
		f := strings.Split(sc.Text(), ":")
		if len(f) < 4 || f[2] != want {
			continue
		}
		var out []string
		for _, m := range strings.Split(f[3], ",") {
			if m = strings.TrimSpace(m); m != "" {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}
