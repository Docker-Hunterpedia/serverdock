package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxTokenFile bounds a token file: an enrollment token is 47 characters.
const maxTokenFile = 1024

// readTokenFile reads a one-line secret file named by flag (the enrollment token):
// a regular file (a symlink is not followed), owned by the user the process runs as,
// with no group or other permission; the same rules (regular file, no symlink, owned by euid, mode 0600 or tighter),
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

// legacyAgentTokenFile is the name inside DATA of the file an earlier release generated for
// the shared agent token. Nothing reads it any more; backups and the support bundle still
// treat it as a secret while it exists.
const legacyAgentTokenFile = "agent.token"

// legacyAgentTokenSources lists what is left of the shared agent token (removed in plan 0031
// D13): the --agent-token-file flag, SD_AGENT_TOKEN and DATA/agent.token. Nothing is read.
func legacyAgentTokenSources(flagFile, env, data string) []string {
	var out []string
	if flagFile != "" {
		out = append(out, "--agent-token-file")
	}
	if env != "" {
		out = append(out, "SD_AGENT_TOKEN")
	}
	if data != "" {
		if _, err := os.Lstat(filepath.Join(data, legacyAgentTokenFile)); err == nil {
			out = append(out, "DATA/"+legacyAgentTokenFile)
		}
	}
	return out
}

// warnLegacyAgentToken logs one warning when any of them is present.
func warnLegacyAgentToken(log *slog.Logger, flagFile, env, data string) {
	if src := legacyAgentTokenSources(flagFile, env, data); len(src) > 0 {
		log.Warn("the shared agent token was removed in ServerDock " + version + ": " + strings.Join(src, ", ") + " is no longer used; remove the flag and the variable and delete the file (enroll each server instead: docs/guides/add-a-server.md)")
	}
}
