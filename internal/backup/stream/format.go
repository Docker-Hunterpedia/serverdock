// Package stream is the agent side of a database backup (plan 0008, ADR 0015): the
// encrypted backup format, a small S3 client and the multipart writer. It has no
// dependency on the control plane, so the agent op handlers can use it. Nothing here
// runs at package load.
package stream

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Format version 1:
//
//	"SDBK" | 0x01 | u16 len | wrapped data key (secretbox, sealed by the control plane)
//	chunk*: u32 len | AES-256-GCM(chunk plaintext)
//
// Each chunk's nonce is 4 zero bytes then the big-endian chunk counter (from 0), and
// its additional data is SHA-256(header) | counter | last flag (1 for the final chunk,
// else 0). The final chunk may be empty. So a truncated stream (no final chunk), a
// reordered, repeated or dropped chunk, a chunk from another backup (another header
// digest) and any flipped bit are all refused.
const (
	Magic       = "SDBK"
	Version     = 1
	ChunkSize   = 1 << 20
	maxWrapped  = 1024
	tagSize     = 16
	maxChunkLen = ChunkSize + tagSize
)

// Errors.
var (
	ErrFormat    = errors.New("backup: not a ServerDock backup or an unsupported version")
	ErrTampered  = errors.New("backup: the backup is damaged or was changed (a chunk failed authentication)")
	ErrTruncated = errors.New("backup: the backup is incomplete (it ends before its last chunk)")
)

func header(wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 || len(wrapped) > maxWrapped {
		return nil, errors.New("backup: the wrapped key has a bad size")
	}
	h := make([]byte, 0, 7+len(wrapped))
	h = append(h, Magic...)
	h = append(h, Version)
	h = binary.BigEndian.AppendUint16(h, uint16(len(wrapped)))
	return append(h, wrapped...), nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != 32 {
		return nil, errors.New("backup: the data key must be 32 bytes")
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func nonceAAD(digest []byte, n uint64, last bool) (nonce, aad []byte) {
	nonce = make([]byte, 12)
	binary.BigEndian.PutUint64(nonce[4:], n)
	aad = make([]byte, 0, 41)
	aad = append(aad, digest...)
	aad = binary.BigEndian.AppendUint64(aad, n)
	if last {
		aad = append(aad, 1)
	} else {
		aad = append(aad, 0)
	}
	return nonce, aad
}

// Writer encrypts a stream into the format. Close writes the final chunk; a stream
// that is not closed is not a valid backup.
type Writer struct {
	w      io.Writer
	aead   cipher.AEAD
	digest []byte
	buf    []byte
	n      uint64
	closed bool
	err    error
}

// NewWriter writes the header to w and returns the chunk writer. key is the raw data
// key; wrapped is the same key sealed by the master key, stored in the header.
func NewWriter(w io.Writer, key, wrapped []byte) (*Writer, error) {
	h, err := header(wrapped)
	if err != nil {
		return nil, err
	}
	a, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(h); err != nil {
		return nil, err
	}
	d := sha256.Sum256(h)
	return &Writer{w: w, aead: a, digest: d[:], buf: make([]byte, 0, ChunkSize)}, nil
}

// Write implements io.Writer.
func (w *Writer) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.closed {
		return 0, errors.New("backup: write after close")
	}
	total := len(p)
	for len(p) > 0 {
		room := ChunkSize - len(w.buf)
		take := min(room, len(p))
		w.buf = append(w.buf, p[:take]...)
		p = p[take:]
		if len(w.buf) == ChunkSize {
			if err := w.flush(false); err != nil {
				return total - len(p), err
			}
		}
	}
	return total, nil
}

func (w *Writer) flush(last bool) error {
	nonce, aad := nonceAAD(w.digest, w.n, last)
	ct := w.aead.Seal(nil, nonce, w.buf, aad)
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := w.w.Write(l[:]); err != nil {
		w.err = err
		return err
	}
	if _, err := w.w.Write(ct); err != nil {
		w.err = err
		return err
	}
	w.n++
	w.buf = w.buf[:0]
	return nil
}

// Close writes the final chunk (possibly empty).
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if w.closed {
		return nil
	}
	w.closed = true
	return w.flush(true)
}

// ReadHeader reads the header and returns the wrapped key, so the caller can unwrap
// it before decrypting. The returned reader continues after the header.
func ReadHeader(r io.Reader) (wrapped []byte, rest *bufio.Reader, digest []byte, err error) {
	br := bufio.NewReaderSize(r, 64<<10)
	var fixed [7]byte
	if _, err := io.ReadFull(br, fixed[:]); err != nil {
		return nil, nil, nil, ErrFormat
	}
	if string(fixed[:4]) != Magic || fixed[4] != Version {
		return nil, nil, nil, ErrFormat
	}
	n := int(binary.BigEndian.Uint16(fixed[5:]))
	if n == 0 || n > maxWrapped {
		return nil, nil, nil, ErrFormat
	}
	wrapped = make([]byte, n)
	if _, err := io.ReadFull(br, wrapped); err != nil {
		return nil, nil, nil, ErrFormat
	}
	d := sha256.Sum256(append(fixed[:], wrapped...))
	return wrapped, br, d[:], nil
}

// Reader decrypts chunks after ReadHeader. Read returns ErrTampered or ErrTruncated
// rather than EOF when the stream is not a complete, authentic backup, and never
// returns plaintext from a chunk that failed authentication.
type Reader struct {
	r      io.Reader
	aead   cipher.AEAD
	digest []byte
	n      uint64
	buf    []byte
	done   bool
	err    error
}

// NewReader returns the chunk reader for the stream after the header.
func NewReader(rest io.Reader, key, digest []byte) (*Reader, error) {
	a, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	return &Reader{r: rest, aead: a, digest: digest}, nil
}

// Read implements io.Reader.
func (r *Reader) Read(p []byte) (int, error) {
	for len(r.buf) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		if r.done {
			return 0, io.EOF
		}
		r.err = r.next()
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

func (r *Reader) next() error {
	var l [4]byte
	if _, err := io.ReadFull(r.r, l[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	n := binary.BigEndian.Uint32(l[:])
	if n < tagSize || n > maxChunkLen {
		return ErrTampered
	}
	ct := make([]byte, n)
	if _, err := io.ReadFull(r.r, ct); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrTruncated
		}
		return err
	}
	// Try as a middle chunk, then as the last; only a full chunk can be a middle one.
	for _, last := range []bool{false, true} {
		if !last && int(n) != maxChunkLen {
			continue
		}
		nonce, aad := nonceAAD(r.digest, r.n, last)
		pt, err := r.aead.Open(nil, nonce, ct, aad)
		if err != nil {
			continue
		}
		r.n++
		r.buf = pt
		if last {
			// Nothing may follow the final chunk.
			var one [1]byte
			if k, _ := io.ReadFull(r.r, one[:]); k != 0 {
				r.buf = nil
				return ErrTampered
			}
			r.done = true
		}
		return nil
	}
	return ErrTampered
}

// Describe is a short text for logs, never key material.
func Describe(wrapped []byte) string {
	return fmt.Sprintf("backup v%d, %d-byte wrapped key", Version, len(wrapped))
}
