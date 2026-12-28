package checks

import (
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// The backup folders the dashboard allowed (plan 0049 D10). Root keeps their list and writes
// the drop-in that makes them writable for ServerDock; the service and `doctor` read it.

// MaxFolderPath bounds the path of a backup folder, and MaxFolders their number.
const (
	MaxFolderPath = 200
	MaxFolders    = 16
)

// FolderBases are the only places below which a backup folder may be.
var FolderBases = []string{"/mnt", "/media", "/srv", "/backup", "/data"}

var folderPart = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`) })

// ValidFolder says p is a path a backup folder may have: below one of FolderBases, and every
// part in the narrow alphabet. It is a rule of security: the path goes into a unit file, and
// nothing that means something there (a line break, a space, %, a quote) is in it.
func ValidFolder(p string) bool {
	if len(p) > MaxFolderPath || !path.IsAbs(p) || path.Clean(p) != p {
		return false
	}
	parts := strings.Split(p[1:], "/")
	if len(parts) < 2 || !slices.Contains(FolderBases, "/"+parts[0]) {
		return false
	}
	return !slices.ContainsFunc(parts, func(s string) bool { return !folderPart().MatchString(s) })
}

var errFolderList = errors.New(HostFoldersPath + " is not the list root writes")

// ReadHostFolders reads root's list: a plain file of rootUID that nobody else can write,
// with comments and one folder per line. A missing file is an empty list.
func ReadHostFolders(fsys FS, rootUID uint32) ([]string, error) {
	st, err := fsys.Lstat(HostFoldersPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !st.IsRegular() || st.UID != rootUID || st.Mode.Perm()&0o022 != 0 {
		return nil, errFolderList
	}
	b, err := fsys.ReadFileNoFollow(HostFoldersPath, 8<<10)
	if err != nil {
		return nil, err
	}
	var out []string
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSuffix(line, "\n")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !ValidFolder(line) || len(out) == MaxFolders {
			return nil, errFolderList
		}
		if !slices.Contains(out, line) {
			out = append(out, line)
		}
	}
	return out, nil
}

// FlagValues reads the values of --name from the SERVERDOCK_FLAGS= line of server.env (the
// last such line wins; the flags are split on white space).
func FlagValues(b []byte, name string) []string {
	f := strings.Fields(flagsFromEnvFile(b))
	var out []string
	for i := 0; i < len(f) && len(out) < 64; i++ {
		tok := strings.TrimLeft(f[i], "-")
		if len(f[i])-len(tok) < 1 || len(f[i])-len(tok) > 2 {
			continue
		}
		switch {
		case tok == name && i+1 < len(f):
			out = append(out, f[i+1])
			i++
		case strings.HasPrefix(tok, name+"="):
			out = append(out, strings.TrimPrefix(tok, name+"="))
		}
	}
	return out
}

// withoutFolders takes out of a ReadWritePaths value the folders of root's list, with the
// "-" that lets ServerDock start without one of them: they are not a weakening.
func withoutFolders(value string, folders []string) string {
	return strings.Join(slices.DeleteFunc(strings.Fields(value), func(p string) bool {
		return slices.Contains(folders, strings.TrimPrefix(p, "-"))
	}), " ")
}
