package hostjob

import (
	"crypto/rsa"
	"encoding/base64"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
)

// SSH keys, the terminal and the backup folders (plan 0049 D8 to D10): the shapes of the
// values, and the parsers of an authorized_keys file and of sshd's settings. All of it is
// read by root and by the panel; none of it touches the server.

const (
	// MaxAccountName is what useradd allows.
	MaxAccountName = 32
	// MaxNewKey bounds the line of a key to add.
	MaxNewKey = 8 << 10
	// MaxKeyName bounds the name written after a key.
	MaxKeyName = 100
	// MaxKeyFile is the largest authorized_keys file that is read or written.
	MaxKeyFile = 256 << 10
	// MinRSABits is the smallest RSA key that is added.
	MinRSABits = 2048
)

// ValidAccount says name is one useradd makes: it goes into root's files and argument lists.
func ValidAccount(s string) bool {
	if s == "" || len(s) > MaxAccountName || s[0] == '-' || s[0] == '.' {
		return false
	}
	return !strings.ContainsFunc(s, func(r rune) bool {
		return !(r == '_' || r == '-' || r == '.' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z')
	})
}

var fingerprint = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^SHA256:[A-Za-z0-9+/]{43}$`) })

// ValidFingerprint says s is a key's SHA-256 fingerprint as ssh writes it.
func ValidFingerprint(s string) bool { return fingerprint().MatchString(s) }

// ValidFolder says p is a path a backup folder may have (checks.ValidFolder).
func ValidFolder(p string) bool { return checks.ValidFolder(p) }

// NewKey is a public key that may be added.
type NewKey struct {
	// Line is what is written: type, key and the cleaned name, nothing else.
	Line        string
	Type        string
	Fingerprint string
}

// addable are the types of key that are added (D8).
var addable = []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "ecdsa-sha2-nistp384", "ecdsa-sha2-nistp521", "ssh-rsa"}

// knownTypes are the types that a line of a file may begin with.
var knownTypes = append([]string{"ssh-dss", "sk-ssh-ed25519@openssh.com", "sk-ecdsa-sha2-nistp256@openssh.com"}, addable...)

var errKey = errors.New("not a public key that can be added: one line of an Ed25519, ECDSA or RSA (2048 bits or more) key, without options")

// plainKey reads "type base64 [comment]": the type word must be the key's own type, so that
// nothing that sshd would take as options passes for a key without them.
func plainKey(line string) (key ssh.PublicKey, comment string, ok bool) {
	f := strings.Fields(line)
	if len(f) < 2 || !slices.Contains(knownTypes, f[0]) {
		return nil, "", false
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, "", false
	}
	key, err = ssh.ParsePublicKey(blob)
	if err != nil || key.Type() != f[0] {
		return nil, "", false
	}
	return key, strings.Join(f[2:], " "), true
}

func rsaBits(key ssh.PublicKey) int {
	if c, ok := key.(ssh.CryptoPublicKey); ok {
		if k, ok := c.CryptoPublicKey().(*rsa.PublicKey); ok {
			return k.N.BitLen()
		}
	}
	return 0
}

// KeyName is a key's comment as it may be written and shown.
func KeyName(s string) string { return strings.TrimSpace(Clean(s, MaxKeyName)) }

// ParseNewKey reads a key that is to be added. Options and a second line are refused.
func ParseNewKey(s string) (NewKey, error) {
	if len(s) > MaxNewKey || !utf8.ValidString(s) {
		return NewKey{}, errKey
	}
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "\n\r\x00") {
		return NewKey{}, errKey
	}
	key, comment, ok := plainKey(s)
	if !ok || !slices.Contains(addable, key.Type()) || key.Type() == "ssh-rsa" && rsaBits(key) < MinRSABits {
		return NewKey{}, errKey
	}
	// Written again from the key, so that only what was understood is in the line.
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	if name := KeyName(comment); name != "" {
		line += " " + name
	}
	return NewKey{Line: line, Type: key.Type(), Fingerprint: ssh.FingerprintSHA256(key)}, nil
}

// KeyLine is one key of an authorized_keys file.
type KeyLine struct {
	// Start and End are the line's bytes in the file, its line break included.
	Start int `json:"-"`
	End   int `json:"-"`

	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name,omitempty"`
	// Restricted: the line has options.
	Restricted bool `json:"restricted,omitempty"`
	Bits       int  `json:"bits,omitempty"`
}

