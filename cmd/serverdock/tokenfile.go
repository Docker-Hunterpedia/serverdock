package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/hub"
)

// maxTokenFile bounds the token file: a token is 43 characters.
const maxTokenFile = 1024

// readAgentTokenFile reads the agent token from path (plan 0009 D20, gap G11): the
// file must be a regular file (a symlink is not followed), owned by the user the
// process runs as, with no group or other permission. The token's text is never put in
// an error. Its length is: hub.ValidateToken says how many characters a too-short
// token has. The caller exits 78 on any error.
func readAgentTokenFile(path string, euid int) (string, error) {
	return readTokenFile("--agent-token-file", path, euid, hub.ValidateToken)
}

// readTokenFile is readAgentTokenFile for any one-line secret file named by flag:
// the same rules (regular file, no symlink, owned by euid, mode 0600 or tighter),
// then validate. The secret is never in an error.
func readTokenFile(flag, path string, euid int, validate func(string) error) (string, error) {
	if path == "" {
		return "", errors.New(flag + " is empty")
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return "", fmt.Errorf("%s %s is a symbolic link; give the real path", flag, path)
		}
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("%s %s: %w", flag, path, err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", flag, path, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s %s is not a regular file", flag, path)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != euid {
		return "", fmt.Errorf("%s %s is owned by uid %d, not the user ServerDock runs as (uid %d)", flag, path, sys.Uid, euid)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s %s is accessible to group or others (mode %04o); fix it with: chmod 600 %s", flag, path, st.Mode().Perm(), path)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", flag, path, err)
	}
	if len(b) > maxTokenFile {
		return "", fmt.Errorf("%s %s is larger than %d bytes: it should hold only the token", flag, path, maxTokenFile)
	}
	tok := trimToken(b)
	if err := validate(tok); err != nil {
		return "", fmt.Errorf("%s %s: %w", flag, path, err)
	}
	return tok, nil
}

// trimToken drops surrounding ASCII white space (a trailing newline).
func trimToken(b []byte) string {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ' || b[len(b)-1] == '\t') {
		b = b[:len(b)-1]
	}
	for len(b) > 0 && (b[0] == ' ' || b[0] == '\t' || b[0] == '\n' || b[0] == '\r') {
		b = b[1:]
	}
	return string(b)
}

// resolveAgentToken picks the token from the flag's file or from SD_AGENT_TOKEN. The
// two together are refused (it is unclear which is meant); the environment
// variable keeps working, with a warning, because it is visible to anyone who can
// read the process's environment.
func resolveAgentToken(file, env string, euid int, warn func(string)) (string, error) {
	switch {
	case file != "" && env != "":
		return "", errors.New("both --agent-token-file and SD_AGENT_TOKEN are set; use only the file")
	case file != "":
		return readAgentTokenFile(file, euid)
	case env != "":
		warn("SD_AGENT_TOKEN is set: an environment variable can be read by other tools on this host; prefer --agent-token-file")
	}
	return env, nil
}
