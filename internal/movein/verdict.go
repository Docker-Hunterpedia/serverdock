package movein

import (
	"slices"
	"strings"
)

// The verdict for each app (D7): one word, the reasons, and what is needed for each.

// Verdict is the word for one app.
type Verdict string

// The words, from best to worst.
const (
	Moves    Verdict = "moves"     // moves by itself
	NeedsYou Verdict = "needs_you" // needs something from the person
	Stays    Verdict = "stays"     // stays outside ServerDock
)

// SignIn is whether a host has a sign-in in front of it.
type SignIn string

// The answers. There is no "open": SignInNone only says that nothing shows a sign-in.
const (
	SignInRequired SignIn = "required"  // a source shows a rule
	SignInUnknown  SignIn = "not_known" // it cannot be told; a login has to be set
	SignInNone     SignIn = "none_found"
)

// Reason is one finding about an app: a code, what was found and what is needed.
type Reason struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// AppVerdict is the verdict of one app.
type AppVerdict struct {
	ID      string   `json:"id"`
	Verdict Verdict  `json:"verdict"`
	Reasons []Reason `json:"reasons,omitempty"`
}

// HostVerdict is one host name with what is known about its sign-in.
type HostVerdict struct {
	Name string `json:"name"`
	// Apps are all the apps the name leads to, by any of its paths.
	Apps []string `json:"apps,omitempty"`
	// Unmatched says that a rule of the name leads to no app that is known. Such a name
	// gets its own line, and unless nothing shows a sign-in no app moves by itself.
	Unmatched bool   `json:"unmatched,omitempty"`
	SignIn    SignIn `json:"sign_in"`
	// ForwardAuth says that moving the host without the rule is refused until another
	// protection is set.
	ForwardAuth bool `json:"forward_auth,omitempty"`
}

// HostFacts are the inputs of the sign-in question beside the report.
type HostFacts struct {
	// Records are the host rules of the old panel's database; nil: the records were not
	// read. An empty list means they were read and hold no host.
	Records []Host
	// Answers is what the old proxy said for each host name without a login. A name that
	// is not in it was not asked.
	Answers map[string]Answer
}

// SignIns puts the rules of all sources together for each host name. One source that shows a
// rule is enough; nothing that cannot be told is read as "no sign-in".
func SignIns(r Report, f HostFacts) []HostVerdict {
	known := map[string]bool{}
	for _, a := range r.Apps {
		known[a.ID] = true
	}
	type seen struct {
		v                               HostVerdict
		proxy, records, locked, unclear bool
	}
	byName := map[string]*seen{}
	var order []string
	add := func(h Host) {
		name := strings.ToLower(h.Name)
		s := byName[name]
		if s == nil {
			s = &seen{v: HostVerdict{Name: name}}
			byName[name] = s
			order = append(order, name)
		}
		if h.Source == SourceRecords {
			s.records = true
		} else {
			s.proxy = true
		}
		switch {
		case !known[h.App]:
			s.v.Unmatched = true
		case !slices.Contains(s.v.Apps, h.App):
			s.v.Apps = append(s.v.Apps, h.App)
		}
		s.unclear = s.unclear || h.OtherLock
		for _, l := range h.Locks {
			switch l {
			case LockBasicAuth:
				s.locked = true
			case LockForwardAuth:
				s.locked, s.v.ForwardAuth = true, true
			case LockRedirect, LockStripPrefix:
			default:
				// Also an address list: our route would open the app to everybody.
				s.unclear = true
			}
		}
	}
	for _, h := range r.Hosts {
		add(h)
	}
	for _, h := range f.Records {
		h.Source = SourceRecords
		add(h)
	}
	slices.Sort(order)
	out := make([]HostVerdict, 0, len(order))
	for _, name := range order {
		s := byName[name]
		a, asked := f.Answers[name]
		refused := a.Status == 401 || a.Status == 403 || a.RedirectHost != "" && a.RedirectHost != name
		switch {
		case s.locked:
			s.v.SignIn = SignInRequired
		case s.unclear, !r.ProxyRead,
			f.Records != nil && s.proxy != s.records, // a rule in one place and not in the other
			!asked, !a.Answered, refused, a.Status == 407, a.Status >= 500:
			s.v.SignIn = SignInUnknown
		default:
			s.v.SignIn = SignInNone
		}
		out = append(out, s.v)
	}
	return out
}

