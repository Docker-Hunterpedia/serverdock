package checks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

const testGID = 990

var goodSHA = strings.Repeat("a", 64)

func goodUpdates() *HostUpdates {
	t0 := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	return &HostUpdates{Format: 1, Seq: 2,
		Run: &UpdateRun{Seq: 2, Kind: UpdateCheck, State: RunSucceeded, BootID: "11111111-2222-3333-4444-555555555555", StartedAt: t0, FinishedAt: t0.Add(time.Minute)},
		LastCheck: &CheckResult{At: t0, Pending: 2, Security: 1, ListSHA256: goodSHA,
			Packages: []PendingPackage{{Name: "libc6", From: "2.35-1", To: "2.35-2", Security: true}}},
		LastRefresh: t0}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// G1
func TestHostUpdatesDecodeStrict(t *testing.T) {
	good := mustJSON(t, goodUpdates())
	if _, err := DecodeHostUpdates(good); err != nil {
		t.Fatalf("good file refused: %v", err)
	}
	var m map[string]any
	_ = json.Unmarshal(good, &m)
	m["extra"] = 1
	withUnknown := mustJSON(t, m)
	mut := func(f func(h *HostUpdates)) []byte { h := goodUpdates(); f(h); return mustJSON(t, h) }
	cases := map[string][]byte{
		"unknown field":  withUnknown,
		"two documents":  append(append([]byte{}, good...), good...),
		"bad run kind":   mut(func(h *HostUpdates) { h.Run.Kind = "full-upgrade" }),
		"bad run state":  mut(func(h *HostUpdates) { h.Run.State = "done" }),
		"bad run reason": mut(func(h *HostUpdates) { h.Run.Reason = "because" }),
		"bad boot id":    mut(func(h *HostUpdates) { h.Run.BootID = "x" }),
		"missing time":   mut(func(h *HostUpdates) { h.Run.StartedAt = time.Time{} }),
		"ended no end":   mut(func(h *HostUpdates) { h.Run.FinishedAt = time.Time{} }),
		"bad refusal":    mut(func(h *HostUpdates) { h.LastRefusal = &Refusal{Kind: "check", Reason: "nope", At: time.Now()} }),
		"bad sha":        mut(func(h *HostUpdates) { h.LastCheck.ListSHA256 = "zz" }),
		"bad package":    mut(func(h *HostUpdates) { h.LastCheck.Packages[0].Name = "Bad Name" }),
		"security>pend":  mut(func(h *HostUpdates) { h.LastCheck.Security = 9 }),
		"format":         mut(func(h *HostUpdates) { h.Format = 2 }),
		"four reboots": mut(func(h *HostUpdates) {
			h.Reboots = make([]time.Time, 4)
			for i := range h.Reboots {
				h.Reboots[i] = time.Now()
			}
		}),
		"over 64 KiB":     append(bytes.Repeat([]byte(" "), MaxHostUpdatesStatus), good...),
		"bad tri":         mut(func(h *HostUpdates) { h.Run.RestartNeeded = "maybe" }),
		"run seq too big": mut(func(h *HostUpdates) { h.Run.Seq = 9 }),
	}
	for name, b := range cases {
		if _, err := DecodeHostUpdates(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func FuzzDecodeHostUpdates(f *testing.F) {
	b, _ := json.Marshal(goodUpdates())
	f.Add(b)
	f.Add([]byte(`{"format":1}`))
	f.Add([]byte(`{`))
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := DecodeHostUpdates(b)
		if err == nil && h.Validate() != nil {
			t.Fatal("a decoded file does not validate")
		}
	})
}

// G2 (reader)
func TestReadHostUpdatesOwnership(t *testing.T) {
	good, _ := json.Marshal(goodUpdates())
	build := func(dirUID, dirGID uint32, dirPerm fs.FileMode, uid, gid uint32, perm fs.FileMode) *memFS {
		return newMemFS().dir(HostUpdatesDir, dirPerm, dirUID, dirGID).file(HostUpdatesDir+"/status.json", string(good), perm, uid, gid)
	}
	if _, err := ReadHostUpdates(build(0, testGID, 0o750, 0, testGID, 0o640), HostUpdatesDir, testGID); err != nil {
		t.Fatalf("good: %v", err)
	}
	bad := map[string]*memFS{
		"file owner":     build(0, testGID, 0o750, 1000, testGID, 0o640),
		"file gid":       build(0, testGID, 0o750, 0, 5, 0o640),
		"file group-w":   build(0, testGID, 0o750, 0, testGID, 0o660),
		"file world-r":   build(0, testGID, 0o750, 0, testGID, 0o644),
		"dir owner":      build(1000, testGID, 0o750, 0, testGID, 0o640),
		"dir gid":        build(0, 5, 0o750, 0, testGID, 0o640),
		"dir 0755":       build(0, testGID, 0o755, 0, testGID, 0o640),
		"dir 0770":       build(0, testGID, 0o770, 0, testGID, 0o640),
		"file is a link": newMemFS().dir(HostUpdatesDir, 0o750, 0, testGID).link(HostUpdatesDir+"/status.json", "/etc/shadow"),
	}
	for name, m := range bad {
		if _, err := ReadHostUpdates(m, HostUpdatesDir, testGID); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ReadHostUpdates(newMemFS().dir(HostUpdatesDir, 0o750, 0, testGID), HostUpdatesDir, testGID); err != ErrNoHostUpdates {
		t.Errorf("a missing file is ErrNoHostUpdates, got %v", err)
	}
}

func TestReadHostUpdatesLogTail(t *testing.T) {
	long := strings.Repeat("0123456789abcdef\n", 8000) // 136 KB
	m := newMemFS().dir(HostUpdatesDir, 0o750, 0, testGID).file(HostUpdatesDir+"/log.txt", long, 0o640, 0, testGID)
	got, err := ReadHostUpdatesLog(m, HostUpdatesDir, testGID)
	if err != nil || !got.Cut || len(got.Text) > HostUpdatesLogTail {
		t.Fatalf("tail: err %v cut %v len %d", err, got.Cut, len(got.Text))
	}
	if !strings.HasPrefix(got.Text, "0123456789abcdef\n") {
		t.Errorf("the partial first line was not dropped: %q", got.Text[:30])
	}
	m = newMemFS().dir(HostUpdatesDir, 0o750, 0, testGID).file(HostUpdatesDir+"/log.txt", "ok\n\x1b[31mred\x1b[0m\n", 0o640, 0, testGID)
	got, _ = ReadHostUpdatesLog(m, HostUpdatesDir, testGID)
	if got.Text != "ok\nred\n" {
		t.Errorf("the reader does not trust the file: %q", got.Text)
	}
	m = newMemFS().dir(HostUpdatesDir, 0o750, 0, testGID).file(HostUpdatesDir+"/log.txt", "x", 0o666, 0, testGID)
	if _, err := ReadHostUpdatesLog(m, HostUpdatesDir, testGID); err == nil {
		t.Error("a world-writable log was read")
	}
	if got, err := ReadHostUpdatesLog(newMemFS().dir(HostUpdatesDir, 0o750, 0, testGID), HostUpdatesDir, testGID); err != nil || got.Text != "" {
		t.Errorf("no log yet: %v %q", err, got.Text)
	}
}

// G2 (writer)
func TestWriteHostUpdatesOwnerAndMode(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	for _, um := range []int{0o077, 0o022} {
		old := syscall.Umask(um)
		dir := filepath.Join(t.TempDir(), "serverdock-host", "updates")
		w := HostUpdatesWriter{Dir: dir, UID: uid, GID: gid}
		if err := w.WriteStatus(goodUpdates()); err != nil {
			syscall.Umask(old)
			t.Fatalf("umask %o: %v", um, err)
		}
		lf, err := w.OpenLog(true)
		syscall.Umask(old)
		if err != nil {
			t.Fatal(err)
		}
		lf.Close()
		for p, want := range map[string]fs.FileMode{dir: 0o750, dir + "/status.json": 0o640, dir + "/log.txt": 0o640} {
			st, err := os.Lstat(p)
			if err != nil || st.Mode().Perm() != want {
				t.Errorf("umask %o: %s mode %v (%v), want %v", um, p, st.Mode().Perm(), err, want)
			}
			sys := st.Sys().(*syscall.Stat_t)
			if int(sys.Uid) != uid || int(sys.Gid) != gid {
				t.Errorf("%s owner %d:%d", p, sys.Uid, sys.Gid)
			}
		}
		// The service reads what root wrote.
		if got, err := ReadHostUpdates(OSFS{}, dir, uint32(gid)); err != nil && os.Geteuid() == 0 {
			t.Errorf("read back: %v", err)
		} else if err == nil && got.Seq != 2 {
			t.Errorf("seq %d", got.Seq)
		}
	}
}

func TestWriteHostUpdatesRefusesOtherDirectories(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	mk := func(perm os.FileMode) string {
		d := filepath.Join(t.TempDir(), "updates")
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, perm); err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, perm := range []os.FileMode{0o755, 0o770, 0o700} {
		d := mk(perm)
		if err := (HostUpdatesWriter{Dir: d, UID: uid, GID: gid}).WriteStatus(goodUpdates()); err == nil {
			t.Errorf("mode %o accepted", perm)
		}
		if ents, _ := os.ReadDir(d); len(ents) != 0 {
			t.Errorf("mode %o: something was written: %v", perm, ents)
		}
		if st, _ := os.Stat(d); st.Mode().Perm() != perm {
			t.Errorf("mode %o was changed to %o", perm, st.Mode().Perm())
		}
	}
	d := mk(0o750)
	if err := (HostUpdatesWriter{Dir: d, UID: uid, GID: gid + 1}).WriteStatus(goodUpdates()); err == nil {
		t.Error("another gid accepted")
	}
	if err := (HostUpdatesWriter{Dir: d, UID: uid + 1, GID: gid}).WriteStatus(goodUpdates()); err == nil {
		t.Error("another owner accepted")
	}
	// A link in place of the directory.
	real := mk(0o750)
	link := filepath.Join(t.TempDir(), "updates")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if err := (HostUpdatesWriter{Dir: link, UID: uid, GID: gid}).WriteStatus(goodUpdates()); err == nil {
		t.Error("a link was accepted")
	}
	if ents, _ := os.ReadDir(real); len(ents) != 0 {
		t.Errorf("wrote through a link: %v", ents)
	}
	// The log: a link in place of the file.
	w := HostUpdatesWriter{Dir: d, UID: uid, GID: gid}
	if err := os.Symlink("/etc/hostname", filepath.Join(d, "log.txt")); err != nil {
		t.Fatal(err)
	}
	if f, err := w.OpenLog(true); err == nil {
		f.Close()
		t.Error("the log was opened through a link")
	}
}

func TestAptLogCutKeepsTail(t *testing.T) {
	var buf bytes.Buffer
	l := NewAptLog(&buf)
	l.SetCap(1000)
	for i := 0; i < 500; i++ {
		l.Line(fmt.Sprintf("line %03d", i))
	}
	if err := l.Finish(); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !l.Cut || !strings.Contains(out, LogCutLine) {
		t.Fatal("the cut was not marked")
	}
	if !strings.HasSuffix(out, "line 499\n") || !strings.Contains(out, "line 450\n") || strings.Contains(out, "line 449\n") {
		t.Errorf("the last 50 lines are not what is kept: %q", out[len(out)-80:])
	}
	if strings.Count(out, LogCutLine) != 1 {
		t.Error("the cut line was written more than once")
	}
}

// G3
func TestSanitizeAptLine(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", "Get:1 http://archive.ubuntu.com/ubuntu noble InRelease [126 kB]", "Get:1 http://archive.ubuntu.com/ubuntu noble InRelease [126 kB]"},
		{"progress keeps the last segment", "Reading 10%\rReading 50%\rReading 100%", "Reading 100%"},
		{"crlf", "done\r", "done"},
		{"csi", "\x1b[31mred\x1b[0m text", "red text"},
		{"osc bel", "a\x1b]0;title\x07b", "ab"},
		{"osc st", "a\x1b]8;;http://x\x1b\\b", "ab"},
		{"c0 and del", "a\x00b\x07c\x7fd\te", "abcd\te"},
		{"c1", "a\u0085b\u009bc", "abc"},
		{"bad utf8", "a\xffb", "a�b"},
		{"bidi", "a‮b⁦c", "abc"},
		{"zero width", "a\u200Bb\ufeffc", "abc"},
		{"hash inside a password", "https://user:p#ss@host/x", "https://***@host/x"},
		{"question mark inside a password", "https://user:pa?ss@host/x", "https://***@host/x"},
		{"userinfo", "Get:1 https://user:pass@example.com/ubuntu noble", "Get:1 https://***@example.com/ubuntu noble"},
		{"query", "Get:1 https://example.com/a?token=abc&x=1 noble", "Get:1 https://example.com/a?token=***&x=*** noble"},
		{"bare query", "https://example.com/a?SECRETVALUE", "https://example.com/a?***"},
		{"path token", "Hit:2 https://repo.example.com/AbCdEfGhIjKlMnOpQrStUv/dists/noble", "Hit:2 https://repo.example.com/***/dists/noble"},
		{"E failed", "E: Failed to fetch https://host.example/0123456789abcdefghij0123/dists/x/InRelease  403", "E: Failed to fetch https://host.example/***/dists/x/InRelease  403"},
		{"W line", "W: GPG error: https://u:p@host.example/repo stable InRelease", "W: GPG error: https://***@host.example/repo stable InRelease"},
		{"two urls", "https://a:b@h1/x https://c:d@h2/y", "https://***@h1/x https://***@h2/y"},
		{"escape splits a url", "https://user:sec\x1b[0mret@host/path", "https://***@host/path"},
		{"cr inside a credential keeps the last segment", "https://user:pa\rss@host/", "ss@host/"},
		{"zwsp splits a token", "https://h.example/abcdefghij​klmnopqrstuvwx/z", "https://h.example/***/z"},
		{"rlo splits userinfo", "https://us‮er:pw@host/", "https://***@host/"},
		{"not a url", "ratio 3://4 is odd", "ratio 3://4 is odd"},
	}
	for _, c := range cases {
		if got := SanitizeAptLine(c.in); got != c.want {
			t.Errorf("%s: %q -> %q, want %q", c.name, c.in, got, c.want)
		}
	}
	long := SanitizeAptLine(strings.Repeat("é", 5000))
	if utf8.RuneCountInString(long) != MaxAptDisplay {
		t.Errorf("cap: %d characters", utf8.RuneCountInString(long))
	}
}

func FuzzSanitizeAptLine(f *testing.F) {
	for _, s := range []string{"https://u:p@h/aaaaaaaaaaaaaaaaaaaaaaaa?x=y", "https://user:p#ss@host/x", "https://user:pa?ss@host/x", "\x1b[", "\x1b]", "a\rb", "\xff\xfe", "http://", "://"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		out := SanitizeAptLine(s)
		if !utf8.ValidString(out) || utf8.RuneCountInString(out) > MaxAptDisplay {
			t.Fatalf("bad output %q", out)
		}
		for _, r := range out {
			if r < 0x20 && r != '\t' || r == 0x7f || r >= 0x80 && r <= 0x9f || isBidiOrZeroWidth(r) {
				t.Fatalf("control %U in %q", r, out)
			}
		}
		if strings.Contains(s, "://u:SECRETPASS@") && strings.Contains(out, "SECRETPASS") && !strings.Contains(s, "\r") {
			t.Fatalf("leaked %q", out)
		}
	})
}

// G4
func TestLineReaderDrains(t *testing.T) {
	var n, cuts int
	r := &countingReader{left: 10 << 20, fill: 'x'} // one 10 MiB line, then EOF
	if err := ReadAptLines(r, func(line, sum string) {
		n++
		if len(line) > MaxAptLine {
			t.Errorf("a line of %d bytes", len(line))
		}
		if sum != "" {
			cuts++
		}
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 || cuts != 1 || r.left != 0 {
		t.Errorf("lines %d cuts %d, unread %d", n, cuts, r.left)
	}
	var many int
	if err := ReadAptLines(&repeatReader{lines: 1_000_000, line: []byte("Inst a (1 b)\n")}, func(string, string) { many++ }); err != nil || many != 1_000_000 {
		t.Errorf("%d lines, %v", many, err)
	}
	var last string
	_ = ReadAptLines(strings.NewReader("a\nb"), func(l, _ string) { last = l })
	if last != "b" {
		t.Errorf("the last line without a newline was lost: %q", last)
	}
}

type countingReader struct {
	left int
	fill byte
}

func (c *countingReader) Read(p []byte) (int, error) {
	if c.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), c.left)
	for i := 0; i < n; i++ {
		p[i] = c.fill
	}
	c.left -= n
	if c.left == 0 {
		p[n-1] = '\n'
	}
	return n, nil
}

type repeatReader struct {
	lines int
	line  []byte
	off   int
}

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.lines == 0 {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && r.lines > 0 {
		c := copy(p[n:], r.line[r.off:])
		n += c
		r.off += c
		if r.off == len(r.line) {
			r.off = 0
			r.lines--
		}
	}
	return n, nil
}

// G5
func TestParseAptSimulate(t *testing.T) {
	ubuntu := `Reading package lists...
Inst libc6 [2.39-0ubuntu8.3] (2.39-0ubuntu8.4 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
Inst linux-image-6.8.0-52-generic (6.8.0-52.53 Ubuntu:24.04/noble-updates, Ubuntu:24.04/noble-security [amd64])
Inst docker-ce [5:27.0.1-1~ubuntu.24.04~noble] (5:27.3.1-1~ubuntu.24.04~noble Docker CE:noble/stable [amd64])
Inst vim [2:9.1.0016-1ubuntu7.5] (2:9.1.0016-1ubuntu7.6 Ubuntu:24.04/noble-updates [amd64])
Conf libc6 (2.39-0ubuntu8.4 Ubuntu:24.04/noble-updates [amd64])
`
	debian := "Inst libssl3 [3.0.11-1~deb12u1] (3.0.11-1~deb12u2 Debian-Security:12/stable-security [amd64])\nInst tzdata [2024a-0+deb12u1] (2024b-0+deb12u1 Debian:12.7/stable-updates [all])\n"
	at := time.Unix(100, 0).UTC()
	r := ParseAptSimulate(ubuntu, at)
	if r.Pending != 4 || r.Security != 2 || !r.Docker || len(r.Packages) != 4 || r.More != 0 {
		t.Fatalf("ubuntu: %+v", r)
	}
	if p := r.Packages[1]; p.Name != "linux-image-6.8.0-52-generic" || p.From != "" || p.To != "6.8.0-52.53" || !p.Security {
		t.Errorf("a new package: %+v", p)
	}
	if p := r.Packages[0]; p.From != "2.39-0ubuntu8.3" || p.To != "2.39-0ubuntu8.4" {
		t.Errorf("an upgrade: %+v", p)
	}
	d := ParseAptSimulate(debian, at)
	if d.Pending != 2 || d.Security != 1 || d.Docker {
		t.Fatalf("debian: %+v", d)
	}
	if err := (&CheckResult{At: at, ListSHA256: d.ListSHA256, Pending: d.Pending, Security: d.Security, Packages: d.Packages}).validate(); err != nil {
		t.Errorf("a parsed result does not validate: %v", err)
	}
	// Bad names and versions are dropped and counted.
	bad := ParseAptSimulate("Inst Bad_Name [1] (2 x)\nInst ok [1] (2$ x)\nInst fine (1 x)\n", at)
	if bad.Pending != 3 || len(bad.Packages) != 1 || bad.More != 2 {
		t.Errorf("bad lines: %+v", bad)
	}
	// An old version that is not valid is shown without it.
	if o := ParseAptSimulate("Inst pkg [bad version!] (2 x)\n", at); len(o.Packages) != 1 || o.Packages[0].From != "" {
		t.Errorf("old version: %+v", o.Packages)
	}
	// 600 lines keep 500; the hash covers all of them and ignores their order.
	var lines []string
	for i := 0; i < 600; i++ {
		lines = append(lines, fmt.Sprintf("Inst pkg%03d [1] (2 Ubuntu:24.04/noble-updates [amd64])", i))
	}
	big := ParseAptSimulate(strings.Join(lines, "\n")+"\n", at)
	if big.Pending != 600 || len(big.Packages) != 500 || big.More != 100 {
		t.Fatalf("600: pending %d kept %d more %d", big.Pending, len(big.Packages), big.More)
	}
	rev := make([]string, len(lines))
	for i, l := range lines {
		rev[len(lines)-1-i] = l
	}
	if ParseAptSimulate(strings.Join(rev, "\n")+"\n", at).ListSHA256 != big.ListSHA256 {
		t.Error("the hash depends on the order")
	}
	if ParseAptSimulate(strings.Join(lines[:599], "\n")+"\n", at).ListSHA256 == big.ListSHA256 {
		t.Error("a line beyond the 500 kept does not change the hash")
	}
	// A change in a dropped (invalid) line changes the hash, also one past the display cap.
	a := ParseAptSimulate("Inst ok [1] (2 x)\nInst Bad_Name [1] (2 x)\n", at)
	b := ParseAptSimulate("Inst ok [1] (2 x)\nInst Bad_Name [1] (3 x)\n", at)
	if a.ListSHA256 == b.ListSHA256 {
		t.Error("a change in a dropped line did not change the hash")
	}
	// The hash is over the raw line: a change of bytes that sanitizing removes still shows.
	c := ParseAptSimulate("Inst ok [1] (2 x)\nInst Bad_Name [1] (2​ x)\n", at)
	if a.ListSHA256 == c.ListSHA256 {
		t.Error("the hash was taken after sanitizing")
	}
	// A line over 1000 characters (the display cap) keeps its full text in the hash.
	l1 := "Inst huge [1] (2 " + strings.Repeat("o", 2000) + "a)"
	l2 := "Inst huge [1] (2 " + strings.Repeat("o", 2000) + "b)"
	if ParseAptSimulate(l1+"\n", at).ListSHA256 == ParseAptSimulate(l2+"\n", at).ListSHA256 {
		t.Error("the hash was taken after the length cap")
	}
	// And over the read cap of 8 KiB.
	h1 := "Inst huge [1] (2 " + strings.Repeat("o", 20000) + "a)"
	h2 := "Inst huge [1] (2 " + strings.Repeat("o", 20000) + "b)"
	if ParseAptSimulate(h1+"\n", at).ListSHA256 == ParseAptSimulate(h2+"\n", at).ListSHA256 {
		t.Error("the hash was taken after the line reader's cut")
	}
	for _, n := range []string{"docker-ce", "docker.io", "containerd.io", "containerd"} {
		if !ParseAptSimulate("Inst "+n+" [1] (2 x)\n", at).Docker {
			t.Errorf("%s is not flagged", n)
		}
	}
	if ParseAptSimulate("Inst containerd-shim [1] (2 x)\n", at).Docker {
		t.Error("a name that only starts like Docker's is flagged")
	}
	if r := ParseAptSimulate("", at); r.Pending != 0 || r.Packages == nil {
		t.Errorf("empty: %+v", r)
	}
}

// G6
func TestHostUpdatesAvailability(t *testing.T) {
	ubuntu := "ID=ubuntu\nVERSION_ID=\"24.04\"\n"
	on := func(m *memFS) *memFS {
		for _, k := range UpdateKinds {
			m.file(UnitPath(k, "path"), UnitHeader+"\n[Path]\n", 0o644, 0, 0)
			m.file(UnitWantsPath(k), UnitHeader, 0o644, 0, 0)
		}
		return m
	}
	rel := func() *memFS { return newMemFS().file("/etc/os-release", ubuntu, 0o644, 0, 0) }
	if got := HostUpdatesAvailability(on(rel())); got != HostUpdatesOn {
		t.Errorf("on: %s", got)
	}
	if got := HostUpdatesAvailability(rel()); got != HostUpdatesNotSetUp {
		t.Errorf("not set up: %s", got)
	}
	if got := HostUpdatesAvailability(on(rel()).file(HostUpdatesOffMarker, "x", 0o644, 0, 0)); got != HostUpdatesOff {
		t.Errorf("off: %s", got)
	}
	m := on(rel())
	m.file(UnitPath(UpdateUpgrade, "path"), "[Path]\n# not ours\n", 0o644, 0, 0)
	if got := HostUpdatesAvailability(m); got != HostUpdatesNotSetUp {
		t.Errorf("a foreign unit file: %s", got)
	}
	m = on(rel())
	delete(m.nodes, UnitWantsPath(UpdateReboot))
	if got := HostUpdatesAvailability(m); got != HostUpdatesNotSetUp {
		t.Errorf("a missing link: %s", got)
	}
	for name, m := range map[string]*memFS{
		"rhel":      newMemFS().file("/etc/os-release", "ID=rhel\nID_LIKE=\"fedora\"\n", 0o644, 0, 0),
		"no file":   newMemFS(),
		"container": on(rel()).file("/.dockerenv", "", 0o644, 0, 0),
	} {
		if got := HostUpdatesAvailability(m); got != HostUpdatesUnavailable {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A change that waits for Keep, SSH's or the firewall's, holds back updates, upgrades and
// restarts (plan 0050 D5, plan 0060 D3); one of an earlier boot holds nothing, and one that
// cannot be read holds.
func TestHostChangeArmed(t *testing.T) {
	const boot = "/proc/sys/kernel/random/boot_id"
	for _, path := range []string{HostSSHChange, HostFirewallChange} {
		with := func(change string) *memFS {
			return newMemFS().file(boot, "boot-a\n", 0o444, 0, 0).file(path, change, 0o640, 0, 0)
		}
		for name, c := range map[string]struct {
			fs   *memFS
			want bool
		}{
			"nothing waits": {newMemFS(), false},
			"waits":         {with(`{"boot_id":"boot-a"}`), true},
			"earlier boot":  {with(`{"boot_id":"boot-b"}`), false},
			"not readable":  {with(`{`), true},
			"no boot":       {with(`{}`), true},
			"no boot id":    {newMemFS().file(path, `{"boot_id":"boot-b"}`, 0o640, 0, 0), true},
		} {
			if got := HostChangeArmed(c.fs); got != c.want {
				t.Errorf("%s %s: %v", path, name, got)
			}
		}
	}
}
