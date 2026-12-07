package main

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

// refuseRootOnForeignData is the one rule for commands that must run as the owner of
// DATA (plan 0009 D14a, ADR 0010 decision 10): root against a data directory owned
// by another user is refused outright, with no privilege dropping, because it could
// leave root-owned files in DATA that stop the service user's server from starting.
// It prints the exact command to run instead and reports true. The service user has
// no login shell, so the form is `sudo -u NAME serverdock ...`; the root wrapper runs
// the binary directly for a caller that is not root.
func refuseRootOnForeignData(command string, data string, st os.FileInfo, euid int, stderr io.Writer) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok || euid != 0 || sys.Uid == 0 {
		return false
	}
	owner := strconv.Itoa(int(sys.Uid))
	who := "'#" + owner + "'"
	if u, err := user.LookupId(owner); err == nil {
		who = u.Username
	}
	fmt.Fprintf(stderr, "serverdock %s: %s is owned by %s; run: sudo -u %s serverdock %s --data %s\n", command, data, who, who, command, shellQuote(data))
	return true
}

// shellQuote returns s as one shell word: unchanged when it holds only
// [A-Za-z0-9/._-] (and is not empty), else in single quotes with each embedded
// quote written as '\”. The suggested command can then be pasted as it is.
func shellQuote(s string) string {
	safe := s != ""
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '/' || c == '.' || c == '_' || c == '-') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
