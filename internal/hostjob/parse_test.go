package hostjob

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestParseUnits(t *testing.T) {
	names, more := ParseUnitList([]string{
		"cron.service loaded active running Regular background program processing daemon",
		"● broken.service loaded failed failed Broken",
		"apt-daily.timer loaded active waiting Daily apt",
		"-H.service x", "x.socket loaded", "",
	}, 10)
	if !slices.Equal(names, []string{"cron.service", "broken.service", "apt-daily.timer"}) || more {
		t.Errorf("%v %v", names, more)
	}
	if n, more := ParseUnitList([]string{"a.service", "b.service"}, 1); len(n) != 1 || !more {
		t.Errorf("%v %v", n, more)
	}
	units := ParseShow([]string{
		"Id=ssh.service", "Names=ssh.service sshd.service", "Description=OpenBSD Secure Shell server\x1b]0;x\x07", "LoadState=loaded",
		"ActiveState=active", "SubState=running", "UnitFileState=enabled", "FragmentPath=/lib/systemd/system/ssh.service",
		"RequiredBy=a.service", "BoundBy=", "ConsistsOf=b.service", "RequisiteOf=c.target",
		"",
		"Id=not a unit", "LoadState=loaded",
		"",
		"Id=x.timer", "LoadState=not-found", "a warning without the sign",
	})
	if len(units) != 2 {
		t.Fatalf("%+v", units)
	}
	u := units[0]
	if u.ID != "ssh.service" || !slices.Equal(u.Names, []string{"ssh.service", "sshd.service"}) || u.Description != "OpenBSD Secure Shell server" ||
		u.Load != "loaded" || u.Active != "active" || u.Sub != "running" || u.FileState != "enabled" || !slices.Equal(u.Holds, []string{"a.service", "b.service", "c.target"}) {
		t.Errorf("%+v", u)
	}
}

// systemd-run's own description is the command line, which can hold a password.
func TestParseShowHidesTransientCommand(t *testing.T) {
	for _, mark := range []string{"FragmentPath=/run/systemd/transient/run-u1.service", "UnitFileState=transient"} {
		units := ParseShow([]string{"Id=run-u1.service", "Description=/usr/bin/backup --password=hunter2", mark})
		if len(units) != 1 || units[0].Description != "Started by hand with systemd-run" {
			t.Errorf("%s: %+v", mark, units)
		}
	}
}

func TestParseOthers(t *testing.T) {
	if got := ParseZones([]string{"Africa/Abidjan", "UTC", "bad zone", "../x"}); !slices.Equal(got, []string{"Africa/Abidjan", "UTC"}) {
		t.Errorf("%v", got)
	}
	swaps := ParseSwaps([]byte("Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/swapfile file\t\t1048572\t\t12\t\t-2\n/dev/sda2 partition x y -3\n"))
	if len(swaps) != 1 || swaps[0] != (Swap{Path: "/swapfile", Size: 1048572 << 10, Used: 12 << 10}) {
		t.Errorf("%+v", swaps)
	}
	total, avail, ok := ParseMemInfo([]byte("MemTotal: 2000 kB\nMemFree: 1 kB\nMemAvailable: 1000 kB\n"))
	if !ok || total != 2000<<10 || avail != 1000<<10 {
		t.Errorf("%d %d %v", total, avail, ok)
	}
	if _, _, ok := ParseMemInfo([]byte("MemTotal: 2000 kB\n")); ok {
		t.Error("available memory was made up")
	}
	c := ParseAptConfig([]string{
		`APT::Periodic::Update-Package-Lists "1";`, `APT::Periodic::Unattended-Upgrade "1";`,
		`Unattended-Upgrade::Allowed-Origins "";`, `Unattended-Upgrade::Allowed-Origins:: "Ubuntu:noble";`,
		`Unattended-Upgrade::Origins-Pattern "";`, `Unattended-Upgrade::Origins-Pattern:: "origin=Debian,label=Debian-Security";`,
		`Unattended-Upgrade::Automatic-Reboot "true";`, "W: something",
	})
	if !c.Updates() || c.Lists != "1" || c.Reboot != "true" || !slices.Equal(c.Allowed, []string{"Ubuntu:noble"}) ||
		!slices.Equal(c.Origins, []string{"origin=Debian,label=Debian-Security"}) {
		t.Errorf("%+v", c)
	}
	for _, c := range []AptConfig{{}, {Unattended: "0"}, {Unattended: "1", Enable: "0"}} {
		if c.Updates() {
			t.Errorf("%+v updates", c)
		}
	}
	for text, want := range map[string]uint64{
		"Archived and active journals take up 16.0M in the file system.": 16 << 20,
		"Archived and active journals take up 1.5G on disk.":             3 << 29,
		"Archived and active journals take up 512B in the file system.":  512,
		"No journal files were found.":                                   0,
	} {
		if got := ParseDiskUsage([]string{text}); got != want {
			t.Errorf("%q: %d", text, got)
		}
	}
}

