package compose

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Docker-Hunterpedia/serverdock/internal/autoupdate"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
)

// The second apply (plan 0044, section B). Every setting of a service is compared three
// ways: L, what the file said when it was last applied; F, the file now; P, the app now.
// A state is a flat map from setting to its value in one canonical form; "" is "absent",
// which is a value like any other.

// state is one service's settings, F or P.
type state map[string]string

// Setting keys. The env and volume keys end in the variable's name and the mount's target.
const (
	sImage   = "image"
	sCommand = "command"
	sPort    = "container_port"
	sPublic  = "public_port"
	sGrace   = "stop_grace_s"
	sMemory  = "memory_mb"
	sCPUs    = "cpus_milli"
	sNNP     = "no_new_privileges"
	sEnv     = "env."
	sVolume  = "volume:"
	// The run options, the copies and the health check's kind.
	sEntrypoint = "entrypoint"
	sUser       = "user"
	sWorkdir    = "working_dir"
	sInit       = "init"
	sShm        = "shm_mb"
	sCheck      = "healthcheck"
	sReplicas   = "replicas"
	// sHealth is what a deploy waits for: "container", a kind chosen on the service page,
	// or "" for the default.
	sHealth = "health"
	// Keys of the view of what a file changes only: never in a state.
	sSource  = "source"
	sPorts   = "ports"
	sEnvFile = "env_file"
	// sService is not a setting: it asks about a service that was applied and is gone.
	sService = "service"
)

// defaultGraceS is what services.create sets when the file says nothing.
const defaultGraceS = 10

// applied is L of one service. Complete: a setting that is not in Vals was absent in the
// file. Otherwise (a failure part-way through) a setting that is not in Vals is unknown.
type applied struct {
	Complete bool  `json:"complete,omitempty"`
	Vals     state `json:"vals,omitempty"`
	// Unknown are settings a missing variable went into: what the file said of them was
	// never seen.
	Unknown []string `json:"unknown,omitempty"`
	// LeftOut: the person chose not to create the deleted service again.
	LeftOut bool `json:"left_out,omitempty"`
	// Folders are the project folders the file mounted, by target.
	Folders map[string]string `json:"folders,omitempty"`
	// Secret are the variables that were secret, also while their value is empty or they are
	// left out: an app cannot hold an empty secret, so only this says it.
	Secret []string `json:"secret,omitempty"`
	// File is what else the file said, for the view of what a file changes. nil: it was
	// applied before this was recorded.
	File *appliedFile `json:"file,omitempty"`
}

// appliedFile is nothing of the comparison of an apply.
type appliedFile struct {
	// Ports are the published ports besides the web one, EnvFiles the files env_file named.
	Ports    []string `json:"ports,omitempty"`
	EnvFiles []string `json:"env_files,omitempty"`
	// Written is, by setting, a hash of the text as written where it names a variable.
	Written map[string]string `json:"written,omitempty"`
}

func writtenHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// otherPorts are the published ports of a service besides its web one.
func otherPorts(s Service) []string {
	var out []string
	web := false
	for _, p := range s.Ports {
		if p.Published == 0 {
			continue
		}
		if !web && p.Protocol == "tcp" && p.HostIP == "" && p.Published == s.PublicPort && p.Target == s.ContainerPort {
			web = true
			continue
		}
		out = append(out, portText(p.HostIP, p.Published, p.Target, p.Protocol))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func portText(ip string, published, target int, proto string) string {
	if ip != "" {
		ip += " "
	}
	return ip + strconv.Itoa(published) + " -> " + strconv.Itoa(target) + "/" + proto
}

func fileRecord(s Service) *appliedFile {
	out := &appliedFile{Ports: otherPorts(s), EnvFiles: s.EnvFiles}
	for k, v := range s.AsWritten {
		if out.Written == nil {
			out.Written = map[string]string{}
		}
		out.Written[k] = writtenHash(v)
	}
	return out
}

func (a *applied) lookup(key string) (string, bool) {
	if a == nil || slices.Contains(a.Unknown, key) {
		return "", false
	}
	v, ok := a.Vals[key]
	return v, ok || a.Complete
}

func itoa(n int) string {
	if n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

func argvValue(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	b, _ := json.Marshal(argv)
	return string(b)
}

func valueArgv(s string) []string {
	out := []string{}
	if s != "" {
		_ = json.Unmarshal([]byte(s), &out)
	}
	return out
}

// An env value keeps its secrecy: "s" or "p", a NUL, the value.
func envValue(value string, secret bool) string {
	if secret {
		return "s\x00" + value
	}
	return "p\x00" + value
}

func splitEnv(s string) (value string, secret bool) {
	flag, value, _ := strings.Cut(s, "\x00")
	return value, flag == "s"
}

func checkValue(h *policy.HealthCheck) string {
	if h == nil {
		return ""
	}
	b, _ := json.Marshal(h.Filled())
	return string(b)
}

func valueCheck(s string) *policy.HealthCheck {
	if s == "" {
		return nil
	}
	h := &policy.HealthCheck{}
	_ = json.Unmarshal([]byte(s), h)
	return h
}

// runSettings are the settings that services.set_run_options saves together.
var runSettings = []string{sEntrypoint, sUser, sWorkdir, sInit, sShm, sCheck}

func setRun(st state, entrypoint []string, user, workdir string, init bool, shm int, check *policy.HealthCheck) {
	st[sEntrypoint], st[sUser], st[sWorkdir], st[sShm], st[sCheck] = argvValue(entrypoint), user, workdir, itoa(shm), checkValue(check)
	if init {
		st[sInit] = "true"
	}
}

// copies: one is what a service has without saying.
func copies(n int) string {
	if n <= 1 {
		return ""
	}
	return strconv.Itoa(n)
}

func imageValue(ref string) string {
	if p, err := policy.PullRef(ref); err == nil {
		return p
	}
	return ref
}

// A volume is its name, a bind mount "bind", a NUL and its path; ":ro" ends a read-only one.
func mountValue(source string, bind, ro bool) string {
	if bind {
		source = "bind\x00" + source
	}
	if ro {
		source += "\x00ro"
	}
	return source
}

func splitMount(s string) (source string, bind, ro bool) {
	s, ro = strings.CutSuffix(s, "\x00ro")
	s, bind = strings.CutPrefix(s, "bind\x00")
	return s, bind, ro
}

// fileState is F: what the file says about one service.
func fileState(s Service) state {
	f := state{
		sImage: imageValue(s.Image), sCommand: argvValue(s.Command),
		sPort: itoa(s.ContainerPort), sPublic: itoa(s.PublicPort),
		sGrace: strconv.Itoa(defaultGraceS), sMemory: itoa(s.MemoryMB), sCPUs: itoa(s.CPUsMilli),
	}
	if s.StopGraceS >= 0 {
		f[sGrace] = strconv.Itoa(s.StopGraceS)
	}
	if s.NoNewPrivileges {
		f[sNNP] = "true"
	}
	for _, e := range s.Env {
		f[sEnv+e.Name] = envValue(e.Value, e.Secret)
	}
	for _, v := range s.Volumes {
		f[sVolume+v.Target] = mountValue(v.Name, false, v.ReadOnly)
	}
	setRun(f, s.Entrypoint, s.User, s.WorkingDir, s.Init, s.ShmMB, s.Healthcheck)
	f[sReplicas] = copies(s.Replicas)
	if s.Healthcheck != nil {
		f[sHealth] = deploy.HealthContainer
	}
	return f
}

// appState is P: what the app has now. vars are services.env_get's; values hold every
// variable's value, the secret ones too: nothing of it is logged or returned.
func appState(so deploy.ServiceOut, vars []deploy.EnvVarOut, values map[string]string) state {
	p := state{
		sImage: imageValue(so.ImageRef), sCommand: argvValue(so.Command),
		sGrace: strconv.Itoa(so.StopGraceS), sMemory: itoa(so.MemoryMB), sCPUs: itoa(so.CPUsMilli),
	}
	if so.ContainerPort != nil {
		p[sPort] = itoa(*so.ContainerPort)
	}
	if so.PublicPort != nil {
		p[sPublic] = itoa(*so.PublicPort)
	}
	if so.NoNewPrivileges {
		p[sNNP] = "true"
	}
	for _, v := range vars {
		p[sEnv+v.Name] = envValue(values[v.Name], v.Secret)
	}
	for _, v := range so.Volumes {
		if v.Kind == policy.MountBind {
			p[sVolume+v.Target] = mountValue(v.Path, true, v.ReadOnly)
		} else {
			p[sVolume+v.Target] = mountValue(v.Name, false, v.ReadOnly)
		}
	}
	if r := so.Run; r != nil {
		setRun(p, r.Entrypoint, r.User, r.WorkingDir, r.Init, r.ShmMB, r.Healthcheck)
	}
	p[sReplicas] = copies(so.Replicas)
	if so.Health.Kind != defaultHealth(so.ContainerPort != nil) {
		p[sHealth] = so.Health.Kind
	}
	return p
}

// defaultHealth is the kind services.create gives a service.
func defaultHealth(port bool) string {
	if port {
		return "tcp"
	}
	return "running"
}

// Kinds of a Change.
const (
	KindChange   = "change"   // the file's value is taken
	KindKeep     = "keep"     // the app's value stays
	KindConflict = "conflict" // the person chooses
)

// Uses of a Choice.
const (
	UseKeep = "keep"
	UseFile = "file"
	// UseEmpty answers one question only: that a mounted folder of the project holds only
	// data, so that an empty volume may take its place.
	UseEmpty = "empty"
)

// Change is one setting where the app and the file differ. A secret value is never part of
// it.
type Change struct {
	Setting string   `json:"setting" doc:"image, command, env.NAME, volume:/path, ...; \"service\" for a service that was deleted"`
	Kind    string   `json:"kind" doc:"change: the file's value is taken; keep: the app's stays; conflict: choose"`
	App     string   `json:"app" doc:"the value the app has now; empty: not set"`
	File    string   `json:"file" doc:"the file's value; empty: not set"`
	Secret  bool     `json:"secret,omitempty" doc:"the values differ and are not shown"`
	Options []string `json:"options,omitempty" doc:"keep, file: a conflict needs one of them; a kept setting that has them keeps the app's unless file is chosen (of \"service\": keep leaves it out, file creates it again, empty)"`
	Note    string   `json:"note,omitempty"`
}

const noValue = "no value was given; the app keeps its own"

// keepUnset makes every change that only comes from a variable without a value keep what the
// app has; emptying it is a choice.
func keepUnset(changes []Change, p state, unset map[string][]string) {
	for i, c := range changes {
		if _, lacks := unset[c.Setting]; lacks && p[c.Setting] != "" && !(c.Kind == KindKeep && c.Options == nil && c.Setting != sPort) {
			changes[i].Kind, changes[i].Options, changes[i].Note = KindKeep, []string{UseKeep, UseFile}, noValue
		}
	}
}

// keepSecret sees that a file does not take secrecy away. Where the app has a value, the app
// decides: a secret one stays secret, and a plain one was made or kept plain by a person.
// Where it has none (empty and plain, absent, or a deleted service) the record decides: what
// the file said last, and the names it marks. An empty value holds nothing and stays as it is.
func keepSecret(one *servicePlan, st *Stack) {
	env := slices.Clone(one.svc.Env)
	for i, e := range env {
		if e.Secret || e.Value == "" {
			continue
		}
		key := sEnv + e.Name
		app, secret := splitEnv(one.p[key])
		why := "it is secret on the app. To make it plain, change it on the service page"
		if !secret && app == "" && one.last != nil {
			last, _ := one.last.lookup(key)
			_, secret = splitEnv(last)
			secret = secret || slices.Contains(one.last.Secret, e.Name)
			why = "it was secret before, and the app has no value now. To make it plain, give it a plain value on the service page"
			if !one.exists {
				why = "it was secret before, and there is no app now. To make it plain, give it a plain value on the service page once the service is made"
			}
		}
		if !secret {
			continue
		}
		env[i].Secret = true
		one.f[key] = envValue(e.Value, true)
		st.Notes = append(st.Notes, Note{Path: "services." + one.svc.Name + ".environment." + e.Name,
			Text: "stays secret: " + why})
	}
	one.svc.Env = env
}

// secretNames are the variables the record marks as secret: those that were marked, or are
// secret in the file, on the app or in the last record, but for one a person has since given a
// plain value on the app.
func secretNames(one *servicePlan) []string {
	names := map[string]bool{}
	states := []state{one.f, one.p}
	if one.last != nil {
		states = append(states, one.last.Vals)
		for _, n := range one.last.Secret {
			names[n] = true
		}
	}
	for _, st := range states {
		for k, v := range st {
			if n, ok := strings.CutPrefix(k, sEnv); ok {
				if _, secret := splitEnv(v); secret {
					names[n] = true
				}
			}
		}
	}
	for n := range names {
		if value, secret := splitEnv(one.p[sEnv+n]); value != "" && !secret {
			delete(names, n)
		}
	}
	return slices.Sorted(maps.Keys(names))
}

// keepNotPasted is for an app that exists while an env_file of its service was not pasted:
// what the app has from it is unknown to this file, so it stays unless the person says
// otherwise, and the record keeps what it knew. A name under environment is the file's.
func keepNotPasted(one *servicePlan) {
	if len(one.svc.NotPasted) == 0 {
		return
	}
	unset := map[string][]string{}
	maps.Copy(unset, one.svc.Unset)
	lack := clip(strings.Join(one.svc.NotPasted, ", "), 160) + " was not pasted"
	for k, v := range one.p {
		name, ok := strings.CutPrefix(k, sEnv)
		if ok && v != "" && !slices.Contains(one.svc.Written, name) {
			unset[k] = []string{}
		}
	}
	for i, c := range one.changes {
		if names, ok := unset[c.Setting]; ok && len(names) == 0 && !(c.Kind == KindKeep && c.Options == nil) {
			note := lack + "; the app keeps its own"
			if one.f[c.Setting] != "" { // another file of the service set it, and the missing one may have a say
				note = lack + ", so this may not be the file's value; the app keeps its own"
			}
			one.changes[i].Kind, one.changes[i].Options, one.changes[i].Note = KindKeep, []string{UseKeep, UseFile}, note
		}
	}
	one.svc.Unset = unset
}

// toRecord is what the last applied record gets for a service: the file's values, but for a
// setting a missing variable went into and the app kept, what the record had, or nothing
// known.
func toRecord(f, p state, last *applied, unset map[string][]string, choice func(string) string) applied {
	out := applied{Complete: true, Vals: maps.Clone(f)}
	for _, k := range slices.Sorted(maps.Keys(unset)) {
		if p[k] == "" || choice(k) == UseFile {
			continue
		}
		if v, ok := last.lookup(k); !ok {
			out.Unknown = append(out.Unknown, k)
			delete(out.Vals, k)
		} else if v == "" {
			delete(out.Vals, k)
		} else {
			out.Vals[k] = v
		}
	}
	return out
}

func shown(key, v string) string { return clip(words(key, v), maxShown) }

const maxShown = 200

// apart is how two different values are shown: never as the same text, which would leave a
// person to choose between two things that look alike.
func apart(key, p, f string) (string, string) {
	a, b := words(key, p), words(key, f)
	if a == b { // they differ in something the words leave out, such as where arguments end
		a, b = p, f
	}
	if clip(a, maxShown) != clip(b, maxShown) {
		return clip(a, maxShown), clip(b, maxShown)
	}
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	from := max(0, i-60)
	for from > 0 && from < len(a) && !utf8.RuneStart(a[from]) {
		from--
	}
	x, y := "…"+clip(a[from:], maxShown), "…"+clip(b[from:], maxShown)
	if x == y { // only in characters that are not printed
		x, y = clip(strconv.Quote(a[from:]), maxShown), clip(strconv.Quote(b[from:]), maxShown)
	}
	return x, y
}

func words(key, v string) string {
	switch {
	case v == "":
		return ""
	case strings.HasPrefix(key, sEnv):
		val, _ := splitEnv(v)
		return val
	case strings.HasPrefix(key, sVolume):
		source, bind, ro := splitMount(v)
		if bind {
			source = "the host folder " + source
		}
		if ro {
			source += " (read only)"
		}
		return source
	case key == sCheck:
		h := valueCheck(v)
		line := h.Shell
		if line == "" {
			line = strings.Join(h.Command, " ")
		}
		return fmt.Sprintf("%s (every %ds, timeout %ds, %d retries, start period %ds)", line, h.IntervalS, h.TimeoutS, h.Retries, h.StartPeriodS)
	}
	return v
}

func change(key, kind, p, f string, secret bool) Change {
	c := Change{Setting: key, Kind: kind}
	if strings.HasPrefix(key, sEnv) {
		for _, v := range []string{p, f} {
			if _, s := splitEnv(v); s {
				secret = true
			}
		}
	}
	if secret {
		c.Secret, c.Note = true, "the value differs"
		was, _ := splitEnv(p)
		is, _ := splitEnv(f)
		switch {
		case p == "":
			c.Note = "not set on the app"
		case f == "":
			c.Note = "not set in the file"
		case is == "":
			c.Note = "empty in the file"
		case was == "":
			c.Note = "empty on the app"
		}
	} else {
		c.App, c.File = apart(key, p, f)
	}
	if kind == KindConflict {
		c.Options = []string{UseKeep, UseFile}
	}
	return c
}

// compare lists every setting where P differs from F, with what becomes of it. l is nil
// when L is unknown: then every difference is a conflict.
func compare(f, p state, l *applied) []Change {
	keys := map[string]bool{}
	for _, s := range []state{f, p} {
		for k := range s {
			keys[k] = true
		}
	}
	var out []Change
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		fv, pv := f[k], p[k]
		if fv == pv || k == sHealth && fv == "" && pv != deploy.HealthContainer {
			continue // a check chosen on the service page is not the file's to take away
		}
		lv, known := l.lookup(k)
		kind := KindConflict
		switch {
		// The app runs a newer version than the file asks for, which it got by itself
		// (ADR 0024): it stays.
		case k == sImage && newer(pv, fv) && !(known && pv == lv):
			kind = KindKeep
		case known && pv == lv:
			kind = KindChange
		case known && fv == lv:
			kind = KindKeep
		}
		secret := false
		if strings.HasPrefix(k, sEnv) && known {
			_, secret = splitEnv(lv)
		}
		c := change(k, kind, pv, fv, secret)
		if k == sImage && kind == KindKeep && newer(pv, fv) {
			c.Note = "the app runs a newer version than the file: it stays"
		}
		if k == sPort && fv == "" && kind != KindKeep {
			c.Kind, c.Options, c.Note = KindKeep, nil, "a Compose file cannot take a port away: it stays"
		}
		// The copies of an app that exists are never raised, but for those no apply has set
		// yet: a first apply that failed before them.
		if k == sReplicas && atLeastOne(fv) > atLeastOne(pv) && known {
			c.Kind, c.Options, c.Note = KindKeep, nil, "a file never raises the copies of an app that exists: change them on the service page"
		}
		if strings.HasPrefix(k, sVolume) && pv != "" && c.Kind != KindKeep {
			c.Note = "no data is deleted: a volume that is no longer mounted is kept"
		}
		out = append(out, c)
	}
	return out
}

func atLeastOne(v string) int {
	n, _ := strconv.Atoi(v)
	return max(n, 1)
}

// Newer reports whether image a is a later version of the same repository than b.
func Newer(a, b string) bool { return newer(a, b) }

// newer is Newer.
func newer(a, b string) bool {
	if !policy.SameRepository(a, b) {
		return false
	}
	ra, _ := policy.ParseRef(a)
	rb, _ := policy.ParseRef(b)
	va, ok := autoupdate.ParseVersionTag(ra.Tag)
	vb, ok2 := autoupdate.ParseVersionTag(rb.Tag)
	return ok && ok2 && va.Suffix == vb.Suffix && slices.Compare(va.Parts, vb.Parts) > 0
}

// target is what the app gets: P, with the file's value for every change and for every
// conflict where the person chose the file.
func target(f, p state, changes []Change, choice func(setting string) string) state {
	t := maps.Clone(p)
	for _, c := range changes {
		if c.Kind == KindChange || len(c.Options) > 0 && (choice(c.Setting) == UseFile || choice(c.Setting) == UseEmpty) {
			if v := f[c.Setting]; v != "" {
				t[c.Setting] = v
			} else {
				delete(t, c.Setting)
			}
		}
	}
	return t
}

// differ reports whether any of the settings differs between a and b; a key ending in "."
// or ":" stands for every setting that starts with it.
func differ(a, b state, settings ...string) bool {
	match := func(k string) bool {
		return slices.ContainsFunc(settings, func(s string) bool {
			return k == s || (strings.HasSuffix(s, ".") || strings.HasSuffix(s, ":")) && strings.HasPrefix(k, s)
		})
	}
	for _, s := range []state{a, b} {
		for k := range s {
			if match(k) && a[k] != b[k] {
				return true
			}
		}
	}
	return false
}

// record folds the settings that were saved into L: the new L says what the file said about
// them. Without all settings saved, a setting that is not recorded stays unknown.
func record(old *applied, f state, saved []string) applied {
	out := applied{Vals: state{}}
	if old != nil {
		for _, k := range old.Unknown {
			if !differ(state{k: "x"}, state{}, saved...) {
				out.Unknown = append(out.Unknown, k)
			}
		}
	}
	if old != nil {
		out.Complete, out.Vals = old.Complete, maps.Clone(old.Vals)
		if out.Vals == nil {
			out.Vals = state{}
		}
	}
	keys := map[string]bool{}
	for _, s := range []state{f, out.Vals} {
		for k := range s {
			keys[k] = true
		}
	}
	for k := range keys {
		if differ(state{k: "x"}, state{}, saved...) {
			out.Vals[k] = f[k] // "" says: absent in the file
		}
	}
	// A fixed setting the file leaves out is absent, not unknown.
	for _, k := range saved {
		if !strings.HasSuffix(k, ".") && !strings.HasSuffix(k, ":") {
			out.Vals[k] = f[k]
		}
	}
	return out
}
