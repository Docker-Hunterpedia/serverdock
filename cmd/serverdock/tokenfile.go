package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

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
