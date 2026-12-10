package main

import (
	"errors"
	"io/fs"
	"syscall"

	"github.com/Docker-Hunterpedia/serverdock/internal/store"
)

// exitConfig is EX_CONFIG: the server refused to start for a reason a restart
// cannot fix (plan 0009 D7). The unit says RestartPreventExitStatus=78, so
// systemd does not loop on it. Every other failure to start exits 1 and may be
// retried. Trial and rollback exits of the later self-update never use 78.
const exitConfig = 78

// startRefusal marks a start refused for a deterministic reason: a bad flag, a bad
// token file, a refused data directory, or the migration cap.
type startRefusal struct{ err error }

func (e *startRefusal) Error() string { return e.err.Error() }
func (e *startRefusal) Unwrap() error { return e.err }

// refuse wraps err as a deterministic refusal (exit 78).
func refuse(err error) error {
	if err == nil {
		return nil
	}
	return &startRefusal{err: err}
}

// refuseUnlessIO is refuse for a check that reads or writes files: an answer about
// the content (wrong owner or mode, not a directory, a bad token) is a refusal,
// but an I/O error (EIO, ENOSPC, a missing DATA at boot because its mount is not up
// yet) may pass on its own, so it stays an ordinary failure (exit 1, systemd may
// retry). Permission and type errors do not pass by themselves and stay refusals.
func refuseUnlessIO(err error) error {
	var errno syscall.Errno
	var pe *fs.PathError
	if err == nil || !(errors.As(err, &pe) || errors.As(err, &errno)) {
		return refuse(err)
	}
	if errors.As(err, &errno) {
		switch errno {
		case syscall.EACCES, syscall.EPERM, syscall.ENOTDIR, syscall.EISDIR, syscall.ELOOP, syscall.ENAMETOOLONG:
			return refuse(err)
		}
	}
	return err
}

// errRestartForRollback ends a start that rolled an update back (or finished an
// interrupted rollback): systemd restarts the service into the previous binary. Its
// status is 75, never 78 (plan 0009 hand-off).
var errRestartForRollback = errors.New("update rolled back; restarting into the previous version")

// serverExitCode is the exit status for an error returned by runServer: 78 for a
// refusal (this package's or the store's), 1 for anything else, 0 for none.
func serverExitCode(err error) int {
	var r *startRefusal
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errRestartForRollback):
		return exitRollback
	case errors.As(err, &r), store.IsRefusal(err):
		return exitConfig
	}
	return 1
}
