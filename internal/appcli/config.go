// Package appcli is `serverdock app`: ServerDock's command line for apps (plan 0038). It is a
// client of the REST API with an API token, from any computer. It never opens the data
// directory of a server.
package appcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// profile is the stored sign-in: one panel, and the token that is for it alone.
type profile struct {
	URL   string `json:"url"`   // https://host[:port], nothing after it
	Pin   string `json:"pin"`   // sha256:<hex> of the panel's own certificate; "" for one the system trusts
	Token string `json:"token"` // never printed
}

const maxConfig = 16 << 10

var errNotSignedIn = errors.New("you are not signed in to a panel: run `serverdock app login https://your-panel`")

// panelURL checks an address and reduces it to https://host[:port]: what a token is bound to.
func panelURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	switch {
	case err != nil || u.Host == "" || u.Hostname() == "":
		return "", errors.New("the panel's address must look like https://panel.example.com or https://203.0.113.7:8443")
	case u.Scheme != "https":
		return "", errors.New("the panel's address must start with https:// (a token is never sent over plain http)")
	case u.User != nil:
		return "", errors.New("the panel's address can't hold a user name or a password")
	case (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "":
		return "", errors.New("give only the panel's address, without a path")
	}
	return "https://" + strings.ToLower(u.Host), nil
}

func (p profile) check() error {
	if u, err := panelURL(p.URL); err != nil || u != p.URL {
		return errors.New("its address is not valid")
	}
	if p.Pin != "" {
		if _, err := pki.ParseFingerprint(p.Pin); err != nil {
			return errors.New("its certificate fingerprint is not valid")
		}
	}
	if !strings.HasPrefix(p.Token, "sd_") || strings.ContainsAny(p.Token, " \t\r\n") {
		return errors.New("its token is not valid")
	}
	return nil
}

// private refuses a file or directory that is not the user's own or that others can use.
func private(path string, fi fs.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s can be used by others: run chmod go-rwx %s", path, path)
	}
	return nil
}

// loadProfile reads the stored sign-in; errNotSignedIn when there is none.
func loadProfile(path string) (profile, error) {
	var p profile
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return p, errNotSignedIn
	case errors.Is(err, syscall.ELOOP):
		return p, fmt.Errorf("%s is a link, which is not used for a token: remove it and sign in again", path)
	case err != nil:
		return p, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return p, err
	}
	if !fi.Mode().IsRegular() {
		return p, fmt.Errorf("%s is not a file", path)
	}
	if err := private(path, fi); err != nil {
		return p, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxConfig))
	if err != nil {
		return p, err
	}
	if json.Unmarshal(b, &p) != nil { // never quoted: it holds the token
		return p, fmt.Errorf("%s can't be read: sign in again", path)
	}
	if err := p.check(); err != nil {
		return profile{}, fmt.Errorf("%s can't be used (%w): sign in again", path, err)
	}
	return p, nil
}

// saveProfile writes the sign-in, whole or not at all, for this user only.
func saveProfile(path string, p profile) error {
	if err := p.check(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	di, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !di.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if err := private(dir, di); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a plain file, so the token is not written there", path)
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cli-*") // made with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // nothing is there after the rename
	_, werr := f.Write(append(b, '\n'))
	if err := errors.Join(werr, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
