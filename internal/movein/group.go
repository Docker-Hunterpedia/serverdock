package movein

import (
	"slices"
	"strings"
)

// Groups puts together the apps that move together: they share a volume, belong to one
// Compose stack, or one names another as a host. Each group and the list are sorted.
func Groups(apps []App) [][]string {
	parent := map[string]string{}
	var find func(string) string
	find = func(x string) string {
		if p, ok := parent[x]; ok && p != x {
			parent[x] = find(p)
			return parent[x]
		}
		parent[x] = x
		return x
	}
	join := func(a, b string) { parent[find(a)] = find(b) }
	byName := map[string]string{}
	for _, a := range apps {
		byName[a.Name] = a.ID
	}
	volume, stack := map[string]string{}, map[string]string{}
	for _, a := range apps {
		find(a.ID)
		for _, m := range a.Mounts {
			if m.Type != "volume" {
				continue
			}
			if first, ok := volume[m.Source]; ok {
				join(a.ID, first)
			} else {
				volume[m.Source] = a.ID
			}
		}
		if a.Stack != "" {
			if first, ok := stack[a.Stack]; ok {
				join(a.ID, first)
			} else {
				stack[a.Stack] = a.ID
			}
		}
		for _, u := range a.Uses {
			if id, ok := byName[u]; ok {
				join(a.ID, id)
			}
		}
	}
	members := map[string][]string{}
	for _, a := range apps {
		root := find(a.ID)
		members[root] = append(members[root], a.ID)
	}
	out := make([][]string, 0, len(members))
	for _, g := range members {
		slices.Sort(g)
		out = append(out, g)
	}
	slices.SortFunc(out, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
	return out
}

// Links are the names that stand in one of the values as a whole host name. The values are
// secrets: only names of the given list come back.
func Links(values, names []string) []string {
	var out []string
	for _, n := range names {
		if n == "" || slices.Contains(out, n) {
			continue
		}
		if slices.ContainsFunc(values, func(v string) bool { return holdsName(v, n) }) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

func holdsName(v, name string) bool {
	for from := 0; ; {
		i := strings.Index(v[from:], name)
		if i < 0 {
			return false
		}
		start := from + i
		end := start + len(name)
		if (start == 0 || !hostByte(v[start-1])) && (end == len(v) || !hostByte(v[end])) {
			return true
		}
		from = start + 1
	}
}

func hostByte(c byte) bool {
	return c == '-' || c == '_' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}
