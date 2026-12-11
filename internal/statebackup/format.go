package statebackup

import (
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"time"
)

// The archive file:
//
//	magic (8 bytes) | header length (uint32 BE) | header (JSON) | chunk*
//	chunk = ciphertext length (uint32 BE) | AES-256-GCM ciphertext
//
//	magic (8 bytes) | header length (uint32 BE) | header (JSON) | chunk* | tag (32 bytes)
//
// Each chunk's additional data is SHA-256(magic | length | header) followed by one
// byte: 1 for the last chunk, 0 otherwise. So the header cannot be edited, chunks
// cannot be reordered (the nonce counts them) and the file cannot be cut short (the
// last chunk is marked). The key and nonce prefix come from HKDF-SHA256 over the
// X25519 shared secret, salted with both public keys.
//
// The AEAD alone proves only that the archive was made for the public key, which is
// not secret: anyone holding it could write a valid archive. The tag proves the
// archive was made by the holder of the MAC key (derived from the passphrase at setup
// and kept sealed by the server): HMAC-SHA256(MAC key, magic | length | header |
// SHA-256(ciphertext of chunk 0) | SHA-256(chunk 1) | ...). Restore derives the MAC
// key from the passphrase and checks the tag over the whole file before it writes
// anything (M1).

const (
	magic        = "SDSTATE\x01"
	maxHeader    = 4 << 10
	chunkSize    = 64 << 10
	hkdfInfo     = "serverdock state archive v1"
	headerFormat = 1
	macSize      = sha256.Size
)

// ErrNotAuthentic is returned for an archive whose tag does not match the MAC key
// derived from the passphrase: it was not made by this server (it may be forged with
// the public key), or its tag was changed.
var ErrNotAuthentic = errors.New("statebackup: the archive's authentication tag does not match the passphrase; it was not made by this server or was changed")

// newMAC starts the archive tag over the header bytes.
func newMAC(key, headerBytes []byte) hash.Hash {
	m := hmac.New(sha256.New, key)
	m.Write(headerBytes)
	return m
}

// Header is the archive's clear-text header. It holds nothing secret: the key
// derivation parameters and salt, the archive key's public half, the ephemeral
// public key, and the time it was made.
type Header struct {
	Format    int       `json:"format"`
	KDF       KDF       `json:"kdf"`
	StaticPub []byte    `json:"static_pub"`
	EphPub    []byte    `json:"eph_pub"`
	Chunk     int       `json:"chunk"`
	Created   time.Time `json:"created"`
}

func (h Header) check() error {
	if h.Format != headerFormat {
		return fmt.Errorf("statebackup: unknown archive format %d", h.Format)
	}
	if err := h.KDF.Check(); err != nil {
		return err
	}
	if h.Chunk != chunkSize {
		return fmt.Errorf("statebackup: unsupported chunk size %d", h.Chunk)
	}
	if _, err := ecdh.X25519().NewPublicKey(h.StaticPub); err != nil {
		return errors.New("statebackup: the archive's key is malformed")
	}
	if _, err := ecdh.X25519().NewPublicKey(h.EphPub); err != nil {
		return errors.New("statebackup: the archive's ephemeral key is malformed")
	}
	return nil
}

// sealer holds the per-archive key. It exists only while an archive is written and
// verified (the server cannot decrypt an archive later: it keeps no private key).
type sealer struct {
	aead   cipher.AEAD
	prefix [4]byte
	ad     [sha256.Size]byte
}

func newSealer(shared, ephPub, staticPub, headerBytes []byte) (*sealer, error) {
	salt := append(append([]byte{}, ephPub...), staticPub...)
	okm, err := hkdf.Key(sha256.New, shared, salt, hkdfInfo, 36)
	if err != nil {
		return nil, err
	}
	defer clear(okm)
	block, err := aes.NewCipher(okm[:32])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	s := &sealer{aead: aead, ad: sha256.Sum256(headerBytes)}
	copy(s.prefix[:], okm[32:36])
	return s, nil
}

