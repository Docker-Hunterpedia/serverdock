package uparchive

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"sync"
)

// SyntaxHead is how much of a Dockerfile is looked at for its "# syntax=" line.
const SyntaxHead = 4096

// A parser directive: "# name=value", only in the lines at the top of a Dockerfile.
var directive = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^#[ \t]*([A-Za-z][A-Za-z0-9]*)[ \t]*=[ \t]*(.*[^ \t\r])[ \t\r]*$`)
})

// SyntaxLine is the "# syntax=" line of a Dockerfile that starts with head, or "". An
// upload's build does not follow it (build.Request.Argv), so the person is told. The line
// is the user's text: its characters are limited to what can be shown.
func SyntaxLine(head []byte) string {
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	for i, line := range strings.Split(string(head), "\n") {
		if i == 0 && strings.HasPrefix(line, "#!") {
			continue
		}
		m := directive().FindStringSubmatch(line)
		if m == nil {
			return ""
		}
		if strings.EqualFold(m[1], "syntax") {
			return agent.CleanText("# syntax="+m[2], 100)
		}
	}
	return ""
}

// SyntaxIgnored is what the build log and the command line say about such a line.
func SyntaxIgnored(line string) string {
	return "The line `" + line + "` is ignored: uploads are built with the Dockerfile version that is built into ServerDock. Very new options may not work."
}
