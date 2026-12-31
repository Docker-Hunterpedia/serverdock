package movein

import (
	"slices"
	"strings"
)

// ReplaceHosts gives an old service's host name its new one in a variable's value (D10).
// Only a whole host name is replaced, once: a new name that is also an old one is not
// replaced again. A name before "@" is a user or a password of an address, never its host,
// and stays. It also returns the old names it replaced, sorted: the page lists changes by
// name only, as the values are secrets.
func ReplaceHosts(value string, renames map[string]string) (string, []string) {
	var out strings.Builder
	var replaced []string
	for i := 0; i < len(value); {
		end := i
		for end < len(value) && hostByte(value[end]) {
			end++
		}
		if end == i {
			out.WriteByte(value[i])
			i++
			continue
		}
		word := value[i:end]
		if to, ok := renames[word]; ok && to != word && (end == len(value) || value[end] != '@') {
			out.WriteString(to)
			if !slices.Contains(replaced, word) {
				replaced = append(replaced, word)
			}
		} else {
			out.WriteString(word)
		}
		i = end
	}
	slices.Sort(replaced)
	return out.String(), replaced
}