// ParseAuthorizedKeys reads a file line by line. unreadable counts the lines that are
// neither empty, a comment nor a key that is understood; they are kept as they are.
func ParseAuthorizedKeys(b []byte) (keys []KeyLine, unreadable int) {
	for start := 0; start < len(b); {
		end := len(b)
		if i := slices.Index(b[start:], '\n'); i >= 0 {
			end = start + i + 1
		}
		k := KeyLine{Start: start, End: end}
		line := strings.TrimLeft(strings.TrimRight(string(b[start:end]), "\r\n"), " \t")
		start = end
		if line == "" || line[0] == '#' {
			continue
		}
		key, comment, ok := plainKey(line)
		if !ok {
			first := strings.Fields(line)
			// A line that begins with a type and is no key of it is broken, not restricted.
			if len(first) == 0 || slices.Contains(knownTypes, first[0]) {
				unreadable++
				continue
			}
			var options []string
			var err error
			var rest []byte
			key, comment, options, rest, err = ssh.ParseAuthorizedKey([]byte(line))
			if err != nil || len(options) == 0 || len(rest) != 0 {
				unreadable++
				continue
			}
			k.Restricted = true
		}
		k.Type, k.Fingerprint, k.Name, k.Bits = key.Type(), ssh.FingerprintSHA256(key), KeyName(comment), rsaBits(key)
		keys = append(keys, k)
	}
	return keys, unreadable
}

// SSHDConfig is what `sshd -T` says is in force.
type SSHDConfig struct {
	// OK: the settings that decide were all there.
	OK              bool
	PubkeyAuth      bool
	PasswordAuth    bool
	PermitRootLogin string
	// KbdInteractive is "yes", "no" or "" when not reported. With PAM it asks for a
	// password, whatever PasswordAuthentication says.
	KbdInteractive string
	// Listen are the "listenaddress" lines: address and port.
	Listen           []string
	KeyFiles         []string
	KeysCommand      string
	Algorithms       []string
	StrictModes      bool
	AuthMethods      []string
	RevokedKeys      bool
	AllowDeny        bool
	ForceCommand     bool
	ChrootedSessions bool
	// UsePAM: without it sshd itself refuses an account whose password is locked with "!",
	// keys included. Not reported means no.
	UsePAM bool
}

// ParseSSHD reads the output of `sshd -T`: a keyword in lower case and its value per line.
func ParseSSHD(lines []string) SSHDConfig {
	c := SSHDConfig{StrictModes: true}
	seen := map[string]bool{}
	for _, l := range lines {
		k, v, ok := strings.Cut(strings.TrimSpace(l), " ")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		set := v != "" && v != "none"
		k = strings.ToLower(k)
		seen[k] = true
		switch k {
		case "pubkeyauthentication":
			c.PubkeyAuth = v == "yes"
		case "passwordauthentication":
			c.PasswordAuth = v == "yes"
		case "permitrootlogin":
			c.PermitRootLogin = v
		case "listenaddress":
			c.Listen = append(c.Listen, v)
		case "kbdinteractiveauthentication":
			c.KbdInteractive = v
		case "authorizedkeysfile":
			c.KeyFiles = strings.Fields(v)
		case "authorizedkeyscommand":
			if set {
				c.KeysCommand = Clean(v, maxName)
			}
		case "pubkeyacceptedalgorithms", "pubkeyacceptedkeytypes":
			c.Algorithms = strings.Split(v, ",")
		case "usepam":
			c.UsePAM = v == "yes"
		case "strictmodes":
			c.StrictModes = v != "no"
		case "authenticationmethods":
			c.AuthMethods = strings.Fields(v)
		case "revokedkeys":
			c.RevokedKeys = c.RevokedKeys || set
		case "allowusers", "denyusers", "allowgroups", "denygroups":
			c.AllowDeny = true
		case "forcecommand":
			c.ForceCommand = c.ForceCommand || set
		case "chrootdirectory":
			c.ChrootedSessions = c.ChrootedSessions || set
		}
	}
	c.OK = seen["pubkeyauthentication"] && seen["passwordauthentication"] && seen["permitrootlogin"] && seen["authorizedkeysfile"]
	return c
}

// Alone says one method is enough to sign in: AuthenticationMethods is unset, "any", or
// has a list of just this method.
func (c SSHDConfig) Alone(method string) bool {
	if len(c.AuthMethods) == 0 {
		return true
	}
	return slices.ContainsFunc(c.AuthMethods, func(list string) bool {
		// A list may name a submethod, as in "keyboard-interactive:pam".
		return list == "any" || list == method || strings.HasPrefix(list, method+":") && !strings.Contains(list, ",")
	})
}

// Accepts says sshd takes signatures of a key of this type.
func (c SSHDConfig) Accepts(keyType string) bool {
	if keyType == "ssh-dss" && len(c.Algorithms) == 0 {
		return false
	}
	if len(c.Algorithms) == 0 {
		return true
	}
	if keyType == "ssh-rsa" {
		return slices.Contains(c.Algorithms, "rsa-sha2-256") || slices.Contains(c.Algorithms, "rsa-sha2-512") || slices.Contains(c.Algorithms, "ssh-rsa")
	}
	return slices.Contains(c.Algorithms, keyType)
}

// The files of a home that ServerDock understands.
const (
	KeyFile  = ".ssh/authorized_keys"
	KeyFile2 = ".ssh/authorized_keys2"
)

// OwnKeyFiles are the files of a home that sshd reads, when it reads nothing else: standard
// is false when AuthorizedKeysFile names another place or leaves authorized_keys out.
func (c SSHDConfig) OwnKeyFiles() (files []string, standard bool) {
	standard = true
	for _, f := range c.KeyFiles {
		switch f = strings.TrimPrefix(f, "%h/"); f {
		case KeyFile, KeyFile2:
			if !slices.Contains(files, f) {
				files = append(files, f)
			}
		default:
			standard = false
		}
	}
	return files, standard && slices.Contains(files, KeyFile)
}

