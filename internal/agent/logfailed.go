package agent

import (
	"bytes"
	"io"
	"strings"
)

// LogFailedLine is what an agent writes into a log stream when Docker's stream broke.
const LogFailedLine = "serverdock-agent: log stream failed"

// An agent that is not up to date writes it right after what came, also after the unfinished
// start of a line. That half can hold half a secret, which no redaction recognises.

// CutLogFailure takes LogFailedLine off the end of a line. half is the unfinished text in
// front of it, "" when the line is the agent's alone.
func CutLogFailure(line string) (half string, failed bool) {
	return strings.CutSuffix(line, LogFailedLine)
}

// logFailureHold is how much of one line WithoutHalfLine holds back. Every reader drops or
// cuts a longer line.
const logFailureHold = 1 << 20

// WithoutHalfLine reads a log that is not followed and leaves out the unfinished text the
// agent's LogFailedLine was joined to: only the agent's line is given. An app that prints
// those words is left alone, unless they end its very last line.
func WithoutHalfLine(r io.Reader) io.Reader { return &halfLineReader{r: r} }

type halfLineReader struct {
	r   io.Reader
	buf []byte
	// Of buf: ready bytes can be given; no line break was found before scanned.
	ready, scanned int
	err            error
}

func (h *halfLineReader) Read(p []byte) (int, error) {
	for {
		if h.ready > 0 {
			n := copy(p, h.buf[:h.ready])
			h.buf = h.buf[n:]
			h.ready -= n
			h.scanned -= n
			return n, nil
		}
		if h.err != nil {
			return 0, h.err
		}
		if cap(h.buf)-len(h.buf) < 4<<10 {
			h.buf = append(make([]byte, 0, max(2*len(h.buf), 32<<10)), h.buf...)
		}
		n, err := h.r.Read(h.buf[len(h.buf):cap(h.buf)])
		h.buf, h.err = h.buf[:len(h.buf)+n], err
		h.judge()
	}
}

// judge finds how much of buf can be given. A line that ends with the agent's words waits
// until something follows it, and so does a line that has not ended.
func (h *halfLineReader) judge() {
	start := h.ready
	for {
		i := bytes.IndexByte(h.buf[h.scanned:], '\n')
		if i < 0 {
			h.scanned = len(h.buf)
			break
		}
		end := h.scanned + i + 1
		if end == len(h.buf) && joined(h.buf[start:end]) {
			break
		}
		start, h.ready, h.scanned = end, end, end
	}
	if h.err != nil {
		if joined(h.buf[h.ready:]) {
			h.buf = append(h.buf[:h.ready], LogFailedLine+"\n"...)
		}
		h.ready, h.scanned = len(h.buf), len(h.buf)
	} else if len(h.buf)-h.ready > logFailureHold {
		h.ready, h.scanned = len(h.buf), len(h.buf)
	}
}

// joined says that the line has other text before the agent's words.
func joined(line []byte) bool {
	text := bytes.TrimRight(line, "\r\n")
	return len(text) > len(LogFailedLine) && bytes.HasSuffix(text, []byte(LogFailedLine))
}
