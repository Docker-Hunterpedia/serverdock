package hostpanel

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/hostfw"
	. "github.com/Docker-Hunterpedia/serverdock/internal/hostjob"
)

// The actions on who gets into the server and where backups may go (plan 0049 D8 to D10).
// What outlives the session (an SSH key, the terminal) takes a one-time code of its own each
// time; the other changes ask for a recent one.

// Action names.
const (
	ActionSSHKeys      = "host.ssh_keys"
	ActionSSHKeyAdd    = "host.ssh_key_add"
	ActionSSHKeyRemove = "host.ssh_key_remove"
	ActionTerminalOn   = "host.terminal_on"
	ActionTerminalOff  = "host.terminal_off"
	ActionFolderAllow  = "host.folder_allow"
	ActionFolderRemove = "host.folder_remove"
)

// Fixed texts.
const (
	TextShellConsole  = "The terminal was turned off at the console. Only the console turns it on: sudo serverdock host-shell enable --user NAME"
	TextTypeName      = "This account is root on the server: type the server's name to turn the terminal on for it."
	TextNoCodes       = "One-time codes cannot be checked here, so nothing was changed."
	TextFolderInUse   = "A backup target uses this folder. Remove that target first."
	TextFolderUnknown = "ServerDock could not check whether a backup target uses this folder, so it was not removed."
)

// The states of TerminalSetting.
const (
	TerminalOn         = "on"
	TerminalOff        = "off"
	TerminalOffConsole = "off_console"
)

// Coder checks a one-time code of a session and uses it up (auth.Store).
type Coder interface {
	UseCode(ctx context.Context, sessionPublicID, code string) error
}

// useCode takes the code an action was given, after everything else that could refuse it, so
// that a busy server does not cost one.
func (d *Deps) useCode(ctx context.Context, c actions.Call, job string, values map[string]string, code string) error {
	if text := d.Refuse(ctx, job, values, 0); text != "" {
		return actions.Conflict("%s", text)
	}
	if d.Codes == nil || c.Actor.SessionID() == "" {
		return actions.Unavailable(TextNoCodes)
	}
	return d.Codes.UseCode(ctx, c.Actor.SessionID(), code)
}

func validCode(code string) bool {
	return len(code) == 6 && !strings.ContainsFunc(code, func(r rune) bool { return r < '0' || r > '9' })
}

// SSHKeyAddIn is the input of host.ssh_key_add. Neither the key's text nor the code is in the
// activity log: it names the account and the key's fingerprint.
type SSHKeyAddIn struct {
	Account string `json:"account" doc:"an account of host.ssh_keys"`
	Key     string `json:"key" sd:"secret" doc:"one line of a public key: Ed25519, ECDSA or RSA (2048 bits or more), without options"`
	Code    string `json:"code" sd:"secret" doc:"a one-time code, used up by this action"`
}

// Validate implements actions.Validator.
func (in SSHKeyAddIn) Validate() error {
	if !ValidAccount(in.Account) {
		return errors.New("not an account name")
	}
	if _, err := ParseNewKey(in.Key); err != nil {
		return err
	}
	if !validCode(in.Code) {
		return errors.New("code is the 6 digits of your authenticator")
	}
	return nil
}

func (in SSHKeyAddIn) target() string {
	k, err := ParseNewKey(in.Key)
	if err != nil {
		return in.Account
	}
	return in.Account + " " + k.Fingerprint
}

// SSHKeyRemoveIn is the input of host.ssh_key_remove.
type SSHKeyRemoveIn struct {
	Account     string `json:"account"`
	Fingerprint string `json:"fingerprint" doc:"SHA256:..., as host.ssh_keys lists it"`
}

// Validate implements actions.Validator.
func (in SSHKeyRemoveIn) Validate() error {
	if !ValidAccount(in.Account) || !ValidFingerprint(in.Fingerprint) {
		return errors.New("not an account and a key's fingerprint")
	}
	return nil
}

