package previews

import (
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// The variables of a preview. They are built from the preview's own list only: nothing here
// has access to a variable of the project that is copied (plan 0045, "Tracks").

// serviceVars are the variables of one service of a preview: the listed ones, with
// {{database.NAME}} filled from the preview's own databases. A fork gets none that is marked
// secret. An unknown placeholder leaves the variable out: it is never passed on as text.
func serviceVars(listed []envVar, databases map[string][]deploy.PreviewVar, fork bool) []deploy.PreviewVar {
	var out []deploy.PreviewVar
	for _, v := range listed {
		if fork && v.Secret {
			continue
		}
		value, secret, ok := v.Value, v.Secret, true
		value = braces().ReplaceAllStringFunc(value, func(found string) string {
			m := placeholder().FindStringSubmatch(found)
			if m == nil {
				ok = false
				return found
			}
			own := databases[m[1]]
			i := slices.IndexFunc(own, func(p deploy.PreviewVar) bool { return p.Name == m[2] })
			if i < 0 {
				ok = false
				return found
			}
			secret = secret || own[i].Secret
			return own[i].Value
		})
		if ok {
			out = append(out, deploy.PreviewVar{Name: v.Name, Value: value, Secret: secret})
		}
	}
	return out
}

// databaseVars are, of the copy's variables of a database, those its image reads, with the
// listed ones on top. Its passwords are the copy's own and stay. Anything else the original
// has, and what was listed once and is not any more, is left out.
func databaseVars(own []deploy.PreviewVar, engine string, listed []envVar, fork bool) []deploy.PreviewVar {
	read := deploy.DatabaseImageVars(engine)
	out := slices.DeleteFunc(slices.Clone(own), func(v deploy.PreviewVar) bool { return !slices.Contains(read, v.Name) })
	for _, v := range listed {
		if fork && v.Secret || slices.Contains(deploy.DatabasePasswords(engine), v.Name) || strings.Contains(v.Value, "{{") {
			continue
		}
		next := deploy.PreviewVar{Name: v.Name, Value: v.Value, Secret: v.Secret}
		if i := slices.IndexFunc(out, func(p deploy.PreviewVar) bool { return p.Name == v.Name }); i >= 0 {
			out[i] = next
		} else {
			out = append(out, next)
		}
	}
	return out
}
