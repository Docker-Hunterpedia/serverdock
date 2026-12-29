// Package front is the one word of DATA/front (plan 0056 D2): whether this machine holds
// ports 80 and 443 itself, or runs as a guest beside another panel that holds them. It is a
// fact about the machine, so it is a file and not a row of the database: a restored state
// must not change it. The file is therefore not in the state archive.
package front

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// Mode is what the file says.
type Mode string

// The modes. No file means Front: every install made before guests existed.
const (
	Front Mode = "front" // the panel on :443, port 80 redirects and answers certificate checks
	Guest Mode = "guest" // the panel on :8443, port 80 not opened, no certificate is asked for
)

// Name is the file's name inside DATA.
const Name = "front"

// Limit is more than any word the file may hold.
const Limit = 64

// GuestPanelPort is the panel's port on a guest. There is no other choice.
const GuestPanelPort = 8443

// Parse reads the file's content. ok is false for anything that is not one of the two words
// (with or without the newline at the end); the mode is then Front.
func Parse(b []byte) (m Mode, ok bool) {
	switch Mode(strings.TrimSuffix(string(b), "\n")) {
	case Guest:
		return Guest, true
	case Front:
		return Front, true
	}
	return Front, false
}

// ErrOdd is a file that holds neither word, or is not a plain file.
var ErrOdd = errors.New("DATA/front does not hold \"guest\" or \"front\"; it counts as \"front\"")

// Read reads dir/front. A missing file is Front with no error. Anything odd is Front with an
// error for the log.
func Read(dir string) (Mode, error) {
	p := filepath.Join(dir, Name)
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return Front, nil
	}
	if err != nil {
		return Front, err
	}
	if !fi.Mode().IsRegular() { // a link, a pipe, a folder: never opened
		return Front, ErrOdd
	}
	f, err := os.Open(p)
	if err != nil {
		return Front, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, Limit+1))
	if err != nil {
		return Front, err
	}
	m, ok := Parse(b)
	if !ok {
		return Front, ErrOdd
	}
	return m, nil
}

// Write stores the mode: write, sync, rename, sync the folder.
func Write(dir string, m Mode) error {
	if m != Guest && m != Front {
		return errors.New("front: unknown mode")
	}
	return datadir.WriteAtomic(filepath.Join(dir, Name), []byte(string(m)+"\n"), 0o600)
}
