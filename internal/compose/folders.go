package compose

import (
	"fmt"
	"maps"
	pathpkg "path"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
)

// A folder of the file's project, mounted as `./data:/data` (plan 0044, B6 row 2). Nothing
// of it is read. What the app has at the target stays; otherwise the mount becomes a new,
// empty volume, and only after a person said that the folder holds nothing but data.

// outside reports whether a cleaned relative source leaves the project.
func outside(folder string) bool { return folder == ".." || strings.HasPrefix(folder, "../") }

func looksLikeFile(p string) bool {
	last := pathpkg.Base(p)
	return strings.Contains(last, ".") || slices.Contains([]string{"Caddyfile", "Dockerfile", "Makefile", "htpasswd", "passwd", "crontab"}, last)
}

// neverOffered says why a mount cannot become an empty volume, or "". made: the service
// exists, so it has a page to put a config file on.
func neverOffered(v Volume, made bool) string {
	switch {
	case v.Folder == ".":
		return "the project folder itself cannot be a volume: it holds the files of the project, and none of them are read"
	case outside(v.Folder):
		return "the folder is outside the project: nothing is read from this server's disks (name a volume for it)"
	case looksLikeFile(v.Folder) || looksLikeFile(v.Target):
		if !made {
			return "this looks like a file: take the line out, apply, then add the config file on the service page; if it is a folder, name a volume for it in the file"
		}
		return "this looks like a file: put its contents in a config file on the service page; if it is a folder, name a volume for it in the file"
	case v.ReadOnly:
		return "a read-only folder holds settings or code, which a new volume would not have: put its files in config files on the service page, or build them into the image"
	}
	return ""
}

// above reports whether a source is a folder that holds the project: "..", "../..".
func above(folder string) bool { return strings.Trim(folder, "./") == "" && outside(folder) }

