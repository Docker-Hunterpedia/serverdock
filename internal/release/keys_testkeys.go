//go:build releasetestkeys

package release

import (
	"encoding/pem"
	"os"
)

// maxTestKeysSize bounds the key file: two PEM public keys are far smaller.
const maxTestKeysSize = 16 << 10

// TestKeysEnv names a file that holds one or two PEM public keys (current, then next).
// It is read only by a binary built with -tags releasetestkeys, which tests build to
// run the real commands against throwaway keys. A release build has no such code
// (TestReleaseBuildEmbedsOnlyProductionKeyIDs).
const TestKeysEnv = "SERVERDOCK_RELEASE_TEST_KEYS"

// defaultTestKeysFile is read when the variable is not set. The install end-to-end job
// (plan 0009 step 11, .github/workflows/install-e2e.yml) needs it: `serverdock upgrade` starts the new
// program with a fixed environment (PATH and LC_ALL only), so the variable cannot reach it, and neither can
// it reach a program that root starts through sudo and the wrapper. A build without the releasetestkeys
// tag has neither this path nor the variable. A var, so a test of this file can point it elsewhere.
//
// The file is read with ReadRootOwnedFile (no symbolic link, a regular file owned by root and not writable by
// group or others), and so is a path named by the variable when the process runs as root: a root process never
// takes its trust from a file anyone else could have written. A process that is not root (the unit tests) reads
// the variable's path as before.
var defaultTestKeysFile = "/etc/serverdock-e2e/test-keys.pem"

func testKeyOverride() (*KeySet, bool) {
	path := os.Getenv(TestKeysEnv)
	fromEnv := path != ""
	if !fromEnv {
		path = defaultTestKeysFile
		if _, err := os.Stat(path); err != nil {
			return nil, false // no file: the committed keys, as before
		}
	}
	var b []byte
	var err error
	if fromEnv && os.Geteuid() != 0 {
		b, err = os.ReadFile(path)
	} else {
		b, err = ReadRootOwnedFile(path, maxTestKeysSize)
	}
	if err != nil {
		return &KeySet{}, true // unreadable or not trustworthy: no keys, so everything fails
	}
	var blocks [][]byte
	for len(blocks) < 2 {
		blk, rest := pem.Decode(b)
		if blk == nil {
			break
		}
		blocks = append(blocks, pem.EncodeToMemory(blk))
		b = rest
	}
	cur, next := []byte(PlaceholderMarker), []byte(PlaceholderMarker)
	if len(blocks) > 0 {
		cur = blocks[0]
	}
	if len(blocks) > 1 {
		next = blocks[1]
	}
	ks, err := NewKeySet(cur, next)
	if err != nil {
		return &KeySet{}, true
	}
	return ks, true
}
