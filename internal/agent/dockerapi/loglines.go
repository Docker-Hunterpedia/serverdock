package dockerapi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// Docker gives a line longer than 16 KiB in parts, and a line of the other stream can stand
// between two of them. Demux would put it inside the long line, whose second half then reads
// as a line of its own: a secret across the cut would be two halves that no redactor knows.
// demuxLog keeps the parts of one line together, up to maxWindowLine. What happens to a
// longer line depends on the read. One that ends is never cut: the line is written as it
// comes from there on, and the other stream's lines wait, as far as maxWindowLine holds
// them. One that follows can have a line that never ends, so nothing waits for it: it is
// cut, its rest is dropped, and the live reader shows only the start of a line that long.

// logPart is the size of a part: a frame of at least this without a line end goes on.
const logPart = 16 << 10

// stampLen is Docker's time in front of a line, with the space after it.
const stampLen = len("2006-01-02T15:04:05.000000000Z ")

// stamped says that line begins with Docker's time.
func stamped(line []byte) bool {
	if len(line) < stampLen || line[stampLen-1] != ' ' {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, string(line[:stampLen-1]))
	return err == nil
}

// demuxLog is Demux for a container's log.
func demuxLog(dst io.Writer, src io.Reader, follow bool) error {
	// A follow keeps no first line first: nothing may wait for a line that may not end.
	d := logDemux{dst: dst, follow: follow, seen: follow, first: -1, open: -1}
	err := d.read(src)
	if ferr := d.end(err != nil); err == nil {
		err = ferr
	}
	return err
}

type logDemux struct {
	dst    io.Writer
	follow bool
	part   [3][]byte // a long line so far, by stream
	cut    [3]bool   // the rest of a line that was too long is dropped (follow)
	seen   bool      // a frame has been read
	first  int       // the stream whose long line began the output and waits, -1 for none
	open   int       // the stream whose long line is being written as it comes, -1 for none
	held   []byte    // lines that came behind first or open and wait for it
	// last is a short frame without a line end, of stream lastOf: it is what a run printed
	// last, or the text before a read broke, so it is written only when more follows or
	// the output ends well.
	last   []byte
	lastOf int
}

func (d *logDemux) read(src io.Reader) error {
	var hdr [8]byte
	var buf []byte
	for {
		if _, err := io.ReadFull(src, hdr[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil // clean end at a frame boundary
			}
			return err
		}
		if hdr[0] > 2 {
			return fmt.Errorf("dockerapi: bad stream type %d", hdr[0])
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		if n > maxFrame {
			return fmt.Errorf("dockerapi: frame too large (%d)", n)
		}
		if cap(buf) < int(n) {
			buf = make([]byte, n)
		}
		if _, err := io.ReadFull(src, buf[:n]); err != nil {
			if errors.Is(err, io.EOF) {
				return io.ErrUnexpectedEOF
			}
			return err
		}
		if err := d.frame(int(hdr[0]), buf[:n]); err != nil {
			return err
		}
	}
}

func (d *logDemux) frame(s int, p []byte) error {
	if err := d.flushLast(); err != nil {
		return err
	}
	ends := len(p) > 0 && p[len(p)-1] == '\n'
	goesOn := !ends && len(p) >= logPart
	begins := !d.seen
	d.seen = true
	switch {
	case d.cut[s]:
		d.cut[s] = goesOn
		return nil
	case d.open == s:
		if _, err := d.dst.Write(p); err != nil || goesOn {
			return err
		}
		d.open = -1
		return d.release()
	case d.part[s] == nil && !goesOn:
		if !ends && len(p) > 0 {
			d.last, d.lastOf = append(d.last[:0], p...), s
			return nil
		}
		return d.give(s, p)
	}
	if begins {
		d.first = s
	}
	d.part[s] = append(d.part[s], p...)
	switch {
	case !goesOn:
		line := d.part[s]
		d.part[s] = nil
		return d.give(s, line)
	case len(d.part[s]) < maxWindowLine:
		return nil
	case d.follow:
		line := append(d.part[s][:maxWindowLine], '\n')
		d.part[s], d.cut[s] = nil, true
		return d.give(s, line)
	}
	line := d.part[s]
	d.part[s] = nil
	if d.open >= 0 {
		return d.give(s, line) // another line is being written: this one waits in pieces
	}
	if d.first == s {
		d.first = -1
	}
	if d.first < 0 {
		if _, err := d.dst.Write(line); err != nil {
			return err
		}
		d.open = s
		return nil
	}
	return d.give(s, line)
}

func (d *logDemux) flushLast() error {
	if len(d.last) == 0 {
		return nil
	}
	last := d.last
	d.last = d.last[:0]
	return d.give(d.lastOf, last)
}

// release writes the lines that waited.
func (d *logDemux) release() error {
	held := d.held
	d.held = nil
	if len(held) == 0 {
		return nil
	}
	_, err := d.dst.Write(held)
	return err
}

// give writes a line of stream s, or holds it while another stream's long line waits to be
// written first or is being written.
func (d *logDemux) give(s int, line []byte) error {
	owner := d.open
	if d.first >= 0 {
		owner = d.first
	}
	if owner >= 0 && s != owner {
		if d.held = append(d.held, line...); len(d.held) <= maxWindowLine {
			return nil
		}
		// Too much waits. The long line is written as far as it is, and goes on around
		// what is let through.
		if d.first >= 0 {
			start := d.part[d.first]
			d.open, d.part[d.first], d.first = d.first, nil, -1
			if _, err := d.dst.Write(start); err != nil {
				return err
			}
		}
		return d.release()
	}
	if _, err := d.dst.Write(line); err != nil {
		return err
	}
	// The first line stays first: readers leave it out, as it can be the second half of a
	// longer one.
	if s != d.first {
		return nil
	}
	d.first = -1
	return d.release()
}

// end writes what had no end. After a read that broke, nothing without a line end is
// written: whoever reads could not tell it from a whole line. Else only one can be last,
// without a line end, which is how a reader knows it is unfinished.
func (d *logDemux) end(broken bool) error {
	if broken {
		if d.open >= 0 {
			// Its start is out: end it, so that what the agent says next stands alone.
			if _, err := d.dst.Write([]byte("\n")); err != nil {
				return err
			}
		}
		return d.release()
	}
	if err := d.flushLast(); err != nil {
		return err
	}
	// A long line that has not ended can stop in the middle of a secret: no read gives it.
	var pending []byte
	for i, part := range d.part {
		if part != nil && (pending == nil || i == d.first) {
			pending = part
		}
	}
	d.part, d.first = [3][]byte{}, -1
	// A read with an end makes every line it keeps a whole one, and says what it left out.
	if l, ok := d.dst.(*lastLines); ok && (d.open >= 0 || pending != nil) {
		if d.open >= 0 {
			l.part = nil
		}
		l.open = true
		return d.release()
	}
	if d.open >= 0 {
		// Its start is out already.
		if len(d.held) == 0 {
			return nil
		}
		if _, err := d.dst.Write([]byte("\n")); err != nil {
			return err
		}
		return d.release()
	}
	complete := len(d.held) == 0 || d.held[len(d.held)-1] == '\n'
	if err := d.release(); err != nil {
		return err
	}
	// Docker's time alone, without a line end: the reader still learns of the line, and from when.
	if complete && stamped(pending) {
		_, err := d.dst.Write(pending[:stampLen])
		return err
	}
	return nil
}
