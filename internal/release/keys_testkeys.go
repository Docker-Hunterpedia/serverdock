//go:build releasetestkeys

package release

import (
	"encoding/pem"
	"os"
)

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
var defaultTestKeysFile = "/etc/serverdock-e2e/test-keys.pem"

func testKeyOverride() (*KeySet, bool) {
	path := os.Getenv(TestKeysEnv)
	if path == "" {
		path = defaultTestKeysFile
		if _, err := os.Stat(path); err != nil {
			return nil, false // no file: the committed keys, as before
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return &KeySet{}, true // unreadable: no keys, so everything fails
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
