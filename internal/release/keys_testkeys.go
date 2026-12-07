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

func testKeyOverride() (*KeySet, bool) {
	path := os.Getenv(TestKeysEnv)
	if path == "" {
		return nil, false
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
