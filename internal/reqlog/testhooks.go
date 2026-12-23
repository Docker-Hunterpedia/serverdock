//go:build testhooks

package reqlog

import "os"

// StallWrites makes every write of the store wait for release, as a hung disk does.
func (s *Store) StallWrites(release <-chan struct{}) {
	s.write = func(f *os.File, b []byte) (int, error) { <-release; return f.Write(b) }
}
