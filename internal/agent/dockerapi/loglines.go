package dockerapi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Docker gives a line longer than 16 KiB in parts, and a line of the other stream can stand
// between two of them. Demux would put it inside the long line, whose second half then reads
// as a line of its own: a secret across the cut would be two halves that no redactor knows.
// demuxLog keeps the parts of one line together. Every other frame passes as it comes.

// logPart is the size of a part: a frame of at least this without a line end goes on.
const logPart = 16 << 10

// demuxLog is Demux for a container's log.
func demuxLog(dst io.Writer, src io.Reader) error {
	d := logDemux{dst: dst, first: -1}
	err := d.read(src)
	if ferr := d.end(); err == nil {
		err = ferr
	}
	return err
}

type logDemux struct {
	dst   io.Writer
	part  [3][]byte // a long line so far, by stream
	cut   [3]bool   // the rest of a line that was too long is dropped
	seen  bool      // a frame has been read
	first int       // the stream whose long line began the output, -1 for none
	held  []byte    // lines that came behind that one and wait for it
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
		if got, err := io.ReadFull(src, buf[:n]); err != nil {
			// What came of the frame is given, as Demux gives it.
			if werr := d.frame(int(hdr[0]), buf[:got]); werr != nil {
				return werr
			}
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
	ends := len(p) > 0 && p[len(p)-1] == '\n'
	goesOn := !ends && len(p) >= logPart
	begins := !d.seen
	d.seen = true
	switch {
	case d.cut[s]:
		d.cut[s] = goesOn
		return nil
	case d.part[s] == nil && !goesOn:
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
	case len(d.part[s]) >= maxWindowLine:
		// Readers drop a line over 64 KiB as a whole: its start is enough to say so.
		line := append(d.part[s][:maxWindowLine], '\n')
		d.part[s], d.cut[s] = nil, true
		return d.give(s, line)
	}
	return nil
}

// give writes a whole line of stream s. The first line of the output stays first: readers
// leave it out, as it can be the second half of a longer one.
func (d *logDemux) give(s int, line []byte) error {
	if d.first >= 0 && s != d.first {
		if d.held = append(d.held, line...); len(d.held) <= maxWindowLine {
			return nil
		}
		// Too much waits: the first line ends here.
		s, line = d.first, append(d.part[d.first], '\n')
		d.part[s], d.cut[s] = nil, true
	}
	if _, err := d.dst.Write(line); err != nil {
		return err
	}
	if s != d.first {
		return nil
	}
	d.first = -1
	held := d.held
	d.held = nil
	_, err := d.dst.Write(held)
	return err
}

// end writes a long line that had no end. Only one can be last, without a line end, which is
// how a reader knows it is unfinished; another stream's is left out.
func (d *logDemux) end() error {
	if d.first >= 0 && d.part[d.first] != nil {
		s := d.first
		line := d.part[s]
		d.part[s] = nil
		if len(d.held) > 0 {
			line = append(line, '\n')
		}
		if err := d.give(s, line); err != nil {
			return err
		}
	}
	for _, part := range d.part {
		if part != nil {
			_, err := d.dst.Write(part)
			return err
		}
	}
	return nil
}