// overlaps: the same folder, or one inside the other.
func overlaps(a, b string) bool {
	return above(a) && !outside(b) || above(b) && !outside(a) || a == b || a == "." && !outside(b) || b == "." && !outside(a) || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// folderProblems judges the folder mounts that would become a new volume (wanted). Each is
// checked against every folder mount of the file, also those that stay: two mounts never
// share a volume, and they must not seem to.
func folderProblems(services []Service, wanted func(service string, v Volume) bool, made func(service string) bool) []Problem {
	var out []Problem
	for _, s := range services {
		for _, v := range s.Volumes {
			if v.Folder == "" || !wanted(s.Name, v) {
				continue
			}
			reason := ""
			for _, o := range services {
				for _, w := range o.Volumes {
					if reason == "" && w.Folder != "" && (o.Name != s.Name || w.Target != v.Target) && overlaps(v.Folder, w.Folder) {
						reason = fmt.Sprintf("the folder %s, or one inside it, is also mounted in %s at %s: a volume belongs to one mount, so they would not share the data", clip(v.Folder, 80), o.Name, clip(w.Target, 80))
					}
				}
			}
			if reason == "" {
				reason = neverOffered(v, made(s.Name))
			}
			if reason != "" {
				out = append(out, Problem{Path: v.Path, Reason: reason})
			}
		}
	}
	return out
}

// folderWords is what the person reads before saying that a folder holds only data. kept:
// a volume of that name is still there from before.
func folderWords(kept bool) string {
	if kept {
		return "The volume kept from before comes back, with its old data. " + noneOfTheFolder
	}
	return "A new volume. It starts with what the image has at that path, and with nothing from your folder. Settings and password files in it will be missing, and the app may start with its defaults."
}

const noneOfTheFolder = "Nothing from your folder is added. Settings and password files that are only in your folder will be missing, and the app may start with its defaults."

// mountedAt is the other target at which the app has the volume of this name, or "". The
// name a folder's volume gets may be one the app already uses.
func (s *servicePlan) mountedAt(v Volume) string {
	for _, k := range slices.Sorted(maps.Keys(s.p)) {
		at, ok := strings.CutPrefix(k, sVolume)
		if !ok || at == v.Target {
			continue
		}
		if name, bind, _ := splitMount(s.p[k]); !bind && name == v.Name {
			return at
		}
	}
	return ""
}

// onePlace refuses answers that would leave one volume at two targets, before anything is
// changed.
func (sp *stackPlan) onePlace(use func(service, setting string) string) error {
	for _, s := range sp.services {
		if !s.exists || s.built {
			continue
		}
		t := target(s.f, s.p, s.changes, func(setting string) string { return use(s.svc.Name, setting) })
		at := map[string]string{}
		for _, k := range slices.Sorted(maps.Keys(t)) {
			to, ok := strings.CutPrefix(k, sVolume)
			if !ok {
				continue
			}
			name, bind, _ := splitMount(t[k])
			if bind {
				continue
			}
			if other, twice := at[name]; twice {
				return actions.InvalidInput("choices: in %s the volume %s cannot be at %s and at %s: a volume is at one place, so take the file's side for both", s.svc.Name, name, clip(other, 80), clip(to, 80))
			}
			at[name] = to
		}
	}
	return nil
}

// keepMounted leaves what the app already has where the file mounts a folder, a volume or a
// config file, and says so. It comes before the comparison.
func keepMounted(one *servicePlan, st *Stack, configs []string) {
	for _, v := range one.svc.Volumes {
		if v.Folder == "" {
			continue
		}
		key := sVolume + v.Target
		var words string
		switch has := one.p[key]; {
		case has != "":
			one.f[key] = has
			words = "the app keeps its own; the file's folder is not used"
			if one.last != nil && one.last.Folders[v.Target] != "" && one.last.Folders[v.Target] != v.Folder {
				words = "the app keeps its volume; the new folder " + clip(v.Folder, 80) + " is not used"
			}
			if _, _, ro := splitMount(has); v.ReadOnly && !ro {
				words += ". The app's setting stays: it is writable"
			}
		case slices.Contains(configs, v.Target):
			delete(one.f, key)
			words = "a config file is mounted there: it stays, and the file's own copy is not used"
		default:
			continue
		}
		if one.stays == nil {
			one.stays = map[string]bool{}
		}
		one.stays[v.Target] = true
		st.Notes = slices.DeleteFunc(st.Notes, func(n Note) bool { return n.Path == v.Path })
		st.Notes = append(st.Notes, Note{Path: v.Path, Text: words})
	}
}

// configPaths are where the app has config files.
func configPaths(s *stepper, ref string) ([]string, error) {
	got, err := s.run("services.files_get", map[string]any{"service": ref})
	if err != nil {
		return nil, err
	}
	files, ok := got.(deploy.FilesGetOut)
	if !ok {
		return nil, fmt.Errorf("compose: unexpected services.files_get output")
	}
	var out []string
	for _, f := range files.Files {
		out = append(out, f.Path)
	}
	return out, nil
}

// wants reports whether applying would mount a new volume for the folder: the app has
// nothing there, and the comparison does not keep it that way.
func (s *servicePlan) wants(v Volume) bool {
	if s.built || s.leftOut() || s.stays[v.Target] {
		return false
	}
	return !s.exists || slices.ContainsFunc(s.changes, func(c Change) bool { return c.Setting == sVolume+v.Target && c.Kind != KindKeep })
}

// askFolders refuses the folders that are never offered and turns the others into the
// question only a person answers.
func (sp *stackPlan) askFolders() []Problem {
	byName := map[string]*servicePlan{}
	for _, s := range sp.services {
		byName[s.svc.Name] = s
	}
	problems := folderProblems(sp.stack.Services,
		func(service string, v Volume) bool { return byName[service].wants(v) },
		func(service string) bool { return byName[service].exists })
	if len(problems) > 0 {
		return problems
	}
	// The words of each question are about the volume as it will be: new, kept, or one that
	// leaves another target.
	words := map[string]string{}
	for _, s := range sp.services {
		for _, v := range s.svc.Volumes {
			if v.Folder == "" || !s.wants(v) {
				continue
			}
			key := s.svc.Name + "\x00" + v.Target
			from := s.mountedAt(v)
			if from == "" {
				words[key] = folderWords(s.detached[v.Name])
				continue
			}
			i := slices.IndexFunc(s.changes, func(c Change) bool { return c.Setting == sVolume+from })
			switch moves := "The volume " + v.Name + ", now at " + clip(from, 80) + ", moves here with its data"; {
			case i < 0 || s.changes[i].Kind == KindKeep && len(s.changes[i].Options) == 0:
				problems = append(problems, Problem{Path: v.Path, Reason: fmt.Sprintf("the volume %s is mounted at %s and stays there: a volume is at one place. Name a volume for this folder in the file, or remove the mount at %s on the service page", v.Name, clip(from, 80), clip(from, 80))})
			case s.changes[i].Kind == KindChange:
				words[key] = moves + ". " + noneOfTheFolder
			default:
				words[key] = moves + " only if the file's side is taken for " + clip(from, 80) + "; it cannot be at both places. " + noneOfTheFolder
			}
		}
	}
	if len(problems) > 0 {
		return problems
	}
	for _, s := range sp.services {
		for _, v := range s.svc.Volumes {
			if v.Folder == "" || s.built || s.stays[v.Target] {
				continue
			}
			if !s.wants(v) {
				if s.exists {
					sp.stack.Notes = slices.DeleteFunc(sp.stack.Notes, func(n Note) bool { return n.Path == v.Path })
					sp.stack.Notes = append(sp.stack.Notes, Note{Path: v.Path, Text: "the app has nothing there and the file says what it said before: it stays so"})
				}
				continue
			}
			q := Change{Setting: sVolume + v.Target, Kind: KindConflict, Options: []string{UseEmpty}, File: clip(v.Folder, maxShown), Note: words[s.svc.Name+"\x00"+v.Target]}
			if i := slices.IndexFunc(s.changes, func(c Change) bool { return c.Setting == q.Setting }); i >= 0 {
				s.changes[i] = q
			} else {
				s.changes = append(s.changes, q)
			}
		}
	}
	return nil
}

// folderSources are the folders the file mounts, by target: the record keeps them, so that
// a changed one is said.
func folderSources(s Service) map[string]string {
	var out map[string]string
	for _, v := range s.Volumes {
		if v.Folder != "" {
			if out == nil {
				out = map[string]string{}
			}
			out[v.Target] = v.Folder
		}
	}
	return out
}
