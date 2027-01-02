package agentops

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"regexp"
	"sync"
)

// A MySQL dump made by a server with transaction ids (MySQL 9 has them on) says in its head
// which ids the server has seen: SET @@GLOBAL.GTID_PURGED=... A server that has seen them
// refuses that, so such a copy could not be loaded back into the database it came from. The
// statement is left out as the dump is streamed; the server's own history stays as it is.
// Copies made now do not hold it (--set-gtid-purged=OFF).

var (
	gtidStatement = []byte("SET @@GLOBAL.GTID_PURGED=")
	// The head of a dump ends at the first line that begins a database, or a table of a dump
	// of one database. Only the head is looked at, so the same words in a row, a view or a
	// routine stay.
	gtidHeadEnds = [][]byte{[]byte("CREATE "), []byte("USE "), []byte("-- Current Database"), []byte("-- Table structure"), []byte("DROP "), []byte("INSERT ")}
	// The statement as mysqldump writes it, line by line: the ids in one quoted string. A
	// line of any other form is not it, and everything then passes on as it is.
	gtidFirst = sync.OnceValue(func() *regexp.Regexp {
		return regexp.MustCompile(`^SET @@GLOBAL\.GTID_PURGED=(/\*!\d+ '\+'\*/ )?'[0-9A-Za-z_:, -]*(';)?\r?\n?$`)
	})
	gtidNext = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9A-Za-z_:, -]*(';)?\r?\n?$`) })
)

// gtidMax is more than the ids of thousands of servers take.
const gtidMax = 1 << 20

// WithoutGTIDPurged is r without that statement in the head of the dump, and only the whole
// statement: what is not one passes on as it is. It ends as r ends, also with r's error.
func WithoutGTIDPurged(r io.Reader) io.Reader {
	return &gtidFilter{br: bufio.NewReaderSize(r, 64<<10), atStart: true}
}

type gtidFilter struct {
	br      *bufio.Reader
	out     []byte // read and not yet given
	err     error  // r's end, kept
	atStart bool   // the next part begins a line
	held    []byte // the statement so far, not yet given or left out
	line    int    // where the statement's unfinished line begins in held
	body    bool   // the head is over: everything passes
	dropped int    // lines left out so far
}

func (f *gtidFilter) Read(p []byte) (int, error) {
	for len(f.out) == 0 {
		if f.err != nil {
			return 0, f.err
		}
		if f.body {
			n, err := f.br.Read(p)
			f.err = err
			return n, err
		}
		// A line, or the part of a long one that fits the buffer.
		part, err := f.br.ReadSlice('\n')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			f.err = err
		}
		if len(part) > 0 {
			f.take(part)
		}
		if f.err != nil && f.held != nil {
			// The end came inside the statement. A last line without a line end can finish it.
			if f.line < len(f.held) {
				f.endLine()
			}
			if f.held != nil {
				f.pass()
			}
		}
	}
	n := copy(p, f.out)
	f.out = f.out[n:]
	return n, nil
}

func (f *gtidFilter) take(part []byte) {
	begins := f.atStart
	f.atStart = part[len(part)-1] == '\n'
	if f.held == nil {
		if begins && bytes.HasPrefix(part, gtidStatement) {
			f.held, f.line = []byte{}, 0
		} else {
			for _, end := range gtidHeadEnds {
				f.body = f.body || begins && bytes.HasPrefix(part, end)
			}
			// Valid until the next read of br, which is after it is given.
			f.out = part
			return
		}
	}
	f.held = append(f.held, part...)
	switch {
	case len(f.held) > gtidMax:
		f.pass()
	case f.atStart:
		f.endLine()
	}
}

// endLine looks at the statement's line that just ended: the statement goes on, is complete
// and is left out, or is not the one expected.
func (f *gtidFilter) endLine() {
	form := gtidNext()
	if f.line == 0 {
		form = gtidFirst()
	}
	line := f.held[f.line:]
	switch {
	case !form.Match(line):
		f.pass()
	case bytes.HasSuffix(bytes.TrimRight(line, "\r\n"), []byte("';")):
		f.dropped += bytes.Count(f.held, []byte("\n"))
		f.held = nil
	default:
		f.line = len(f.held)
	}
}

// pass gives what was held, unchanged, and looks no further.
func (f *gtidFilter) pass() {
	f.out, f.held, f.body = f.held, nil, true
}
