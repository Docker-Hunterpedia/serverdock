package agentupgrade

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The root-owned key set of an installed agent (plan 0032 D5, P1): /etc/serverdock-agent/keys/<id>.pem
// for every release key the installer trusted, and keys/retired, one id per line, for the ones that
// are not trusted any more. The agent user cannot write there, and the agent upgrades only to a
// release signed by a key that has its file and is not retired, so a program of the agent's own
// (which embeds its own keys) cannot bring a retired key back. It is the same rule as the main
// program's rootTrusts.

var keyIDRe = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9a-f]{16}$`) })

// RetiredName is the retired list's file name inside the key directory.
const RetiredName = "retired"

// ValidKeyID reports whether s has the shape of a key id.
func ValidKeyID(s string) bool { return keyIDRe().MatchString(s) }

// retiredStrip removes every space, tab and CR from a line of keys/retired (install.sh, the
// installers and this reader all read the file alike).
var retiredStrip = sync.OnceValue(func() *strings.Replacer { return strings.NewReplacer(" ", "", "\t", "", "\r", "") })

// ReadRetired reads a retired-keys list: one id per line, spaces, tabs and CRs removed, empty
// lines ignored. A missing file is an empty list.
func ReadRetired(path string) (map[string]bool, error) {
	retired := map[string]bool{}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return retired, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 16<<10))
	for sc.Scan() {
		if l := retiredStrip().Replace(sc.Text()); l != "" {
			retired[l] = true
		}
	}
	return retired, nil
}

// RootTrusts requires keyID to have its file in the root key set dir, holding that very key, and
// not be on the retired list.
func RootTrusts(dir, keyID string) error {
	if dir == "" {
		return errors.New("this agent has no root key set to check the release's signing key against; run the agent install again")
	}
	if !ValidKeyID(keyID) {
		return fmt.Errorf("the signing key id %q is malformed", keyID)
	}
	retired, err := ReadRetired(dir + "/" + RetiredName)
	if err != nil {
		return fmt.Errorf("the retired key list could not be read: %v", err)
	}
	if retired[keyID] {
		return fmt.Errorf("the release is signed by key %s, which is retired on this server", keyID)
	}
	b, err := readKeyFile(dir + "/" + keyID + ".pem")
	if err != nil {
		return fmt.Errorf("the release is signed by key %s, which is not in this server's root key set (%s); run the agent install again to refresh it", keyID, dir)
	}
	pub, err := release.ParsePublicKey(b)
	if err != nil {
		return fmt.Errorf("the root key file for %s is not a key: %v", keyID, err)
	}
	if id, err := release.KeyID(pub); err != nil || id != keyID {
		return fmt.Errorf("the root key file for %s holds another key", keyID)
	}
	return nil
}

func readKeyFile(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, 16<<10+1))
	if err != nil {
		return nil, err
	}
	if len(b) > 16<<10 {
		return nil, errors.New("too large")
	}
	return b, nil
}
