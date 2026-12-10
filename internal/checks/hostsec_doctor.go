package checks

import (
	"strings"
	"time"
)

// The doctor's ShieldDock checks (plan 0015 D10): what needs root. `doctor` run as root
// also writes the answers to the host status file (cmd/serverdock does it with
// HostStatusFromReport), where the panel reads them.

// Check ids of the doctor's host security checks.
const (
	IDSSHPassword  = "ssh-password"
	IDHostFirewall = "host-firewall"
)

// checkSSHPassword asks sshd itself (`sshd -T`, which needs root to read the host keys).
// Without root, or without sshd, it falls back to reading the files and says so.
func (r *runner) checkSSHPassword() []Result {
	res := Result{ID: IDSSHPassword, Title: titleOf(IDSSHPassword)}
	var ans SSHPassword
	source := "sshd -T"
	var out []byte
	var err error
	if r.env.Run != nil {
		out, err = r.env.Run.Run(r.ctx, "sshd", "-T")
	}
	if r.env.Run == nil || err != nil {
		if r.env.Run != nil && isNotFound(err) {
			res.State, res.Detail = Unknown, "sshd is not installed here, so there is no SSH password sign-in to check."
			return []Result{res}
		}
		ans = SSHPasswordFromConfig(r.env.fs())
		source = "the configuration files"
	} else {
		ans = SSHDTOutput(out)
		r.hostSSH = ans.State
	}
	switch ans.State {
	case TriOff:
		res.State = Ok
		res.Detail = "SSH accepts keys only (from " + source + "). " + ans.Reason
	case TriOn:
		res.State = Warn
		res.Detail = "SSH accepts passwords (from " + source + "). " + ans.Reason + " Passwords can be guessed; keys cannot."
		res.Fix = "Sign in with a key, then set PasswordAuthentication no and KbdInteractiveAuthentication no in a file in /etc/ssh/sshd_config.d/ and reload ssh."
	default:
		res.State = Unknown
		res.Detail = "Could not tell whether SSH accepts passwords (from " + source + "). " + ans.Reason
		if source != "sshd -T" {
			res.Fix = "Run: sudo serverdock doctor"
		}
	}
	return []Result{res}
}

// firewallKind says which host firewall manager is active: ufw, firewalld, none of
// them, or unknown. Other nftables or iptables rules are not judged.
func (r *runner) firewallKind() (string, string) {
	if r.env.Run == nil {
		return FirewallUnknown, "Could not look at the firewall."
	}
	ufwKnown := false
	out, err := r.env.Run.Run(r.ctx, "ufw", "status")
	switch {
	case err != nil && len(out) == 0 && isNotFound(err):
		ufwKnown = true
	case strings.Contains(string(out), "Status:"):
		if active, _, _, _ := parseUFW(string(out)); active {
			return FirewallUFW, "ufw is active."
		}
		ufwKnown = true
	}
	fwKnown := false
	out, err = r.env.Run.Run(r.ctx, "systemctl", "is-active", "firewalld")
	switch w := strings.TrimSpace(string(out)); {
	case w == "active":
		return FirewallFirewalld, "firewalld is active."
	case w == "inactive" || w == "unknown" || w == "failed":
		fwKnown = true
	case err != nil && isNotFound(err):
		fwKnown = true
	}
	if ufwKnown && fwKnown {
		return FirewallNone, "Neither ufw nor firewalld is active. ServerDock does not judge other nftables or iptables rules."
	}
	return FirewallUnknown, "Could not tell whether ufw or firewalld is active (it needs root)."
}

func (r *runner) checkHostFirewall() []Result {
	kind, detail := r.firewallKind()
	r.hostFW = kind
	res := Result{ID: IDHostFirewall, Title: titleOf(IDHostFirewall), Detail: detail, State: Ok}
	if kind == FirewallUnknown {
		res.State = Unknown
	}
	return []Result{res}
}

// HostStatusFromReport builds the checks part of the host status file from a doctor
// report. An answer the run did not get is "unknown": the SSH answer counts only when it
// came from `sshd -T`, never from reading the files.
func HostStatusFromReport(rep *Report, now time.Time) *HostStatus {
	c := &HostStatusChecks{WrittenAt: now.UTC().Truncate(time.Second), SSHPassword: TriUnknown, Firewall: FirewallUnknown}
	if rep.hostSSH != "" {
		c.SSHPassword = rep.hostSSH
	}
	if rep.hostFW != "" {
		c.Firewall = rep.hostFW
	}
	return &HostStatus{Format: HostStatusFormat, Checks: c}
}
