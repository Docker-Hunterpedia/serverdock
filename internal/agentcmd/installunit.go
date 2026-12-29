package agentcmd

import (
	"fmt"
	"strings"
)

// The fixed names of an installed agent (plan 0032 D3). The data directory holds the identity,
// the instance id, the proxy state and bin/, which the agent user owns so the agent can upgrade
// itself (ADR 0016's pattern). /etc/serverdock-agent/agent.env is root's: the hub can never change
// what the agent reads there.
const (
	InstallUser = "serverdock-agent"
	DataDir     = "/var/lib/serverdock-agent"
	BinDir      = DataDir + "/bin"
	EtcDir      = "/etc/serverdock-agent"
	EnvFile     = EtcDir + "/agent.env"
	// HostLevelFile is serverdock-host's (hostroot.LevelFile).
	HostLevelFile = EtcDir + "/host-level"
	// KeysDir is the root-owned key set the agent's own upgrade checks a release's signing key
	// against (plan 0032 D5): <id>.pem for each trusted key, and "retired" for the ids that are not.
	KeysDir  = EtcDir + "/keys"
	UnitFile = "/etc/systemd/system/serverdock-agent.service"
	UnitName = "serverdock-agent"

	// UnitHeader is the first line of a unit this installer wrote: a re-run replaces only that.
	UnitHeader = "# Written by `serverdock-agent install`; replaced on every install."

	// EnvFlags and EnvBaseURL are the two variables of agent.env. SERVERDOCK_RELEASE_BASE_URL is
	// where the agent fetches signed releases from, recorded at install.
	EnvFlags   = "SERVERDOCK_AGENT_FLAGS"
	EnvBaseURL = "SERVERDOCK_RELEASE_BASE_URL"
)

// Shape is what an installed agent runs: a worker (the slim binary, no domains) or an edge
// server (the full binary with --proxy).
type Shape struct {
	Edge bool
}

// BinaryName is the file in bin/ the unit runs: serverdock-agent for a worker, serverdock for an
// edge server.
func (s Shape) BinaryName() string {
	if s.Edge {
		return "serverdock"
	}
	return "serverdock-agent"
}

// RunArgs are the arguments between the binary and the flags: `run` (the slim agent) or `agent`.
func (s Shape) RunArgs() string {
	if s.Edge {
		return "agent"
	}
	return "run"
}

// GuardArgs are the arguments of the upgrade guard (step 6) after the binary.
func (s Shape) GuardArgs() string {
	if s.Edge {
		return "agent upgrade-guard"
	}
	return "upgrade-guard"
}

// UnitText is the systemd unit of an installed agent. dockerGID is the numeric group of the
// Docker socket (the unit grants only that group; it is root-equivalent, as on the hub).
func UnitText(s Shape, dockerGID int) string {
	bin := BinDir + "/" + s.BinaryName()
	memHigh, memMax := "48M", "96M"
	caps := "CapabilityBoundingSet="
	if s.Edge {
		memHigh, memMax = "128M", "192M"
		caps = "AmbientCapabilities=CAP_NET_BIND_SERVICE\nCapabilityBoundingSet=CAP_NET_BIND_SERVICE"
	}
	var b strings.Builder
	b.WriteString(UnitHeader + "\n")
	b.WriteString(`[Unit]
Description=ServerDock agent
Documentation=https://serverdock.oday-bakkour.com/
After=network-online.target docker.service
Wants=network-online.target
StartLimitIntervalSec=60
StartLimitBurst=6

[Service]
Type=notify
User=` + InstallUser + `
Group=` + InstallUser + `
`)
	fmt.Fprintf(&b, "SupplementaryGroups=%d\n", dockerGID)
	b.WriteString(`EnvironmentFile=` + EnvFile + `
Environment=GODEBUG=disablethp=1
`)
	fmt.Fprintf(&b, "ExecStartPre=-%s.prev %s\n", bin, s.GuardArgs())
	fmt.Fprintf(&b, "ExecStart=%s %s --data %s $%s\n", bin, s.RunArgs(), DataDir, EnvFlags)
	b.WriteString(`Restart=always
RestartSec=2
RestartPreventExitStatus=78
TimeoutStartSec=120
TimeoutStopSec=30
`)
	fmt.Fprintf(&b, "MemoryHigh=%s\nMemoryMax=%s\n", memHigh, memMax)
	b.WriteString(caps + "\n")
	b.WriteString(`NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=` + DataDir + `
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
PrivateIPC=yes
RemoveIPC=yes
ProtectProc=invisible
NoExecPaths=/
ExecPaths=` + BinDir + `/
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectKernelLogs=yes
ProtectControlGroups=yes
ProtectHostname=yes
ProtectClock=yes
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallErrorNumber=EPERM
UMask=0077

[Install]
WantedBy=multi-user.target
`)
	return b.String()
}

// EnvText is agent.env: the flags of the agent (no secret) and the release base URL.
func EnvText(flags, baseURL string) string {
	return "# Written by `serverdock-agent install`; replaced on every install. No secrets belong here.\n" +
		EnvFlags + "=" + flags + "\n" +
		EnvBaseURL + "=" + baseURL + "\n"
}

// ParseEnv reads the two variables of an agent.env this installer wrote; anything else is
// ignored, and a value that is not one plain line is refused.
func ParseEnv(text string) (flags, baseURL string) {
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(line, EnvFlags+"="):
			flags = strings.TrimPrefix(line, EnvFlags+"=")
		case strings.HasPrefix(line, EnvBaseURL+"="):
			baseURL = strings.TrimPrefix(line, EnvBaseURL+"=")
		}
	}
	return flags, baseURL
}