// Verdicts gives each app its word. records are by app id; an app without one is judged
// from Docker alone.
func Verdicts(r Report, records map[string]Record, f HostFacts) []AppVerdict {
	writers := map[string]int{}
	for _, a := range r.Apps {
		for _, v := range writtenVolumes(a) {
			writers[v]++
		}
	}
	hosts := SignIns(r, f)
	out := make([]AppVerdict, 0, len(r.Apps))
	for _, a := range r.Apps {
		v := AppVerdict{ID: a.ID, Verdict: Moves}
		add := func(word Verdict, code, text string) {
			if word == Stays || v.Verdict == Moves {
				v.Verdict = word
			}
			if !slices.ContainsFunc(v.Reasons, func(x Reason) bool { return x.Code == code }) {
				v.Reasons = append(v.Reasons, Reason{Code: code, Text: text})
			}
		}

		for _, x := range []struct {
			has        bool
			code, text string
		}{
			{a.Privileged, "privileged", "It runs privileged. ServerDock does not give that to a container."},
			{a.Devices, "devices", "It uses a device of the server."},
			{a.CapAdd, "capabilities", "It asks for extra capabilities."},
			{a.DockerSocket, "docker_socket", "It uses the Docker socket."},
			{a.HostNetwork, "host_network", "It uses the server's own network."},
		} {
			if x.has {
				add(Stays, x.code, x.text)
			}
		}
		for _, vol := range writtenVolumes(a) {
			if writers[vol] > 1 {
				add(Stays, "shared_volume", "Another app writes the same volume. ServerDock gives a volume to one app.")
			}
		}

		rec, known := records[a.ID]
		switch {
		case known && rec.Source == "git" && (rec.BuildType == "dockerfile" || rec.BuildType == "static"):
			add(NeedsYou, "connect_git", "Built from Git. Connect Git.")
		case known && rec.Source != "image":
			add(NeedsYou, "build", "ServerDock cannot build it this way. Give a Dockerfile, or a ready image in a registry.")
		case !known && a.FromRegistry != Yes:
			add(NeedsYou, "source_unknown", "Its image did not come from a registry, and where it was built from is not known yet. Read the old panel's records, or give a ready image.")
		}
		if known && rec.NeedsLogin {
			add(NeedsYou, "registry_login", "The image is private. Give the registry's login.")
		}
		for _, m := range a.Mounts {
			if m.Type == "bind" && !panelFile(m.Source) && m.Source != dockerSocket {
				add(NeedsYou, "bind", "It uses a folder of this server. Allow the folder, or leave the app.")
			}
		}
		for _, h := range hosts {
			if !slices.Contains(h.Apps, a.ID) {
				if h.Unmatched && h.SignIn != SignInNone {
					add(NeedsYou, "unmatched_host", "A host name with a sign-in, or where that is not known, cannot be matched to an app. Check which app it leads to.")
				}
				continue
			}
			switch {
			case h.ForwardAuth:
				add(NeedsYou, "forward_auth", "Another service signs visitors in. Set another protection, or leave the app.")
			case h.SignIn == SignInRequired:
				add(NeedsYou, "set_login", "A host name asks for a sign-in. Set a login.")
			case h.SignIn == SignInUnknown:
				add(NeedsYou, "set_login", "Whether a host name asks for a sign-in is not known. Set a login.")
			}
		}
		for _, h := range slices.Concat(r.Hosts, f.Records) {
			if h.App == a.ID && slices.ContainsFunc(h.Locks, noEqual) {
				add(NeedsYou, "proxy_rule", "A rule of the old proxy has no equal here. Move without it, or leave the app.")
			}
		}
		if a.Copies > 1 || a.Placement {
			v.Reasons = append(v.Reasons, Reason{Code: "one_copy", Text: "There is one copy here."})
		}
		out = append(out, v)
	}
	return out
}

func noEqual(lock string) bool {
	return lock == LockStripPrefix || lock == LockIPAllowList || lock == LockOther
}

const dockerSocket = "/var/run/docker.sock"

// panelFile is a file the old panel wrote for a mount: it moves as a secret config file.
func panelFile(source string) bool {
	for _, root := range []string{"/etc/dokploy/applications/", "/etc/dokploy/compose/"} {
		if rest, ok := strings.CutPrefix(source, root); ok {
			parts := strings.Split(rest, "/")
			if len(parts) >= 3 && parts[1] == "files" && !slices.Contains(parts, "..") {
				return true
			}
		}
	}
	return false
}

func writtenVolumes(a App) []string {
	var out []string
	for _, m := range a.Mounts {
		if m.Type == "volume" && !m.ReadOnly && !slices.Contains(out, m.Source) {
			out = append(out, m.Source)
		}
	}
	return out
}
