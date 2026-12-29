package hostbase

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// MaxFolderPath is the longest path a backup folder may have.
const MaxFolderPath = 200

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
