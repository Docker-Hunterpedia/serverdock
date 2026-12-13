// Package installscript holds the installer that `serverdock servers install` sends to a remote
// host: the release's own stamped install.sh (plan 0032 D3). The release build writes it into
// data/install.sh before `go build` (build/release-inner.sh), from the committed public keys and
// the floor, so the bytes are the ones `make release-install-script` writes to dist/install.sh.
// A development build embeds none (the file is not committed), and the install command refuses
// to run without it: a script with its stamp places unfilled trusts no key.
package installscript

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
)

// all: keeps the placeholder .gitkeep that makes the directory embeddable on a checkout
// where install.sh is not there.
//
//go:embed all:data
var data embed.FS

// ErrUnstamped says the build holds no stamped installer.
var ErrUnstamped = errors.New("this build's installer is not stamped with release keys; use a release binary")

// Stamped reports whether script is a release installer: not empty and with no @@ stamp place
// left (build/install.sh's places are @@FLOOR@@, @@KEY_CURRENT@@ and @@KEY_NEXT@@).
func Stamped(script []byte) bool {
	return len(script) > 0 && !bytes.Contains(script, []byte("@@"))
}

// Script returns the embedded installer, or ErrUnstamped.
func Script() ([]byte, error) { return scriptFrom(data) }

func scriptFrom(fsys embed.FS) ([]byte, error) {
	b, err := fsys.ReadFile("data/install.sh")
	if err != nil || !Stamped(b) {
		return nil, ErrUnstamped
	}
	return b, nil
}

// SHA256 is the hex SHA-256 of the script, the value stage B of the install checks.
func SHA256(script []byte) string {
	sum := sha256.Sum256(script)
	return hex.EncodeToString(sum[:])
}
