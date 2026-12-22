package policy

import (
	"strings"
	"testing"
)

func TestValidateFilePath(t *testing.T) {
	for _, ok := range []string{"/a", "/etc/nginx/nginx.conf", "/etc/hosts.d/x", "/etc/passwd2", "/process/x", "/srv/my file.conf", "/etc/é.conf", "/" + strings.Repeat("a", 254)} {
		if err := ValidateFilePath(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/", "etc/x", "./x", "/etc//x", "/etc/./x", "/etc/../x", "/etc/x/", "/" + strings.Repeat("a", 255), "/a\nb", "/a\x00b", "/a\u202eb", "/a\xffb",
		"/proc", "/proc/1/x", "/sys/x", "/dev/x", "/etc/hosts", "/etc/hosts/x", "/etc/hostname", "/etc/resolv.conf", "/etc/passwd", "/etc/shadow", "/.dockerenv"} {
		if ValidateFilePath(bad) == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestValidateFileSet(t *testing.T) {
	f := func(p string, n int) ConfigFile {
		return ConfigFile{Path: p, Mode: DefaultFileMode, Content: strings.Repeat("s3cret!", n/7+1)[:n]}
	}
	many := make([]ConfigFile, MaxFiles)
	for i := range many {
		many[i] = f("/etc/f"+strings.Repeat("x", i), 1)
	}
	for name, ok := range map[string][]ConfigFile{
		"none": nil, "an empty file": {f("/a", 0)}, "the largest file": {f("/a", MaxFileBytes)}, "all together": {f("/a", MaxFileBytes), f("/b", MaxFilesBytes-MaxFileBytes)}, "20 files": many,
	} {
		if err := ValidateFileSet(ok); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	mode := func(m int) ConfigFile { g := f("/a", 9); g.Mode = m; return g }
	for name, bad := range map[string][]ConfigFile{
		"21 files": append(many[:MaxFiles:MaxFiles], f("/z", 1)), "a large file": {f("/a", MaxFileBytes+1)},
		"too much together": {f("/a", MaxFileBytes), f("/b", MaxFilesBytes-MaxFileBytes+1)},
		"twice":             {f("/a", 9), f("/a", 9)}, "a file as a directory": {f("/a", 9), f("/a/b", 9)}, "a directory as a file": {f("/a/b", 9), f("/a", 9)},
		"NUL": {{Path: "/a", Mode: 0o444, Content: "s3cret!\x00"}}, "not UTF-8": {{Path: "/a", Mode: 0o444, Content: "s3cret!\xff"}},
		"executable": {mode(0o755)}, "setuid": {mode(0o4444)}, "world writable": {mode(0o666)}, "no mode": {mode(0)},
	} {
		err := ValidateFileSet(bad)
		if err == nil {
			t.Errorf("%s was accepted", name)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error quotes the content: %v", name, err)
		}
	}
}

func TestCheckFileMount(t *testing.T) {
	for _, bad := range [][2]string{{"/data/x", "/data"}, {"/data", "/data"}, {"/data", "/data/sub"}, {"/data/a/b", "/data"}} {
		if CheckFileMount(bad[0], bad[1]) == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
	for _, ok := range [][2]string{{"/data2/x", "/data"}, {"/etc/x", "/data"}, {"/dat", "/data"}} {
		if err := CheckFileMount(ok[0], ok[1]); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
}
