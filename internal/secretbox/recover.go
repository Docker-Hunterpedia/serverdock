package secretbox

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// nextSuffix names the new master key while a re-key is under way: DATA/keys/master.key.next.
const nextSuffix = ".next"

// ErrKeyFilesMismatch is Recover's refusal for key files that do not match the database
// (table row 4): both files are kept.
var ErrKeyFilesMismatch = errors.New("the master key files do not match this database; see docs/install.md#master-key-recovery")

// Recovery says which row of ADR 0033's table matched and what was (or would be) done.
type Recovery struct {
	// Row is 1 (normal), 2 (rolled back), 3 (rolled forward), 5 (a database from before a re-key)
	// or 6 (neither: LoadOrCreate refuses as it always did).
	Row int
	// Retired is the retired key's id that the database names (row 5).
	Retired string
	// OldID and NewID are the key ids of a re-key that row 3 finished ("" otherwise; OldID is also
	// "" when master.key was unreadable).
	OldID, NewID string
	// Note is a sentence for the log or the console; it never holds key bytes.
	Note string
}

// Normal reports row 1: nothing to do.
func (r Recovery) Normal() bool { return r.Row == 1 }

func keyFileID(path string) (id string, exists bool, err error) {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", true, err
	}
	b, err := readKey(path, st)
	if err != nil {
		return "", true, err
	}
	return b.KeyID(), true, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Recover brings the master key files to the state the database names, before LoadOrCreate runs
// (plan 0033 D7). metaID is the recorded key id (meta.secretbox_key_id) and haveMeta says whether one
// is recorded. With apply false it only reports (doctor). The rows are checked in order and the
// first match wins; meta = id(master.key) is tested first.
func Recover(dataDir, metaID string, haveMeta, apply bool) (Recovery, error) {
	master, next := KeyPath(dataDir), KeyPath(dataDir)+nextSuffix
	if apply {
		// Half-written key copies of a crashed atomic write (the caller holds the lock): the new key
		// and the retired keys are written this way, and a leftover is key material nobody reads.
		for _, pat := range []string{next + ".tmp*", filepath.Join(RetiredDir(dataDir), "*.tmp*")} {
			tmps, _ := filepath.Glob(pat)
			for _, t := range tmps {
				_ = os.Remove(t)
			}
		}
	}
	masterID, haveMaster, merr := keyFileID(master)
	nextID, haveNext, nerr := keyFileID(next)
	if haveNext && nerr != nil {
		return Recovery{}, fmt.Errorf("%w: %v", ErrKeyFilesMismatch, nerr)
	}
	if haveMaster && merr != nil {
		// An unreadable master key is LoadOrCreate's message to give, never repaired here, except
		// that a committed re-key (row 3) does not need it: the new key is the one the database
		// names, and the rename replaces the unreadable file.
		if !(haveNext && haveMeta && metaID == nextID) {
			return Recovery{Row: 6}, nil
		}
		haveMaster = false
	}
	switch {
	case haveMeta && haveMaster && metaID == masterID && !haveNext:
		return Recovery{Row: 1}, nil
	case haveMeta && haveMaster && metaID == masterID:
		// Row 2: the re-key's transaction never committed.
		rec := Recovery{Row: 2, Note: "an unfinished master key re-key was rolled back (the database still uses the current key)"}
		if !apply {
			rec.Note = "an unfinished master key re-key is on disk (master.key.next); the server start rolls it back"
			return rec, nil
		}
		if err := os.Remove(next); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return rec, err
		}
		if p, err := RetiredPath(dataDir, masterID); err == nil {
			same, cerr := sameFile(p, master)
			if cerr == nil && same {
				_ = os.Remove(p) // the copy step 6 made of the still-current key
			}
		}
		return rec, syncDir(filepath.Dir(master))
	case haveNext && haveMeta && metaID == nextID:
		// Row 3: the transaction committed; finish the rename.
		rec := Recovery{Row: 3, OldID: masterID, NewID: nextID, Note: "an interrupted master key re-key was finished (the database already uses the new key)"}
		if !apply {
			rec.Note = "a master key re-key committed but its last rename did not run; the server start finishes it"
			return rec, nil
		}
		if haveMaster {
			p, err := RetiredPath(dataDir, masterID)
			if err != nil {
				return rec, err
			}
			if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
				if err := copyKey(master, p); err != nil {
					return rec, err
				}
			} else if same, cerr := sameFile(p, master); cerr != nil || !same {
				return rec, fmt.Errorf("%w: retired/%s.key exists with other content", ErrKeyFilesMismatch, masterID)
			}
		}
		if err := os.Rename(next, master); err != nil {
			return rec, err
		}
		return rec, syncDir(filepath.Dir(master))
	case haveNext:
		return Recovery{}, ErrKeyFilesMismatch
	case haveMeta && (!haveMaster || metaID != masterID):
		if ids, _ := ListRetired(dataDir); slices.Contains(ids, metaID) {
			return Recovery{Row: 5, Retired: metaID, Note: fmt.Sprintf("this database is sealed with retired key %s; run `serverdock admin rekey-master --resume` to re-seal it with the current key", metaID)}, nil
		}
		return Recovery{Row: 6}, nil
	case !haveMeta:
		return Recovery{Row: 1}, nil
	}
	return Recovery{Row: 6}, nil
}

func sameFile(a, b string) (bool, error) {
	x, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	y, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(x, y), nil
}

// copyKey copies a key file to dst (0600, fsync, directory fsync) in a 0700 directory.
func copyKey(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	defer clear(b)
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return writeKeyFile(dst, b)
}

func writeKeyFile(path string, key []byte) error { return datadir.WriteAtomic(path, key, 0o600) }