// SSHDFile is what one of sshd's configuration files says that sshd -T does not: whether it
// has a Match block, and which files it includes.
func SSHDFile(b []byte) (match bool, includes []string) {
	for l := range strings.Lines(string(b)) {
		f := strings.FieldsFunc(l, func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' || r == '=' || r == '"' })
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		switch strings.ToLower(f[0]) {
		case "match":
			match = true
		case "include":
			for _, p := range f[1:] {
				if strings.HasPrefix(p, "#") {
					break
				}
				includes = append(includes, p)
			}
		}
	}
	return match, includes
}

// Why sshd's settings cannot say who gets in.
const (
	UnsureUnreadable = "unreadable"
	UnsureMatch      = "match"
	UnsureAllowDeny  = "allow_or_deny"
	UnsureOptions    = "daemon_options"
	UnsureForced     = "forced_command"
	UnsureRevoked    = "revoked_keys"
)

// PasswordLogin of SSHInfo.
const (
	PasswordOn      = "on"
	PasswordOff     = "off"
	PasswordUnknown = "unknown"
)

// SSHInfo is how the server's SSH lets people in, as far as it can be said.
type SSHInfo struct {
	PasswordLogin string `json:"password_login" doc:"on (an account that is root or may use sudo can sign in with a password), off or unknown"`
	// AcceptsPasswords is sshd's alone, whatever the account: what "Off" is shown from.
	AcceptsPasswords string `json:"accepts_passwords" doc:"on (SSH takes a password from someone), off (from nobody) or unknown"`
	OtherServer      bool   `json:"other_server" doc:"another SSH server listens on this server; ServerDock does not change it"`
	// Changeable: keys can be added and removed here.
	Changeable bool     `json:"changeable" doc:"false: keys are only shown (another AuthorizedKeysFile, an AuthorizedKeysCommand, or settings that cannot be read)"`
	KeyFiles   []string `json:"authorized_keys_files" doc:"AuthorizedKeysFile as sshd reports it"`
	KeyCommand bool     `json:"authorized_keys_command" doc:"an AuthorizedKeysCommand also gives keys"`
	PubkeyOff  bool     `json:"pubkey_off" doc:"sshd accepts no keys (PubkeyAuthentication no)"`
	Unsure     []string `json:"unsure" doc:"why who gets in cannot be said: unreadable, match, allow_or_deny, daemon_options, forced_command, revoked_keys"`
}

// SSHKey is one key of an account.
type SSHKey struct {
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name,omitempty" doc:"the key's comment, cleaned"`
	Restricted  bool   `json:"restricted,omitempty" doc:"the line has options: with restrictions"`
	Removable   bool   `json:"removable" doc:"false: it is in authorized_keys2, or on more than one line"`
	// LastUsed is filled by the panel from the sign-ins.
	LastUsed string `json:"last_used,omitempty" doc:"RFC 3339; empty: not known"`
}

// SSHAccount is an account that may sign in.
type SSHAccount struct {
	Name    string `json:"name"`
	Root    bool   `json:"root,omitempty"`
	Sudo    bool   `json:"sudo,omitempty" doc:"it may use sudo for everything"`
	CanRoot bool   `json:"can_become_root" doc:"root in practice: the terminal needs allow_root for it"`
	// Problem: why its keys could not be read, or would not work.
	Problem    string   `json:"problem,omitempty" doc:"unreadable (its key file could not be read safely) or permissions (sshd ignores keys here: the home, .ssh or the file is writable by others or owned by someone else)"`
	Keys       []SSHKey `json:"keys"`
	OtherLines int      `json:"other_lines,omitempty" doc:"lines that are not understood; they are kept as they are"`
}

// The problems of an account's key file.
const (
	ProblemUnreadable = "unreadable"
	ProblemModes      = "permissions"
)

// SSHData is the answer of the root read "sshkeys.list".
type SSHData struct {
	SSH      SSHInfo      `json:"ssh"`
	Accounts []SSHAccount `json:"accounts"`
	// Protection is ServerDock's two settings of sshd (plan 0060).
	Protection SSHProtection `json:"protection"`
}

// KeyUses is the answer of the read "key_uses": when a key was last seen signing in.
type KeyUses struct {
	// Uses is seconds since 1970 by fingerprint.
	Uses map[string]int64 `json:"uses"`
}

var accepted = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^Accepted publickey for \S+ from \S+ port [0-9]+ ssh2: \S+ (SHA256:[A-Za-z0-9+/]{43})(?: |$)`)
})

// SignInKey is the fingerprint of a line of sshd that accepted a key, "" for any other. It
// is anchored at the start: names that strangers type are only ever later in a line.
func SignInKey(message string) string {
	if m := accepted().FindStringSubmatch(message); m != nil {
		return m[1]
	}
	return ""
}
