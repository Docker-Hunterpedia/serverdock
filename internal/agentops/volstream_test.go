package agentops

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestFramesRoundTripAndLeaveWhatFollows(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789"), 20000) // three frames and a bit
	var w bytes.Buffer
	fw := NewFrameWriter(&w)
	if n, err := fw.Write(data); err != nil || n != len(data) {
		t.Fatal(n, err)
	}
	if n, err := fw.Write(nil); n != 0 || err != nil {
		t.Fatal(n, err) // an empty write is not the end frame
	}
	if err := fw.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write([]byte("x")); err == nil {
		t.Fatal("a write after Close")
	}
	w.WriteString("result line\n")
	fr := NewFrameReader(&w)
	got, err := io.ReadAll(fr)
	if err != nil || !bytes.Equal(got, data) || fr.Received() != int64(len(data)) {
		t.Fatal(len(got), err)
	}
	if w.String() != "result line\n" {
		t.Fatalf("over-read: %q left", w.String())
	}
}

func TestFrameOfFourGigabytesTakesNoMemory(t *testing.T) {
	head := binary.BigEndian.AppendUint32(nil, 0xffffffff)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := NewFrameReader(bytes.NewReader(head)).Read(make([]byte, 1))
	runtime.ReadMemStats(&after)
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatal(err)
	}
	if after.TotalAlloc-before.TotalAlloc > 1<<20 {
		t.Fatalf("allocated %d bytes", after.TotalAlloc-before.TotalAlloc)
	}
	if _, err := NewFrameReader(bytes.NewReader(binary.BigEndian.AppendUint32(nil, MaxFrame+1))).Read(make([]byte, 1)); !errors.Is(err, ErrFrameTooLarge) {
		t.Fatal(err)
	}
}

func TestCutOffFramesAreNeverComplete(t *testing.T) {
	var w bytes.Buffer
	fw := NewFrameWriter(&w)
	_, _ = fw.Write([]byte("hello"))
	_ = fw.Close()
	full := w.Bytes()
	for n := 0; n < len(full); n++ {
		if _, err := io.ReadAll(NewFrameReader(bytes.NewReader(full[:n]))); !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("cut at %d: %v", n, err)
		}
	}
}

func FuzzFrameReader(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0})
	f.Add([]byte{0, 0, 0, 1, 'a', 0, 0, 0, 0})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0, 1, 0, 0, 'a'})
	f.Fuzz(func(t *testing.T, b []byte) {
		fr := NewFrameReader(bytes.NewReader(b))
		got, err := io.ReadAll(fr)
		if len(got) > len(b) || cap(fr.buf) > MaxFrame {
			t.Fatalf("%d bytes from %d", len(got), len(b))
		}
		if err == nil {
			var w bytes.Buffer
			fw := NewFrameWriter(&w)
			_, _ = fw.Write(got)
			_ = fw.Close()
			again, err := io.ReadAll(NewFrameReader(&w))
			if err != nil || !bytes.Equal(again, got) {
				t.Fatal("round trip", err)
			}
		}
	})
}