func (s *sealer) nonce(n uint64) []byte {
	var b [12]byte
	copy(b[:4], s.prefix[:])
	binary.BigEndian.PutUint64(b[4:], n)
	return b[:]
}

func (s *sealer) aad(final bool) []byte {
	b := make([]byte, 0, len(s.ad)+1)
	b = append(b, s.ad[:]...)
	if final {
		return append(b, 1)
	}
	return append(b, 0)
}

// headerBytes encodes magic | length | header JSON.
func encodeHeader(h Header) ([]byte, error) {
	j, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	if len(j) > maxHeader {
		return nil, errors.New("statebackup: header too large")
	}
	out := make([]byte, 0, len(magic)+4+len(j))
	out = append(out, magic...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(j)))
	return append(out, j...), nil
}

// ReadHeader reads and checks the clear-text header, refusing out-of-bounds key
// parameters before anything is derived. It returns the header and its exact bytes.
func ReadHeader(r io.Reader) (Header, []byte, error) {
	var pre [len(magic) + 4]byte
	if _, err := io.ReadFull(r, pre[:]); err != nil {
		return Header{}, nil, errors.New("statebackup: not a ServerDock state archive (too short)")
	}
	if string(pre[:len(magic)]) != magic {
		return Header{}, nil, errors.New("statebackup: not a ServerDock state archive (wrong magic)")
	}
	n := binary.BigEndian.Uint32(pre[len(magic):])
	if n == 0 || n > maxHeader {
		return Header{}, nil, errors.New("statebackup: the archive header has an impossible length")
	}
	j := make([]byte, n)
	if _, err := io.ReadFull(r, j); err != nil {
		return Header{}, nil, errors.New("statebackup: the archive header is cut short")
	}
	var h Header
	dec := json.NewDecoder(bytesReader(j))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return Header{}, nil, fmt.Errorf("statebackup: the archive header is not valid: %v", err)
	}
	if err := h.check(); err != nil {
		return Header{}, nil, err
	}
	return h, append(pre[:], j...), nil
}

// encWriter encrypts a plaintext stream into chunks. Close writes the final chunk.
type encWriter struct {
	w      io.Writer
	s      *sealer
	mac    hash.Hash // newMAC
	buf    []byte
	n      uint64
	closed bool
}

func (e *encWriter) Write(p []byte) (int, error) {
	total := len(p)
	for len(p) > 0 {
		if len(e.buf) == chunkSize {
			// A full buffer is written only when more data follows, so the last chunk
			// is always the one Close writes with the final flag.
			if err := e.flush(false); err != nil {
				return 0, err
			}
		}
		k := min(chunkSize-len(e.buf), len(p))
		e.buf = append(e.buf, p[:k]...)
		p = p[k:]
	}
	return total, nil
}

func (e *encWriter) flush(final bool) error {
	ct := e.s.aead.Seal(nil, e.s.nonce(e.n), e.buf, e.s.aad(final))
	e.n++
	sum := sha256.Sum256(ct)
	e.mac.Write(sum[:])
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	if _, err := e.w.Write(ct); err != nil {
		return err
	}
	e.buf = e.buf[:0]
	return nil
}

func (e *encWriter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	if err := e.flush(true); err != nil {
		return err
	}
	_, err := e.w.Write(e.mac.Sum(nil))
	return err
}

// ErrCorrupt is returned for an archive whose chunks do not authenticate: changed,
// cut short, or made for another key.
var ErrCorrupt = errors.New("statebackup: the archive is damaged or was changed (a chunk did not authenticate)")

// decReader decrypts the chunk stream, authenticating every chunk; it fails with
// ErrCorrupt when the stream ends without the final chunk or anything but the tag
// follows it, and with ErrNotAuthentic when the tag does not match. The tag is known
// only at the end: a caller that must not act on unchecked bytes reads the stream to
// its end first (Extract).
type decReader struct {
	r      *bufio.Reader
	s      *sealer
	mac    hash.Hash // newMAC
	macKey []byte    // kept for a second read (Extract)
	buf    []byte
	n      uint64
	final  bool
	err    error
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.final {
			// Only the tag may follow the final chunk.
			var tag [macSize]byte
			if _, err := io.ReadFull(d.r, tag[:]); err != nil {
				d.err = ErrCorrupt
				return 0, d.err
			}
			if _, err := d.r.ReadByte(); err != io.EOF {
				d.err = ErrCorrupt
				return 0, d.err
			}
			if !hmac.Equal(tag[:], d.mac.Sum(nil)) {
				d.err = ErrNotAuthentic
				return 0, d.err
			}
			d.err = io.EOF
			return 0, io.EOF
		}
		d.err = d.next()
	}
	k := copy(p, d.buf)
	d.buf = d.buf[k:]
	return k, nil
}

