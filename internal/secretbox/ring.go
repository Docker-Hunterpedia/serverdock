package secretbox

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// retiredDir is DATA/keys/retired: the master keys that a re-key replaced (plan 0033 D7). Deleting
// a file there is the only way to drop a retired key.
const retiredDir = "retired"

// validKeyID reports whether s is a key id: 8 lower-case hex digits.
func validKeyID(s string) bool {
	if len(s) != 2*keyIDLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// RetiredDir is where the retired master keys live under the data directory.
func RetiredDir(dataDir string) string { return filepath.Join(dataDir, keyDir, retiredDir) }

// RetiredPath is the file of the retired key with the given id (8 hex digits).
func RetiredPath(dataDir, id string) (string, error) {
	if !validKeyID(id) {
		return "", fmt.Errorf("secretbox: %q is not a key id", id)
	}
	return filepath.Join(RetiredDir(dataDir), id+".key"), nil
}

// ListRetired returns the ids of the retired keys, sorted. A missing directory is an empty list.
func ListRetired(dataDir string) ([]string, error) {
	ents, err := os.ReadDir(RetiredDir(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("secretbox: %w", err)
	}
	var ids []string
	for _, e := range ents {
		if id, ok := strings.CutSuffix(e.Name(), ".key"); ok && validKeyID(id) && e.Type().IsRegular() {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// loadRetired reads a retired key and checks that its content has the id in its name.
func loadRetired(dataDir, id string) (*Box, error) {
	p, err := RetiredPath(dataDir, id)
	if err != nil {
		return nil, err
	}
	st, err := os.Lstat(p)
	if err != nil {
		return nil, fmt.Errorf("secretbox: the retired key %s is not available: %w", id, err)
	}
	b, err := readKey(p, st)
	if err != nil {
		return nil, err
	}
	if b.KeyID() != id {
		return nil, fmt.Errorf("secretbox: %s does not hold the key its name says", p)
	}
	return b, nil
}

// OpenBackup opens a value of the "backups" class (the S3 backups' wrapped data keys). Those live
// outside the database, so an old backup keeps its old key id: it opens with the current key, or
// with the retired key of that id. No other class opens with a retired key here.
func OpenBackup(dataDir string, cur *Box, aad string, ct []byte) ([]byte, error) {
	if aadClass(aad) != "backups" {
		return nil, fmt.Errorf("secretbox: %q is not a backup value; retired keys open only backups", aadClass(aad))
	}
	pt, err := cur.Open(aad, ct)
	if !errors.Is(err, ErrWrongKey) {
		return pt, err
	}
	id := hex.EncodeToString(ct[1 : 1+keyIDLen]) // Open returned ErrWrongKey, so the header is long enough
	old, lerr := loadRetired(dataDir, id)
	if lerr != nil {
		return nil, fmt.Errorf("%w (and %v)", ErrWrongKey, lerr)
	}
	return old.Open(aad, ct)
}

// RekeyOpener opens database values with one retired key. Only `admin rekey-master` and its
// --resume build it (plan 0033 D8); run-time code opens database classes with the current key only.
type RekeyOpener struct{ box *Box }

// NewRekeyOpener loads the retired key with the given id.
func NewRekeyOpener(dataDir, id string) (*RekeyOpener, error) {
	b, err := loadRetired(dataDir, id)
	if err != nil {
		return nil, err
	}
	return &RekeyOpener{box: b}, nil
}

// KeyID is the id of the retired key.
func (o *RekeyOpener) KeyID() string { return o.box.KeyID() }

// Open opens ct, sealed for aad, with the retired key.
func (o *RekeyOpener) Open(aad string, ct []byte) ([]byte, error) { return o.box.Open(aad, ct) }

// RetireReplacedKeys keeps the master keys of a key directory that a state restore replaced
// (keptKeys, usually DATA/backups/pre-restore-<time>/keys) in DATA/keys/retired, so that S3 backups
// made with them still open. A key that is the current master key, or is already retired, is
// skipped; a retired file with other content is never overwritten. It returns the ids it copied.
func RetireReplacedKeys(dataDir, keptKeys string) ([]string, error) {
	cur, _, _ := keyFileID(KeyPath(dataDir))
	var copied []string
	try := func(src string) error {
		// One read: the id and the copied bytes come from the same buffer.
		st, err := os.Lstat(src)
		if err != nil || !st.Mode().IsRegular() {
			return nil // a missing or odd file is not retired
		}
		key, err := os.ReadFile(src)
		if err != nil {
			return nil
		}
		defer clear(key)
		b, err := New(key)
		if err != nil || b.KeyID() == cur {
			return nil // not a key, or the current one
		}
		dst, err := RetiredPath(dataDir, b.KeyID())
		if err != nil {
			return err
		}
		if _, err := os.Lstat(dst); err == nil {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return fmt.Errorf("secretbox: retiring a replaced key: %w", err)
		}
		if err := writeKeyFile(dst, key); err != nil {
			return fmt.Errorf("secretbox: retiring a replaced key: %w", err)
		}
		copied = append(copied, b.KeyID())
		return nil
	}
	if err := try(filepath.Join(keptKeys, keyFile)); err != nil {
		return copied, err
	}
	ents, _ := os.ReadDir(filepath.Join(keptKeys, retiredDir))
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".key") {
			if err := try(filepath.Join(keptKeys, retiredDir, e.Name())); err != nil {
				return copied, err
			}
		}
	}
	sort.Strings(copied)
	return copied, nil
}
