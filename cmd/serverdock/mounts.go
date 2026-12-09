package main

import (
	"bufio"
	"io"
	"os"
	"strconv"
	"strings"
)

// mountPoints lists the mount points of this process's mount namespace, from
// /proc/self/mountinfo. A bind mount on the same file system is listed too, which a
// comparison of st_dev cannot see.
func mountPoints() ([]string, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMountInfo(f)
}

// parseMountInfo reads mountinfo lines: "36 35 98:0 /root /mnt rw,noatime master:1 - ext3 ..."
// where the fifth field is the mount point, with \040-style octal escapes.
func parseMountInfo(r io.Reader) ([]string, error) {
	var out []string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 5 {
			continue
		}
		out = append(out, unescapeMountField(f[4]))
	}
	return out, sc.Err()
}

func unescapeMountField(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+4 <= len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