func (d *decReader) next() error {
	var l [4]byte
	if _, err := io.ReadFull(d.r, l[:]); err != nil {
		return ErrCorrupt // the stream ended before the final chunk
	}
	n := binary.BigEndian.Uint32(l[:])
	if n < uint32(d.s.aead.Overhead()) || n > chunkSize+uint32(d.s.aead.Overhead()) {
		return ErrCorrupt
	}
	ct := make([]byte, n)
	if _, err := io.ReadFull(d.r, ct); err != nil {
		return ErrCorrupt
	}
	sum := sha256.Sum256(ct)
	d.mac.Write(sum[:])
	// A chunk is tried as non-final, then as final: the flag is part of what is authenticated.
	if pt, err := d.s.aead.Open(ct[:0:0], d.s.nonce(d.n), ct, d.s.aad(false)); err == nil {
		d.buf, d.n = pt, d.n+1
		return nil
	}
	pt, err := d.s.aead.Open(ct[:0:0], d.s.nonce(d.n), ct, d.s.aad(true))
	if err != nil {
		return ErrCorrupt
	}
	d.buf, d.n, d.final = pt, d.n+1, true
	return nil
}

// newEphemeral makes the per-archive key and the shared secret with pub.
func newEphemeral(pub []byte) (ephPub, shared []byte, err error) {
	static, err := ecdh.X25519().NewPublicKey(pub)
	if err != nil {
		return nil, nil, err
	}
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	shared, err = eph.ECDH(static)
	if err != nil {
		return nil, nil, err
	}
	return eph.PublicKey().Bytes(), shared, nil
}

// sealerFor rebuilds the per-archive key on the restore side from the private key.
func sealerFor(priv *ecdh.PrivateKey, h Header, headerBytes []byte) (*sealer, error) {
	eph, err := ecdh.X25519().NewPublicKey(h.EphPub)
	if err != nil {
		return nil, err
	}
	shared, err := priv.ECDH(eph)
	if err != nil {
		return nil, err
	}
	defer clear(shared)
	return newSealer(shared, h.EphPub, h.StaticPub, headerBytes)
}

// Decrypt reads an archive's header from r, unlocks it with the passphrase (refusing
// out-of-bounds parameters before deriving, and a wrong passphrase before decrypting)
// and returns a reader of the plaintext (a tar stream). Every chunk is authenticated
// as it is read, but the archive's tag only at the end of the stream: read it to its
// end (io.EOF) before trusting any of it, as Extract does.
func Decrypt(r io.Reader, passphrase string) (io.Reader, Header, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	d, h, _, err := openArchive(br, passphrase)
	return d, h, err
}

// openArchive reads the header from br and returns a decReader over the rest.
func openArchive(br *bufio.Reader, passphrase string) (*decReader, Header, []byte, error) {
	h, hb, err := ReadHeader(br)
	if err != nil {
		return nil, Header{}, nil, err
	}
	priv, macKey, err := unlock(passphrase, PublicKey{Format: 1, KDF: h.KDF, Pub: h.StaticPub})
	if err != nil {
		return nil, h, nil, err
	}
	s, err := sealerFor(priv, h, hb)
	if err != nil {
		return nil, h, nil, err
	}
	return &decReader{r: br, s: s, mac: newMAC(macKey, hb), macKey: macKey}, h, hb, nil
}

type byteReader struct {
	b []byte
}

func (r *byteReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}

func bytesReader(b []byte) io.Reader { return &byteReader{b: b} }