// TerminalOnIn is the input of host.terminal_on.
type TerminalOnIn struct {
	Account    string `json:"account" doc:"the account the shell runs as"`
	AllowRoot  bool   `json:"allow_root,omitempty" doc:"the account is root in practice and may have the shell all the same"`
	ServerName string `json:"server_name,omitempty" doc:"the server's name, typed, when allow_root is set"`
	Code       string `json:"code" sd:"secret" doc:"a one-time code, used up by this action"`
}

// Validate implements actions.Validator.
func (in TerminalOnIn) Validate() error {
	if !ValidAccount(in.Account) || len(in.ServerName) > 253 || !validCode(in.Code) {
		return errors.New("needs an account and the 6 digits of your authenticator")
	}
	return nil
}

// FolderIn is the input of host.folder_allow and host.folder_remove.
type FolderIn struct {
	Path string `json:"path" doc:"below /mnt, /media, /srv, /backup or /data; letters, digits, dots, dashes and underscores"`
}

// Validate implements actions.Validator.
func (in FolderIn) Validate() error {
	if !ValidFolder(in.Path) {
		return errors.New("not a folder that can be allowed: below /mnt, /media, /srv, /backup or /data, with names of letters, digits, dots, dashes and underscores")
	}
	return nil
}

// ssh asks root for the accounts and their keys, and the read helper when each was last used.
func (d *Deps) sshKeys(ctx context.Context) (SSHData, error) {
	var out SSHData
	if err := d.askRoot(ctx, RootReadKeys, &out); err != nil {
		return SSHData{}, err
	}
	d.judgeNotice(out.Protection)
	// The helper answers with reason codes; a person reads words.
	for _, s := range []*string{&out.Protection.Refusals.PasswordOff, &out.Protection.Refusals.RootKeys, &out.Protection.Refusals.RootOff} {
		if *s != "" {
			*s = reasonText(JobSSHSet, *s)
		}
	}
	// Without an answer the time is "not known", which is what an empty field says.
	var uses KeyUses
	if d.ask(ctx, ReadKeyUses, nil, &uses) == nil {
		for i := range out.Accounts {
			for j := range out.Accounts[i].Keys {
				k := &out.Accounts[i].Keys[j]
				if at := uses.Uses[k.Fingerprint]; at > 0 {
					k.LastUsed = iso(time.Unix(at, 0))
				}
			}
		}
	}
	return out, nil
}

// terminalSetting is what root's two files say.
func (d *Deps) terminalSetting() TerminalSetting {
	if d.shellOffAtConsole() {
		return TerminalSetting{State: TerminalOffConsole}
	}
	if d.Terminal != nil {
		if account, on := d.Terminal(); on {
			return TerminalSetting{State: TerminalOn, Account: account}
		}
	}
	return TerminalSetting{State: TerminalOff}
}

// shellOffAtConsole: the marker is there and the dashboard did not write it.
func (d *Deps) shellOffAtConsole() bool {
	if _, err := d.FS.Lstat(checks.HostShellOffMarker); err != nil {
		return false
	}
	b, err := d.FS.ReadFile(checks.HostShellOffMarker, 4<<10)
	return err != nil || !strings.HasPrefix(string(b), checks.HostShellPanelOff+"\n")
}

