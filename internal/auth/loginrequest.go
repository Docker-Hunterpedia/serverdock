package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The console's requests to a running server (plan 0055 D10): `admin reset-login` cannot
// take the data lock beside it, so it leaves a 0600 file under DATA/run.

// LoginResetDir is where, under DATA, the requests are left.
const LoginResetDir = "run/login-reset"

// RequestFile is one request's file.
type RequestFile struct{ Path string }

// Waiting reports whether the request has not been dealt with.
func (f RequestFile) Waiting() bool {
	_, err := os.Lstat(f.Path)
	return err == nil
}

// renameLoginRequest is a variable so that a test can look at the file before it has its name.
var renameLoginRequest = os.Rename

// WriteLoginRequest leaves the request: a new 0600 file with a random name, never through a
// link. It is written under a name the server skips and then renamed, so half a request is
// never read.
func WriteLoginRequest(data string, in LoginResetArgs) (RequestFile, error) {
	var f RequestFile
	dir := filepath.Join(data, LoginResetDir)
	for _, d := range []string{filepath.Dir(dir), dir} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return f, err
		}
	}
	b, err := json.Marshal(in)
	if err != nil {
		return f, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return f, err
	}
	name := hex.EncodeToString(id[:])
	tmp, err := os.OpenFile(filepath.Join(dir, "."+name), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return f, err
	}
	_, werr := tmp.Write(b)
	err = errors.Join(werr, tmp.Close())
	if err == nil {
		err = renameLoginRequest(tmp.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return f, err
	}
	f.Path = filepath.Join(dir, name)
	return f, nil
}

// maxLoginRequests bounds what one look reads.
const maxLoginRequests = 16

// LoginApplier carries out the waiting requests. A running server has ONE, shared by every
// trigger: a reset attempt, the 10-minute look and the start.
type LoginApplier struct {
	Data string
	Auth *Store
	// Run carries one request out (the audited action).
	Run func(ctx context.Context, in LoginResetArgs) error
	// Closed says that writes are closed: an update trial, whose rollback would undo a
	// reset whose file is gone.
	Closed func() bool
	Now    func() time.Time
	Log    *slog.Logger

	// mu: one trigger at a time, so that a reset attempt which arrives while a request is
	// being applied waits for the commit instead of finding no code.
	mu   sync.Mutex
	last time.Time
}

// Apply carries out what is waiting.
func (a *LoginApplier) Apply(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.apply(ctx)
}

// ApplyThrottled is Apply at most once a second, for a request anybody can send.
func (a *LoginApplier) ApplyThrottled(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if since := a.Now().Sub(a.last); since >= 0 && since < time.Second {
		return
	}
	a.apply(ctx)
}

// Retry is for a code that was not found. When a waiting request carries this very code,
// which proves that the caller holds it, it is applied again without the throttle: the
// apply before may have failed for a moment. It reports whether the request still waits.
func (a *LoginApplier) Retry(ctx context.Context, code string) (waiting bool) {
	hash := hex.EncodeToString(hashSecret(strings.TrimSpace(code)))
	a.mu.Lock()
	defer a.mu.Unlock()
	holds := func() bool {
		return slices.ContainsFunc(a.newest(), func(w waitingRequest) bool { return w.in.CodeHash == hash })
	}
	if !holds() {
		return false
	}
	a.apply(ctx)
	return holds()
}

// openLoginRequest is a variable so that a test can make the opening fail.
var openLoginRequest = os.OpenFile

type waitingRequest struct {
	path string
	in   LoginResetArgs
}

func (a *LoginApplier) apply(ctx context.Context) {
	if a.Closed != nil && a.Closed() {
		return
	}
	a.last = a.Now()
	ctx = context.WithoutCancel(ctx) // a browser that goes away must not stop a reset half way
	for _, w := range a.newest() {
		done, err := a.Auth.LoginResetApplied(ctx, w.in.CodeHash)
		if err == nil && !done {
			err = a.Run(ctx, w.in)
		}
		// Read, commit, then remove: while the file is there, the command says "not done yet".
		if err != nil && !errors.Is(err, ErrResetRefused) {
			// The audit of the outcome can fail after the commit.
			if applied, aerr := a.Auth.LoginResetApplied(ctx, w.in.CodeHash); aerr != nil || !applied {
				a.Log.Error("login reset: not done yet; it is tried again within the hour of the request", "username", w.in.Username, "err", err.Error())
				continue
			}
		}
		if err != nil {
			a.Log.Error("login reset: a request failed", "username", w.in.Username, "err", err.Error())
		}
		a.remove(w.path)
	}
}

func (a *LoginApplier) remove(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.Log.Error("login reset: a request file could not be removed", "err", err.Error())
	}
}

// drop removes a request that will never be carried out, and says why. Never the hash.
func (a *LoginApplier) drop(path, why string) {
	a.Log.Warn("login reset: request removed", "reason", why)
	a.remove(path)
}

// newest is the newest usable request of each person. Everything else under the names the
// command makes is deleted: older ones, those out of their hour and what is not a request.
// A file that cannot be read stays for the next look.
func (a *LoginApplier) newest() []waitingRequest {
	dir := filepath.Join(a.Data, LoginResetDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			a.Log.Warn("login reset: the requests cannot be read", "err", err.Error())
		}
		return nil
	}
	var out []waitingRequest
	n := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue // still being written
		}
		if n++; n > maxLoginRequests {
			break
		}
		w := waitingRequest{path: filepath.Join(dir, e.Name())}
		w.in, err = readLoginRequest(w.path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, errNotARequest):
			a.drop(w.path, "not a request of this user")
			continue
		case err != nil:
			a.Log.Error("login reset: a request cannot be read; it is tried again", "err", err.Error())
			continue
		}
		asked, now := time.Unix(0, w.in.RequestedAt), a.Now()
		if !now.Before(asked.Add(ResetCodeTTL)) || asked.After(now.Add(resetSkew)) {
			a.drop(w.path, "older than an hour, or dated in the future")
			continue
		}
		i := slices.IndexFunc(out, func(o waitingRequest) bool { return strings.EqualFold(o.in.Username, w.in.Username) })
		switch {
		case i < 0:
			out = append(out, w)
		case out[i].in.RequestedAt < w.in.RequestedAt:
			a.drop(out[i].path, "a newer one of the same person")
			out[i] = w
		default:
			a.drop(w.path, "a newer one of the same person")
		}
	}
	return out
}

// errNotARequest marks a file that was looked at and is not a request.
var errNotARequest = errors.New("auth: not a reset request")

// readLoginRequest takes only a regular file of this user that nobody else can write, never
// through a link, strictly decoded. An error other than errNotARequest says nothing about
// the file.
func readLoginRequest(path string) (LoginResetArgs, error) {
	var in LoginResetArgs
	f, err := openLoginRequest(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) {
		return in, errNotARequest // a link or a socket
	}
	if err != nil {
		return in, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return in, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return in, errNotARequest
	}
	if sys, ok := info.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != os.Geteuid() {
		return in, errNotARequest
	}
	b, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return in, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&in) != nil || d.More() || in.Validate() != nil {
		return in, errNotARequest
	}
	return in, nil
}
