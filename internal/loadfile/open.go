// Package loadfile reads the files of "Load data" (plan 0057): what format a dump is, whether
// it is whole, and what of it must not reach the program that loads it. The file is a
// stranger's: nothing of its content is ever put in an error, and names taken from it are
// checked before they are used.
//
// The checks of SQL text are for honest dumps. They are not what keeps a harmful one in its
// place: that is the program's user, its restricted mode, and the database beside (D2, D3).
package loadfile

import (
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
)

// Limits of what comes out of a gzip.
var (
	MaxUnpacked int64 = 100 << 30
	maxRatio    int64 = 200
	ratioAfter  int64 = 64 << 20
)

// Refused is why a file is not taken.
type Refused struct{ Msg string }

func (r *Refused) Error() string { return r.Msg }

func refuse(format string, a ...any) error { return &Refused{fmt.Sprintf(format, a...)} }

// ErrBomb is a gzip that unpacks to far more than it says.
var ErrBomb = &Refused{"the file unpacks to more than 100 GB, or to more than 200 times its size"}

type countIn struct {
	r io.Reader
	n int64
}

func (c *countIn) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type bomb struct {
	r   io.Reader
	in  *countIn
	out int64
}

func (b *bomb) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.out += int64(n)
	if b.out > MaxUnpacked || b.out > ratioAfter && b.out > maxRatio*b.in.n {
		return 0, ErrBomb
	}
	if err != nil && !errors.Is(err, io.EOF) {
		var ref *Refused
		if !errors.As(err, &ref) {
			err = &Refused{"the compressed file is cut or damaged"}
		}
	}
	return n, err
}

// Stream is an opened file.
type Stream struct {
	*bufio.Reader
	Gzip bool
	f    *os.File
}

// Close closes the file.
func (s *Stream) Close() error { return s.f.Close() }

// Open opens path, taking the gzip around it away, with the limits above.
func Open(path string) (*Stream, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	s, err := unwrap(f)
	if err != nil {
		f.Close()
		return nil, err
	}
	s.f = f
	return s, nil
}

func unwrap(r io.Reader) (*Stream, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	head, err := br.Peek(2)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(head) < 2 || head[0] != 0x1f || head[1] != 0x8b {
		return &Stream{Reader: br}, nil
	}
	in := &countIn{r: br}
	// bufio again, so that gzip does not read past what the ratio counts.
	gz, err := gzip.NewReader(bufio.NewReader(in))
	if err != nil {
		return nil, refuse("the compressed file is cut or damaged")
	}
	return &Stream{Reader: bufio.NewReaderSize(&bomb{r: gz, in: in}, 64<<10), Gzip: true}, nil
}