func (d *Deps) folders() []FolderInfo {
	out := []FolderInfo{}
	list, err := checks.ReadHostFolders(d.FS, d.UID)
	if err != nil {
		return out
	}
	// The folders the drop-in makes writable: it is read as the list is, to be compared.
	var written []string
	if b, err := d.FS.ReadFileNoFollow(checks.HostFoldersDropIn, 8<<10); err == nil {
		for line := range strings.Lines(string(b)) {
			p, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "ReadWritePaths=-")
			if ok && checks.ValidFolder(p) && len(written) < checks.MaxFolders {
				written = append(written, p)
			}
		}
	}
	for _, p := range list {
		f := FolderInfo{Path: p}
		switch {
		case !slices.Contains(written, p):
			f.Problem = "The server's unit settings do not name this folder, so ServerDock cannot write it. Allow it again."
		case d.FolderProblem != nil:
			f.Problem = d.FolderProblem(p)
		}
		out = append(out, f)
	}
	for _, p := range written {
		if !slices.Contains(list, p) {
			out = append(out, FolderInfo{Path: p, Problem: "Left over from a change that did not finish: the server's unit settings name it, the list does not. Allow it again, or remove it."})
		}
	}
	slices.SortFunc(out, func(a, b FolderInfo) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func registerAccess(r *actions.Registry, d *Deps) {
	const needs = " Needs a signed-in session"
	actions.Register(r, actions.Def[actions.None, SSHData]{
		Name: ActionSSHKeys, Summary: "The accounts that may sign in over SSH, their keys, and when each was last used. Session only.",
		Risk: actions.RiskRead, Scope: actions.ScopeAdmin, SessionOnly: true,
		Execute: func(ctx context.Context, _ actions.Call, _ actions.None) (SSHData, error) { return d.sshKeys(ctx) },
	})
	actions.Register(r, actions.Def[SSHKeyAddIn, EnqueueOut]{
		Name: ActionSSHKeyAdd, Summary: "Add a public key to an account's authorized_keys. Every added key raises an alert." + needs + " and a one-time code of its own.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, OwnCode: true,
		Target: SSHKeyAddIn.target,
		Execute: func(ctx context.Context, c actions.Call, in SSHKeyAddIn) (EnqueueOut, error) {
			key, err := ParseNewKey(in.Key)
			if err != nil {
				return EnqueueOut{}, actions.InvalidInput("%s", err.Error())
			}
			v := map[string]string{"account": in.Account, "key": key.Line}
			if err := d.useCode(ctx, c, JobKeyAdd, v, in.Code); err != nil {
				return EnqueueOut{}, err
			}
			return d.enqueue(ctx, c, JobKeyAdd, v)
		},
	})
	change(r, ActionSSHKeyRemove, "Remove a public key from an account's authorized_keys. Refused when no key or password would be left to sign in with.", true,
		func(in SSHKeyRemoveIn) string { return in.Account + " " + in.Fingerprint },
		func(ctx context.Context, c actions.Call, in SSHKeyRemoveIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobKeyRemove, map[string]string{"account": in.Account, "fingerprint": in.Fingerprint})
		})
	actions.Register(r, actions.Def[TerminalOnIn, EnqueueOut]{
		Name: ActionTerminalOn, Summary: "Turn the shell on the server on for an account. An account that is root in practice needs allow_root and the server's typed name. It raises an alert, and is refused when the console turned the terminal off." + needs + " and a one-time code of its own.",
		Risk: actions.RiskMutate, Scope: actions.ScopeAdmin, Sensitive: true, SessionOnly: true, OwnCode: true,
		Target: func(in TerminalOnIn) string { return "terminal as " + in.Account },
		Execute: func(ctx context.Context, c actions.Call, in TerminalOnIn) (EnqueueOut, error) {
			if d.shellOffAtConsole() {
				return EnqueueOut{}, actions.Conflict("%s", TextShellConsole)
			}
			if in.AllowRoot && (d.Hostname == "" || in.ServerName != d.Hostname) {
				return EnqueueOut{}, actions.Conflict("%s", TextTypeName)
			}
			v := map[string]string{"state": On, "account": in.Account, "allow_root": yesNo(in.AllowRoot)}
			if err := d.useCode(ctx, c, JobTerminalSet, v, in.Code); err != nil {
				return EnqueueOut{}, err
			}
			return d.enqueue(ctx, c, JobTerminalSet, v)
		},
	})
	change(r, ActionTerminalOff, "Turn the shell on the server off. Open shells end.", true, func(actions.None) string { return "terminal" },
		func(ctx context.Context, c actions.Call, _ actions.None) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobTerminalSet, map[string]string{"state": Off})
		})
	change(r, ActionFolderAllow, "Allow a folder for local backups and restart ServerDock. It raises an alert. Refused while other jobs run.", true,
		func(in FolderIn) string { return in.Path },
		func(ctx context.Context, c actions.Call, in FolderIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobFolderAdd, map[string]string{"path": in.Path})
		})
	change(r, ActionFolderRemove, "Take back a folder that was allowed for backups and restart ServerDock. The folder and its files stay. Refused while a backup target uses it or other jobs run.", true,
		func(in FolderIn) string { return in.Path },
		func(ctx context.Context, c actions.Call, in FolderIn) (EnqueueOut, error) {
			return d.enqueue(ctx, c, JobFolderDrop, map[string]string{"path": in.Path})
		})
}