func tarOf(t testing.TB, entries ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range entries {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := w.Write(make([]byte, h.Size)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func readTar(b []byte, o TarOptions) (*VolumeTar, error) {
	v := NewVolumeTar(bytes.NewReader(b), o)
	for {
		if _, err := v.Next(); err != nil {
			if err == io.EOF {
				return v, nil
			}
			return v, err
		}
		if _, err := io.Copy(io.Discard, v); err != nil {
			return v, err
		}
	}
}

func reg(name string, size int64) tar.Header {
	return tar.Header{Name: name, Typeflag: tar.TypeReg, Size: size, Mode: 0o644}
}

func TestVolumeTarAcceptsWhatAVolumeHolds(t *testing.T) {
	b := tarOf(t, tar.Header{Name: "./", Typeflag: tar.TypeDir}, reg("a/long"+strings.Repeat("x", 200), 700),
		tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"},
		tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "a/b"},
		tar.Header{Name: "p", Typeflag: tar.TypeFifo}, reg("zeros", 4096))
	v, err := readTar(b, TarOptions{})
	if err != nil || v.Entries() != 6 || v.Bytes() != 4796 || v.Skipped() != 0 {
		t.Fatal(err, v.Entries(), v.Bytes())
	}
}

func TestVolumeTarNeedsTheEndMark(t *testing.T) {
	full := tarOf(t, reg("zeros", 4096))
	// header 512 + 4096 data + 1024 end mark.
	for n, ok := range map[int]bool{512 + 4096: false, 512 + 4096 + 512: false, 512 + 4096 + 1024: true, 100: false, 1024: false, 0: false} {
		_, err := readTar(full[:n], TarOptions{})
		if (err == nil) != ok {
			t.Errorf("%d bytes: %v", n, err)
		}
		if !ok && !errors.Is(err, ErrTarTruncated) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	if _, err := readTar(tarOf(t), TarOptions{}); err != nil {
		t.Error("an empty volume:", err)
	}
}

// sparseTar is a PAX 1.0 sparse entry of a logical exabyte, which Go's writer cannot write.
func sparseTar(t testing.TB) []byte {
	t.Helper()
	b := tarOf(t, tar.Header{Name: "PaxHeaders/s", Typeflag: tar.TypeReg, Size: 0})
	rec := ""
	for _, r := range []string{"GNU.sparse.major=1", "GNU.sparse.minor=0", "GNU.sparse.name=s", "GNU.sparse.realsize=1152921504606846976"} {
		n := len(r) + 3
		if n > 9 {
			n++
		}
		rec += strconv.Itoa(n) + " " + r + "\n"
	}
	h := bytes.Clone(b[:512])
	h[156] = tar.TypeXHeader
	copy(h[124:136], []byte("00000000000\x00"))
	copy(h[124:], []byte(octal(len(rec))))
	checksum(h)
	out := append(h, rec...)
	out = append(out, make([]byte, 512-len(rec)%512)...)
	data := append([]byte("0\n"), make([]byte, 510)...) // an empty sparse map
	f := tarOf(t, tar.Header{Name: "s", Typeflag: tar.TypeReg, Size: int64(len(data))})
	out = append(out, f[:512]...)
	out = append(out, data...)
	return append(out, make([]byte, 1024)...)
}

func octal(n int) string {
	s := ""
	for i := 0; i < 11; i++ {
		s = string(rune('0'+n&7)) + s
		n >>= 3
	}
	return s + "\x00"
}

func checksum(h []byte) {
	copy(h[148:156], "        ")
	sum := 0
	for _, c := range h {
		sum += int(c)
	}
	copy(h[148:156], []byte(octal(sum)[5:11]+"\x00 "))
}

func TestVolumeTarRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		tar  []byte
		o    TarOptions
		want error
	}{
		"absolute":        {tarOf(t, reg("/etc/x", 1)), TarOptions{}, ErrTarRefused},
		"dot dot":         {tarOf(t, reg("a/../../x", 1)), TarOptions{}, ErrTarRefused},
		"hard link out":   {tarOf(t, tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "../x"}), TarOptions{}, ErrTarRefused},
		"hard link abs":   {tarOf(t, tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "/x"}), TarOptions{}, ErrTarRefused},
		"a device":        {tarOf(t, tar.Header{Name: "d", Typeflag: tar.TypeChar}), TarOptions{}, ErrTarRefused},
		"sparse":          {sparseTar(t), TarOptions{}, ErrTarRefused},
		"too many bytes":  {tarOf(t, reg("a", 600), reg("b", 600)), TarOptions{MaxBytes: 1000}, ErrTarTooLarge},
		"too many files":  {tarOf(t, reg("a", 0), reg("b", 0)), TarOptions{MaxEntries: 1}, ErrTarTooLarge},
		"devices counted": {tarOf(t, tar.Header{Name: "a", Typeflag: tar.TypeChar}, tar.Header{Name: "b", Typeflag: tar.TypeBlock}), TarOptions{MaxEntries: 1, SkipDevices: true}, ErrTarTooLarge},
	} {
		if _, err := readTar(c.tar, c.o); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	v, err := readTar(tarOf(t, tar.Header{Name: "d", Typeflag: tar.TypeChar}, reg("a", 1)), TarOptions{SkipDevices: true})
	if err != nil || v.Skipped() != 1 || v.Entries() != 1 {
		t.Error("skip:", err)
	}
}

func FuzzVolumeTar(f *testing.F) {
	f.Add(tarOf(f, reg("a", 3), tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "a"}))
	f.Add(tarOf(f, tar.Header{Name: "d/", Typeflag: tar.TypeDir}, tar.Header{Name: "c", Typeflag: tar.TypeChar}))
	f.Add(sparseTar(f))
	f.Add(make([]byte, 1024))
	f.Fuzz(func(t *testing.T, b []byte) {
		v := NewVolumeTar(bytes.NewReader(b), TarOptions{MaxBytes: 1 << 20, MaxEntries: 100, SkipDevices: true})
		for {
			h, err := v.Next()
			if err != nil {
				return
			}
			if !insideRoot(h.Name) || v.Bytes() > 1<<20 || v.Entries() > 100 {
				t.Fatalf("%q %d %d", h.Name, v.Bytes(), v.Entries())
			}
			if n, _ := io.Copy(io.Discard, v); n > 1<<20 {
				t.Fatal("content over the limit", n)
			}
		}
	})
}

// A long-name header (PAX or GNU) ends in zero padding; a cut right after it is not the end mark.
func TestVolumeTarRefusesACutAfterALongNameHeader(t *testing.T) {
	long := reg(strings.Repeat("n", 200), 0)
	for name, format := range map[string]tar.Format{"pax": tar.FormatPAX, "gnu": tar.FormatGNU} {
		var b bytes.Buffer
		w := tar.NewWriter(&b)
		first := reg("a", 0)
		first.Format, long.Format = format, format
		for _, h := range []*tar.Header{&first, &long} {
			if err := w.WriteHeader(h); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		// "a" is one block; the long-name header and its data are one each.
		cut := b.Bytes()[:512+1024]
		if _, err := readTar(cut, TarOptions{}); !errors.Is(err, ErrTarTruncated) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := readTar(b.Bytes(), TarOptions{}); err != nil {
			t.Errorf("%s whole: %v", name, err)
		}
	}
}
