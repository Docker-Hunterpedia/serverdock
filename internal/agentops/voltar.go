package agentops

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"strings"
)

// The tar of a volume is data from a container, and from B7 on from a server that may be hostile.
// VolumeTar is the only way it is read (plan 0042): it refuses what a volume copy never holds and
// enforces the limits on logical bytes, on bytes received and on entries.

// Limits of one volume.
const (
	MaxVolumeBytes   = 100 << 30
	MaxVolumeEntries = 5_000_000
	maxTarName       = 4096
	// entryOverhead is what one entry may add to the bytes received: its header, an extended
	// header with its data, and padding.
	entryOverhead = 4 * 512
	tarSlack      = 1 << 20
)

// Errors of a VolumeTar.
var (
	ErrTarRefused   = errors.New("agentops: the volume's archive holds an entry that is refused")
	ErrTarTooLarge  = errors.New("agentops: the volume is over a size limit")
	ErrTarTruncated = errors.New("agentops: the volume's archive is cut off before its end mark")
)

// TarOptions tunes a VolumeTar; a zero limit is the volume's limit.
type TarOptions struct {
	MaxBytes   int64
	MaxEntries int64
	// SkipDevices leaves out device entries and counts them (the agent, reading from Docker);
	// otherwise a device is refused (the panel, and a restore).
	SkipDevices bool
}

// VolumeTar reads the tar of a volume.
type VolumeTar struct {
	tr                      *tar.Reader
	in                      *limitedCounter
	o                       TarOptions
	entries, bytes, skipped int64
	err                     error
}

type limitedCounter struct {
	r        io.Reader
	n, limit int64
	zeros    int64 // how many of the last bytes read are zero
}

func (c *limitedCounter) Read(p []byte) (int, error) {
	if c.n > c.limit {
		return 0, ErrTarTooLarge
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	i := n
	for i > 0 && p[i-1] == 0 {
		i--
	}
	if i > 0 {
		c.zeros = 0
	}
	c.zeros += int64(n - i)
	return n, err
}

// NewVolumeTar reads a volume's tar from r.
func NewVolumeTar(r io.Reader, o TarOptions) *VolumeTar {
	if o.MaxBytes <= 0 || o.MaxBytes > MaxVolumeBytes {
		o.MaxBytes = MaxVolumeBytes
	}
	if o.MaxEntries <= 0 || o.MaxEntries > MaxVolumeEntries {
		o.MaxEntries = MaxVolumeEntries
	}
	in := &limitedCounter{r: r, limit: o.MaxBytes + o.MaxEntries*entryOverhead + tarSlack}
	return &VolumeTar{tr: tar.NewReader(in), in: in, o: o}
}

// Entries, Bytes (logical) and Skipped count what was read so far.
func (v *VolumeTar) Entries() int64 { return v.entries }
func (v *VolumeTar) Bytes() int64   { return v.bytes }
func (v *VolumeTar) Skipped() int64 { return v.skipped }

// Read reads the current entry's content.
func (v *VolumeTar) Read(p []byte) (int, error) {
	if v.err != nil && v.err != io.EOF {
		return 0, v.err
	}
	n, err := v.tr.Read(p)
	if err != nil && err != io.EOF {
		err = tarErr(err)
	}
	return n, err
}

// Next returns the next entry. io.EOF means the end mark was read; a stream that just stops is
// ErrTarTruncated. After any other error nothing more is returned.
func (v *VolumeTar) Next() (*tar.Header, error) {
	for v.err == nil {
		h, err := v.next()
		if err != nil {
			v.err = err
		} else if h != nil {
			return h, nil
		}
	}
	return nil, v.err
}

// next returns a nil header and no error for a skipped entry.
func (v *VolumeTar) next() (*tar.Header, error) {
	// Read the current entry out first: what Next then consumes is at most 511 bytes of
	// padding and the next headers, or the end mark.
	if _, err := io.Copy(io.Discard, v.tr); err != nil {
		return nil, tarErr(err)
	}
	before := v.in.n
	h, err := v.tr.Next()
	if errors.Is(err, io.EOF) {
		// Go's reader also accepts a stream with no end mark, or with half of one. The end
		// mark is two blocks of 512 zero bytes: they must have been read here, and a long-name
		// header just before the cut must not count as them.
		if v.in.n-before < 1024 || v.in.zeros < 1024 {
			return nil, ErrTarTruncated
		}
		return nil, io.EOF
	}
	if err != nil {
		return nil, tarErr(err)
	}
	if v.entries+v.skipped >= v.o.MaxEntries {
		return nil, ErrTarTooLarge
	}
	refused := func(why string) (*tar.Header, error) { return nil, fmt.Errorf("%w: %s", ErrTarRefused, why) }
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return refused("a sparse entry")
		}
	}
	if !insideRoot(h.Name) {
		return refused("a name outside the volume")
	}
	switch h.Typeflag {
	case tar.TypeReg:
		if h.Size < 0 || h.Size > v.o.MaxBytes-v.bytes {
			return nil, ErrTarTooLarge
		}
		v.bytes += h.Size
	case tar.TypeDir, tar.TypeFifo:
	case tar.TypeSymlink: // the target stays as it is
		if h.Linkname == "" || len(h.Linkname) > maxTarName || strings.IndexByte(h.Linkname, 0) >= 0 {
			return refused("a symlink target")
		}
	case tar.TypeLink:
		if !insideRoot(h.Linkname) {
			return refused("a hard link to outside the volume")
		}
	case tar.TypeChar, tar.TypeBlock:
		if !v.o.SkipDevices {
			return refused("a device")
		}
		v.skipped++
		return nil, nil
	default:
		return refused("an entry of an unknown or sparse type")
	}
	v.entries++
	return h, nil
}

func tarErr(err error) error {
	switch {
	case errors.Is(err, ErrTarTooLarge):
		return ErrTarTooLarge
	case errors.Is(err, io.ErrUnexpectedEOF):
		return ErrTarTruncated
	}
	return err
}

// insideRoot reports whether a name is relative and has no ".." element.
func insideRoot(name string) bool {
	if name == "" || len(name) > maxTarName || name[0] == '/' || strings.IndexByte(name, 0) >= 0 {
		return false
	}
	for e := range strings.SplitSeq(name, "/") {
		if e == ".." {
			return false
		}
	}
	return true
}