func journalJSON(message any) []byte {
	b, _ := json.Marshal(map[string]any{"__CURSOR": "s=ab;i=1", "__REALTIME_TIMESTAMP": "1798000000000000", "PRIORITY": "3",
		"_SYSTEMD_UNIT": "ssh.service", "MESSAGE": message})
	return b
}

// What strangers write into the journal is shown as plain text.
func TestParseJournalLine(t *testing.T) {
	l, cursor, ok := ParseJournalLine(journalJSON("Invalid user \x1b[31mroot\x1b[0m \u202eevil\u200b\u061c from\rhidden\nhttps://a:pw@host/x"))
	if !ok || cursor != "s=ab;i=1" || l.Priority != 3 || l.Source != "ssh.service" || l.Time == "" {
		t.Fatalf("%+v %q %v", l, cursor, ok)
	}
	if strings.ContainsAny(l.Text, "\x1b\r\n\u202e\u200b\u061c") || strings.Contains(l.Text, "pw@") || !strings.Contains(l.Text, "root evil from hidden") {
		t.Errorf("%q", l.Text)
	}
	if l, _, ok := ParseJournalLine(journalJSON([]int{104, 105, 27, 91, 49, 109})); !ok || l.Text != "hi" {
		t.Errorf("bytes: %+v", l)
	}
	if l, _, ok := ParseJournalLine(journalJSON(nil)); !ok || l.Text != "(a line too long to show)" {
		t.Errorf("null: %+v", l)
	}
	if l, _, _ := ParseJournalLine(journalJSON(strings.Repeat("é", MaxLine))); len(l.Text) != 2*MaxLine || !utf8.ValidString(l.Text) {
		t.Errorf("%d bytes", len(l.Text))
	}
	for _, bad := range []string{"", "-- No entries --", "{}", "[1]", `{"__CURSOR":"--x","__REALTIME_TIMESTAMP":"1"}`,
		`{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"-1"}`} {
		if _, _, ok := ParseJournalLine([]byte(bad)); ok {
			t.Errorf("accepted %q", bad)
		}
	}
}

func plain(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func FuzzParseJournalLine(f *testing.F) {
	f.Add(journalJSON("a line \x1b]8;;http://x\x07 \u202e"))
	f.Add(journalJSON([]int{0, 255, 10}))
	f.Add([]byte(`{"__CURSOR":"s=1","__REALTIME_TIMESTAMP":"1","MESSAGE":["a","b"]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		l, cursor, ok := ParseJournalLine(b)
		if ok && (!ValidCursor(cursor) || !plain(l.Text) || !plain(l.Source) || len(l.Text) > MaxJournalText || len(l.Source) > maxName || l.Priority < -1 || l.Priority > 7) {
			t.Fatalf("%q gave %+v %q", b, l, cursor)
		}
	})
}

func FuzzParseShow(f *testing.F) {
	f.Add("Id=a.service\nNames=a.service b.service\nDescription=x\x1b[1m\nRequiredBy=c.service\n\nId=-x.service")
	f.Fuzz(func(t *testing.T, s string) {
		for _, u := range ParseShow(strings.Split(s, "\n")) {
			if !UnitLike(u.ID) || !plain(u.Description) || !plain(u.Active) || !plain(u.FileState) || len(u.Description) > maxName {
				t.Fatalf("%q gave %+v", s, u)
			}
		}
	})
}

func FuzzParseUnitList(f *testing.F) {
	f.Add("● a.service loaded failed\n-x.service\n../b.service")
	f.Fuzz(func(t *testing.T, s string) {
		names, _ := ParseUnitList(strings.Split(s, "\n"), 5)
		if len(names) > 5 || slices.ContainsFunc(names, func(n string) bool { return !ValidUnit(n) }) {
			t.Fatalf("%q gave %v", s, names)
		}
	})
}

func FuzzParseAptConfig(f *testing.F) {
	f.Add("APT::Periodic::Unattended-Upgrade \"1\";\nUnattended-Upgrade::Origins-Pattern:: \"a\x1b\";")
	f.Fuzz(func(t *testing.T, s string) {
		c := ParseAptConfig(strings.Split(s, "\n"))
		for _, v := range append(append([]string{c.Lists, c.Unattended, c.Enable, c.Reboot}, c.Allowed...), c.Origins...) {
			if !plain(v) || len(v) > maxName {
				t.Fatalf("%q gave %+v", s, c)
			}
		}
	})
}

func FuzzParseSystemText(f *testing.F) {
	f.Add("Filename Type Size Used\n/x file 1 2 -1\nMemTotal: 99999999999999999999 kB\ntake up 999999999.999T in\nEurope/Berlin")
	f.Fuzz(func(t *testing.T, s string) {
		lines := strings.Split(s, "\n")
		if len(ParseSwaps([]byte(s))) > 32 {
			t.Fatal("too many")
		}
		ParseMemInfo([]byte(s))
		ParseDiskUsage(lines)
		for _, z := range ParseZones(lines) {
			if !ValidZone(z) {
				t.Fatalf("%q", z)
			}
		}
	})
}
