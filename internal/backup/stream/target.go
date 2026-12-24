package stream

import (
	"context"
	"io"
)

// Target is a place backups are kept: S3, a folder on this server, or SFTP (plan 0042). The
// backup format, encryption, read-back and retention sit above it.
type Target interface {
	// NewUpload starts an object. It exists only after Close; Abort drops it.
	NewUpload(ctx context.Context, key string) (ObjectWriter, error)
	// GetObject streams an object and says its size (-1: not known). The caller closes it.
	GetObject(ctx context.Context, key string) (io.ReadCloser, int64, error)
	// DeleteObject removes an object; a missing one is not an error.
	DeleteObject(ctx context.Context, key string) error
	// HeadObject has three answers: it exists (true), it is gone (false), or it could not be
	// told (an error). Only the second marks a copy as gone.
	HeadObject(ctx context.Context, key string) (bool, error)
	// AbortIncomplete removes what uploads of key left unfinished and says how many.
	AbortIncomplete(ctx context.Context, key string) (int, error)
	// Close releases the connection.
	Close()
}

// ObjectWriter writes one object.
type ObjectWriter interface {
	io.WriteCloser
	Abort()
}

var (
	_ Target       = (*S3)(nil)
	_ ObjectWriter = (*Upload)(nil)
)
