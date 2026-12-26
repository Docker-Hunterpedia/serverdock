// Package targets holds the backup targets that need more than S3 (plan 0042): a folder on
// this server and SFTP, and opens whichever kind an op names. Only the server uses it: the
// slim agent does not link it.
package targets

import (
	"errors"
	"path"
	"regexp"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agentops"
	"github.com/Docker-Hunterpedia/serverdock/internal/backup/stream"
	"sync"
)

// Env is what opening a target needs from the server.
type Env struct {
	// Dial is the outbound rule of S3 targets, used for S3 and SFTP.
	Dial func(allowPrivate bool) stream.DialFunc
	// CheckDir judges a local target's folder before each use. Nil refuses local targets.
	CheckDir func(dir string) error
}

// Open returns the target t names. It connects to nothing yet.
func Open(t agentops.TargetArgs, env Env) (stream.Target, error) {
	if err := t.Check(); err != nil {
		return nil, err
	}
	switch t.Kind {
	case agentops.TargetLocal:
		if env.CheckDir == nil {
			return nil, errors.New("local backup targets are not available here")
		}
		return NewLocal(t.Local.Dir, t.Local.Marker, env.CheckDir), nil
	case agentops.TargetSFTP:
		if env.Dial == nil {
			return nil, errors.New("SFTP targets are not available here")
		}
		return NewSFTP(*t.SFTP, env.Dial(t.SFTP.AllowPrivate))
	default:
		if env.Dial == nil {
			return nil, errors.New("backups to S3 are not available on this server")
		}
		c := t.S3.Get()
		s, err := stream.NewS3(stream.S3Config{Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, AccessKey: c.AccessKey, SecretKey: c.SecretKey, PathStyle: c.PathStyle, AllowHTTP: c.AllowHTTP}, env.Dial(c.AllowPrivate))
		if err != nil {
			return nil, err // never a typed nil in the interface
		}
		return s, nil
	}
}

var keyRe = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,511}$`)
})

// checkKey keeps a folder or SFTP target to the names ServerDock writes, so that it never
// reads, overwrites or deletes anything else: copies below "serverdock/", state archives
// below "serverdock-state/" and the test object.
func checkKey(key string) error {
	ours := strings.HasPrefix(key, "serverdock/") || strings.HasPrefix(key, "serverdock-state/") ||
		strings.HasPrefix(key, "serverdock-test-") && !strings.Contains(key, "/")
	if !ours || !keyRe().MatchString(key) || path.Clean(key) != key || strings.Contains(key, "..") {
		return errors.New("that is not the name of a ServerDock copy")
	}
	return nil
}