// ---- what is recorded ----

// Recorded are a job's values as the activity log and the status hold them: a key to add is
// named by its fingerprint, never by its text or its name. The helper's journal holds the same.
func Recorded(job string, values map[string]string) map[string]string {
	if job == JobSSHSet {
		// The session and the digest of what was seen say nothing to a reader.
		return map[string]string{"password": values["password"], "root": values["root"]}
	}
	if job != JobKeyAdd {
		return values
	}
	out := map[string]string{"account": values["account"]}
	if k, err := ParseNewKey(values["key"]); err == nil {
		out["fingerprint"] = k.Fingerprint
	}
	return out
}

// validRecorded says values are what Recorded gives for the job.
func validRecorded(job string, values map[string]string) bool {
	if job == JobSSHSet {
		return len(values) == 2 && (SSHSettings{Password: values["password"], Root: values["root"]}).Valid()
	}
	if job == JobKeyAdd {
		job = JobKeyRemove // the same two values
	}
	_, _, err := CheckJob(Request{Job: job, Values: Values(values)})
	return err == nil
}

// The titles of the alerts (T1).
const (
	AlertKeyAdded      = "An SSH key was added to the server"
	AlertTerminalOn    = "The terminal on the server was turned on"
	AlertFolder        = "A backup folder was allowed on the server"
	AlertFirewall      = "The server's firewall was changed"
	alertIfNotExpected = " If you did not expect this, undo it on the server's page and change your password and two-factor."
)

// firewallAlertText says what a change of the firewall asks for.
func firewallAlertText(v map[string]string) string {
	if v["state"] != On {
		return "The firewall was turned off from the dashboard."
	}
	list := func(s string) string { return strings.ReplaceAll(s, ",", ", ") }
	ssh := "everybody"
	if v["ssh"] == hostfw.SSHThese {
		ssh = "only " + list(v["addresses"])
	}
	keep := list(v["keep"])
	if keep == "" {
		keep = "none"
	}
	text := "Firewall rules were set from the dashboard: on. SSH for " + ssh + ". Ports kept open by hand: " + keep + "."
	if v["ufw"] == Yes {
		text += " ufw is turned off when the change is kept."
	}
	return text + " The change goes back unless it is kept within a minute."
}

// alert tells the administrators of what would outlive a stolen session. A job whose outcome
// is not known may have done it, so it is told too.
func (d *Deps) alert(job int64, p Payload, state string) {
	if d.Alert == nil || state == StateFailed {
		return
	}
	v := Recorded(p.Job, p.Values)
	var title, detail string
	switch {
	case p.Job == JobKeyAdd:
		title, detail = AlertKeyAdded, "Account "+v["account"]+", key "+v["fingerprint"]+"."
	case p.Job == JobTerminalSet && v["state"] == On:
		title, detail = AlertTerminalOn, "For the account "+v["account"]+"."
	case p.Job == JobFirewallSet:
		title, detail = AlertFirewall, firewallAlertText(v)
	case p.Job == JobFolderAdd:
		title, detail = AlertFolder, "Folder "+v["path"]+"."
	case p.Job == JobSSHSet:
		title, detail = AlertSSHChanged, "Password sign-in: "+v["password"]+", root sign-in: "+v["root"]+" (own: the server's own setting). A stricter setting goes back by itself unless it is kept within 3 minutes."
		if p.Weakens {
			title = AlertSSHWeakened
		}
	default:
		return
	}
	if state != StateSucceeded {
		detail += " The server did not record that the job ended, so check whether it happened."
	}
	d.Alert(job, title, detail+alertIfNotExpected)
}
