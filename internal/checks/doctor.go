package checks

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
	"github.com/Docker-Hunterpedia/serverdock/internal/policy"
	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// The checks `doctor` adds to the install checks (plan 0009 D15). They read files, the
// database (read-only) and the host's mount table; none of them touches the control
// socket or writes anything.

// unitWanted is what `systemctl show serverdock` should print for the settings that
// matter. The values are written from systemd's documented format of `systemctl show`:
// no real dump of it has been taken yet (spike/m7a/evidence/05-probe-v5.txt is a probe of
// the sandbox, not a show dump). See unitprops.go for the open TODO and the fixture
// testdata/systemctl-show-unverified.txt. Step 6a's unit template must keep this table
// true (a test there compares them). Values with no secret in them only: Environment=,
// EnvironmentFile= and ExecStart= are never read. The durations, the system call filter
// and the groups are compared by their own rules (unitprops.go).
func unitWanted() [][2]string {
	return [][2]string{
		{"Type", "notify"}, {"NotifyAccess", "main"}, {"User", "serverdock"}, {"Group", "serverdock"},
		{"StartLimitBurst", "10"},
		{"Restart", "always"}, {"RestartPreventExitStatus", "78"},
		{"NoNewPrivileges", "yes"}, {"ProtectSystem", "strict"}, {"ProtectHome", "read-only"},
		{"PrivateTmp", "yes"}, {"PrivateDevices", "yes"}, {"PrivateIPC", "yes"}, {"RemoveIPC", "yes"},
		{"ProtectProc", "invisible"}, {"NoExecPaths", "/"}, {"ExecPaths", "/var/lib/serverdock/bin"},
		{"ReadWritePaths", "/var/lib/serverdock"},
		{"ProtectKernelTunables", "yes"}, {"ProtectKernelModules", "yes"}, {"ProtectKernelLogs", "yes"},
		{"ProtectControlGroups", "yes"}, {"ProtectHostname", "yes"}, {"ProtectClock", "yes"},
		{"RestrictNamespaces", "yes"}, {"RestrictRealtime", "yes"}, {"RestrictSUIDSGID", "yes"},
		{"LockPersonality", "yes"}, {"MemoryDenyWriteExecute", "yes"},
		{"SystemCallArchitectures", "native"}, {"SystemCallErrorNumber", "1"}, {"UMask", "0077"},
		{"MemoryHigh", "268435456"}, {"MemoryMax", "402653184"}, {"OOMScoreAdjust", "-500"},
		// A helper process killed for memory must not take the panel, and every site, with it.
		{"OOMPolicy", "continue"},
		{"AmbientCapabilities", "cap_net_bind_service"}, {"CapabilityBoundingSet", "cap_net_bind_service"},
		{"RestrictAddressFamilies", "AF_INET AF_INET6 AF_NETLINK AF_UNIX"},
	}
}

// sameSet compares space-separated values without regard to their order.
func sameSet(a, b string) bool {
	x, y := strings.Fields(a), strings.Fields(b)
	sort.Strings(x)
	sort.Strings(y)
	return strings.Join(x, " ") == strings.Join(y, " ")
}

// loadShow runs `systemctl show` once for every property the doctor needs.
func (r *runner) loadShow() (map[string]string, error) {
	if r.showDone {
		return r.show, r.showErr
	}
	r.showDone = true
	if r.env.Run == nil {
		r.showErr = errors.New("no program runner")
		return nil, r.showErr
	}
	props := append([]string{"LoadState", "ActiveState", "SubState", "Result", "MainPID", "ProcSubset"}, unitExtraProps()...)
	for _, kv := range unitWanted() {
		props = append(props, kv[0])
	}
	out, err := r.env.Run.Run(r.ctx, "systemctl", "show", "serverdock", "--property="+strings.Join(props, ","))
	if err != nil && len(out) == 0 {
		r.showErr = err
		return nil, err
	}
	r.show = ParseShow(out)
	return r.show, nil
}

// wantedGroup is the Docker group the checks hold the socket's group against: the one
// named with --docker-group, and in `doctor` the unit's own SupplementaryGroups= (the
// group the install chose), so an install made with --docker-group is not called wrong.
func (r *runner) wantedGroup() string {
	if r.env.DockerGroup != "" || r.env.Mode != ModeDoctor {
		return r.env.DockerGroup
	}
	if show, err := r.loadShow(); err == nil {
		if g := strings.TrimSpace(show["SupplementaryGroups"]); validGroupName(g) {
			return g
		}
	}
	return ""
}

func (r *runner) checkService() []Result {
	res := Result{ID: IDService, Title: "The serverdock service"}
	show, err := r.loadShow()
	if err != nil {
		res.State = Unknown
		res.Detail = "Could not ask systemd about the service (systemctl show failed)."
		return []Result{res}
	}
	state := clean(show["ActiveState"], 20)
	sub := clean(show["SubState"], 20)
	switch {
	case show["LoadState"] == "not-found":
		res.State = Skipped
		res.Detail = "There is no serverdock.service on this host: ServerDock is not installed as a service here."
	case show["ActiveState"] == "active":
		res.State, res.Detail = Ok, "The service is active ("+sub+")."
	case show["ActiveState"] == "failed":
		res.State = Refuse
		res.Detail = "The service has failed (result: " + clean(show["Result"], 30) + ")."
		res.Fix = "See why: sudo serverdock status"
	case show["ActiveState"] == "":
		res.State, res.Detail = Unknown, "systemd did not say whether the service is active."
	default:
		res.State = Warn
		res.Detail = "The service is " + state + " (" + sub + "), not active."
		res.Fix = "Check: sudo serverdock status"
	}
	return []Result{res}
}

// checkUnitOverrides compares the unit's effective settings with ours (SYS-L3): a drop-in
// that weakens a hardening line shows here, as the value systemd really uses.
func (r *runner) checkUnitOverrides() []Result {
	res := Result{ID: IDUnit, Title: titleOf(IDUnit)}
	show, err := r.loadShow()
	if err != nil {
		res.State = Unknown
		res.Detail = "Could not read the service's effective settings (systemctl show failed)."
		return []Result{res}
	}
	if show["LoadState"] == "not-found" {
		res.State, res.Detail = Skipped, "There is no serverdock.service here, so there are no settings to compare."
		return []Result{res}
	}
	var diffs, missing []string
	for _, w := range unitWantedTimes() {
		got, ok := show[w.prop]
		d, parsed := parseTimespan(got)
		switch {
		case !ok || !parsed:
			missing = append(missing, w.prop)
		case d != w.want:
			diffs = append(diffs, fmt.Sprintf("%s is %q, ServerDock's unit sets %q", w.prop, clean(got, 40), showTimespan(w.want)))
		}
	}
	if got, ok := show["SystemCallFilter"]; !ok {
		missing = append(missing, "SystemCallFilter")
	} else if p := syscallFilterProblem(got); p != "" {
		diffs = append(diffs, p)
	}
	// The backup folders root allowed make ReadWritePaths longer, and that is meant.
	folders, ferr := ReadHostFolders(r.env.fs(), 0)
	for _, kv := range unitWanted() {
		got, ok := show[kv[0]]
		if ok && kv[0] == "ReadWritePaths" && ferr == nil {
			got = withoutFolders(got, folders)
		}
		switch {
		case !ok:
			missing = append(missing, kv[0])
		case got == kv[1] || sameSet(got, kv[1]):
		default:
			diffs = append(diffs, fmt.Sprintf("%s is %q, ServerDock's unit sets %q", kv[0], clean(got, 80), kv[1]))
		}
	}
	// ProcSubset=pid hides /proc/sys and /proc/uptime, which the restart-needed check and the
	// restart watch read (plan 0023). Our unit does not set it; a missing value is not a finding.
	if strings.TrimSpace(show["ProcSubset"]) == "pid" {
		diffs = append(diffs, `ProcSubset is "pid", which hides /proc/sys and /proc/uptime, so Restart needed and the Docker restart watch cannot read what they need`)
	}
	// Drop-ins: names only, never their contents.
	var drop []string
	if names, derr := r.env.fs().ReadDir(dropInDir); derr == nil {
		for _, n := range names {
			drop = append(drop, clean(n, 60))
		}
	}
	dropText := ""
	if len(drop) > 0 {
		dropText = " Drop-in files: " + strings.Join(drop, ", ") + "."
	}
	switch {
	case len(diffs) > 0:
		res.State = Warn
		res.Detail = "Settings that differ from ServerDock's own unit: " + strings.Join(diffs, "; ") + "." + dropText
		res.Fix = "If you did not mean to change these, remove the drop-in (systemctl edit serverdock shows them). A weaker setting here weakens the protection around ServerDock."
	case len(missing) > 0:
		res.State = Unknown
		res.Detail = fmt.Sprintf("systemd did not report %d of the settings (%s), so they were not compared.", len(missing), strings.Join(missing[:min(3, len(missing))], ", ")+ellipsis(len(missing) > 3)) + dropText
	default:
		res.State = Ok
		res.Detail = "Every setting checked is the one ServerDock's unit sets." + dropText
	}
	return []Result{res}
}

func ellipsis(b bool) string {
	if b {
		return ", ..."
	}
	return ""
}

// checkWrapper looks at the root wrapper and its cache directory as D4b describes them.
// It does not run the wrapper's own verification: checkBinaryHash does that check in Go.
func (r *runner) checkWrapper() []Result {
	res := Result{ID: IDWrapper, Title: "Root wrapper"}
	fsys := r.env.fs()
	st, err := fsys.Lstat(wrapperPath)
	if err != nil {
		if isNotExist(err) {
			res.State = Skipped
			res.Detail = "There is no " + wrapperPath + " here: ServerDock is not installed with its root wrapper."
		} else {
			res.State, res.Detail = Unknown, "Could not look at "+wrapperPath+"."
		}
		return []Result{res}
	}
	var bad []string
	if !st.IsRegular() {
		bad = append(bad, wrapperPath+" is not a plain file")
	}
	if st.UID != 0 {
		bad = append(bad, wrapperPath+" is not owned by root")
	}
	if st.Mode.Perm()&0o022 != 0 {
		bad = append(bad, wrapperPath+" can be changed by users other than root")
	}
	cs, cerr := fsys.Lstat(cliCachePath)
	switch {
	case cerr != nil && isNotExist(cerr):
		// It is made by the installer and by the first root command; absent is only a note.
	case cerr != nil:
		bad = append(bad, "could not look at "+cliCachePath)
	default:
		if !cs.IsDir() {
			bad = append(bad, cliCachePath+" is not a plain directory")
		} else if cs.UID != 0 || cs.Mode.Perm() != 0o700 {
			bad = append(bad, cliCachePath+" is not owned by root with mode 0700")
		}
	}
	// The keys root trusts and the floor it enforces must not be changeable by anyone else.
	ks, kerr := fsys.Lstat(keysDir)
	switch {
	case kerr != nil && isNotExist(kerr):
		bad = append(bad, keysDir+" is missing")
	case kerr != nil:
		bad = append(bad, "could not look at "+keysDir)
	case !ks.IsDir():
		bad = append(bad, keysDir+" is not a plain directory")
	case ks.UID != 0:
		bad = append(bad, keysDir+" is not owned by root")
	case ks.Mode.Perm()&0o022 != 0:
		bad = append(bad, keysDir+" can be changed by users other than root")
	}
	floorMissing := false
	switch fl, ferr := fsys.Lstat(floorPath); {
	case ferr != nil && isNotExist(ferr):
		floorMissing = true
	case ferr != nil:
		bad = append(bad, "could not look at "+floorPath)
	case !fl.IsRegular() || fl.UID != 0 || fl.Mode.Perm()&0o022 != 0:
		bad = append(bad, floorPath+" is not a plain file owned by root that others cannot change")
	}
	if len(bad) > 0 {
		res.State = Refuse
		res.Detail = strings.Join(bad, "; ") + "."
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	}
	if floorMissing {
		res.State = Warn
		res.Detail = "There is no " + floorPath + ", so the wrapper enforces no minimum version: an older, signed release with a known flaw would be accepted."
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	}
	res.State, res.Detail = Ok, wrapperPath+" is a root-owned file that others cannot change, and its cache directory is private to root."
	return []Result{res}
}

// checkRunningProgram says whether the service's main process runs the installed program
// (status's check, shared): after an upgrade replaced the file, the old process runs on.
func (r *runner) checkRunningProgram() []Result {
	res := Result{ID: IDRunning, Title: "The running program is the installed one"}
	show, err := r.loadShow()
	if err != nil {
		res.State, res.Detail = Unknown, "Could not ask systemd about the service (systemctl show failed), so the running program was not compared."
		return []Result{res}
	}
	state, detail := r.runningProgram(interpretService(show))
	res.Detail = detail
	switch state {
	case "yes":
		res.State = Ok
	case "no":
		res.State = Refuse
	case "not-running":
		res.State = Skipped
	default:
		res.State = Unknown
	}
	return []Result{res}
}

// rootKeys reads the key set root trusts: /etc/serverdock/keys/<id>.pem, minus the ids
// listed in keys/retired. A file whose name is not exactly its key's id is not used.
func (r *runner) rootKeys() (*release.KeySet, []string, error) {
	fsys := r.env.fs()
	names, err := fsys.ReadDir(keysDir)
	if err != nil {
		return nil, nil, err
	}
	retired := map[string]bool{}
	if b, rerr := fsys.ReadFile(keysDir+"/retired", 16<<10); rerr == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.NewReplacer(" ", "", "\t", "", "\r", "").Replace(l); l != "" {
				retired[l] = true
			}
		}
	}
	ks := &release.KeySet{}
	var notes []string
	for _, n := range names {
		if !strings.HasSuffix(n, ".pem") {
			continue
		}
		b, rerr := fsys.ReadFile(keysDir+"/"+n, 4<<10)
		if rerr != nil {
			notes = append(notes, "could not read the key file "+clean(n, 40))
			continue
		}
		pub, perr := release.ParsePublicKey(b)
		if perr != nil {
			notes = append(notes, "the key file "+clean(n, 40)+" is not a P-256 public key")
			continue
		}
		id, ierr := release.KeyID(pub)
		if ierr != nil || n != id+".pem" {
			notes = append(notes, "the key file "+clean(n, 40)+" is not named after its key id")
			continue
		}
		if retired[id] {
			continue
		}
		ks.Keys = append(ks.Keys, release.Key{Slot: "root", ID: id, Pub: pub})
	}
	return ks, notes, nil
}

type signedManifest struct {
	version string
	keyID   string
	sha     string
	size    int64
}

// checkBinaryHash hashes DATA/bin/serverdock and compares it with the signed manifests
// kept beside it (F3): the wrapper's cache means root never reads that file on a cache
// hit, so this is the check that notices a binary the service user changed.
func (r *runner) checkBinaryHash() []Result {
	res := Result{ID: IDBinaryHash, Title: "Installed program matches a signed release"}
	fsys := r.env.fs()
	bin := path.Join(r.dataDir(), "bin")
	binPath := path.Join(bin, "serverdock")
	st, err := fsys.Lstat(binPath)
	switch {
	case err != nil && isNotExist(err):
		res.State = Skipped
		res.Detail = "There is no installed program at " + binPath + ": ServerDock is not installed here."
		return []Result{res}
	case err != nil:
		res.State, res.Detail = Unknown, "Could not look at "+binPath+"."
		return []Result{res}
	case !st.IsRegular():
		res.State = Refuse
		res.Detail = binPath + " is not a plain file (a link or another kind of file stands there)."
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	}

	ks, keyNotes, kerr := r.rootKeys()
	if kerr != nil {
		res.State = Unknown
		res.Detail = "Could not read the release keys in " + keysDir + ", so the program cannot be checked against its signed manifest."
		return []Result{res}
	}
	if !ks.Usable() {
		res.State = Refuse
		res.Detail = "There is no usable release key in " + keysDir + ", so nothing can be verified." + noteText(keyNotes)
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	}
	floor := "0.0.0"
	if b, ferr := fsys.ReadFile(floorPath, 64); ferr == nil {
		if _, perr := release.ParseSemVer(strings.TrimSpace(string(b))); perr == nil {
			floor = strings.TrimSpace(string(b))
		} else {
			res.State, res.Detail = Unknown, floorPath+" does not hold a version, so the floor could not be applied."
			return []Result{res}
		}
	}

	names, derr := readDirPrefix(fsys, bin, "serverdock-release-")
	if derr != nil {
		res.State, res.Detail = Unknown, "Could not list "+bin+"."
		return []Result{res}
	}
	var versions []string
	for _, n := range names {
		if v, ok := strings.CutPrefix(n, "serverdock-release-"); ok {
			if v, ok = strings.CutSuffix(v, ".txt"); ok {
				if _, perr := release.ParseSemVer(v); perr == nil {
					versions = append(versions, v)
				}
			}
		}
	}
	if len(versions) > 2 {
		res.State = Refuse
		res.Detail = fmt.Sprintf("There are %d signed manifests in %s; there should be at most two.", len(versions), bin)
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	}
	var ok []signedManifest
	var notes []string
	var biggest int64
	for _, v := range versions {
		mb, merr := fsys.ReadFileNoFollow(path.Join(bin, "serverdock-release-"+v+".txt"), release.MaxManifestSize)
		sb, serr := fsys.ReadFileNoFollow(path.Join(bin, "serverdock-release-"+v+".txt.sig"), release.MaxSignatureSize)
		if merr != nil || serr != nil {
			notes = append(notes, "the manifest for "+v+" or its signature could not be read")
			continue
		}
		m, id, cerr := release.Check(mb, sb, ks)
		switch {
		case cerr != nil:
			notes = append(notes, "the manifest for "+v+" does not verify")
			continue
		case m.Version != v:
			notes = append(notes, "the manifest named for "+v+" is for another version")
			continue
		}
		if c, cerr := release.CompareVersions(m.Version, floor); cerr != nil || c < 0 {
			notes = append(notes, "the manifest for "+v+" is below the security floor "+floor)
			continue
		}
		f, found := m.FindBinary("linux", r.env.GOARCH)
		if !found {
			notes = append(notes, "the manifest for "+v+" has no program for "+clean(r.env.GOARCH, 12))
			continue
		}
		ok = append(ok, signedManifest{version: v, keyID: id, sha: f.SHA256, size: f.Size})
		biggest = max(biggest, f.Size)
	}
	if len(ok) == 0 {
		res.State = Refuse
		res.Detail = "No signed manifest in " + bin + " verifies against the release keys." + noteText(notes)
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	}
	sum, herr := fsys.HashFile(binPath, 2*biggest)
	switch {
	case errors.Is(herr, ErrTooLarge):
		res.State = Refuse
		res.Detail = binPath + " is much larger than the signed releases list, so it is not a release."
		res.Fix = "Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
		return []Result{res}
	case herr != nil:
		res.State, res.Detail = Unknown, "Could not read "+binPath+" to hash it."
		return []Result{res}
	}
	for _, m := range ok {
		if m.sha == sum {
			r.installedVersion = m.version
			res.State = Ok
			res.Detail = "The program's SHA-256 matches the manifest of version " + m.version + ", signed with key " + m.keyID + "."
			return []Result{res}
		}
	}
	res.State = Refuse
	res.Detail = "The program at " + binPath + " does not match any signed manifest. It was changed after it was installed, or it is not a release."
	res.Fix = "Do not trust it. Repair with: sudo serverdock upgrade --reinstall (verify the installer first: docs/install.md)."
	return []Result{res}
}

func noteText(n []string) string {
	if len(n) == 0 {
		return ""
	}
	return " (" + strings.Join(n, "; ") + ")"
}

func (r *runner) dataDir() string {
	if r.env.Data == "" {
		return "/var/lib/serverdock"
	}
	return path.Clean(r.env.Data)
}

// passwdID finds a user's uid and gid in /etc/passwd.
func (r *runner) passwdID(name string) (uid, gid uint32, found bool) {
	b, err := r.env.fs().ReadFile("/etc/passwd", 1<<20)
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(line, ":")
		if len(f) >= 4 && f[0] == name {
			u, e1 := strconv.ParseUint(f[2], 10, 32)
			g, e2 := strconv.ParseUint(f[3], 10, 32)
			if e1 == nil && e2 == nil {
				return uint32(u), uint32(g), true
			}
		}
	}
	return 0, 0, false
}

const maxWalk = 20000

// checkDataModes checks DATA and everything on datadir.SecretPaths: directories 0700,
// files 0600, all owned by ServerDock's user, no links. The exceptions hold no secret:
// certmagic's caddy/locks/*.lock, which it writes 0644, and pki.PublicFiles, which may be
// 0644 or 0600.
func (r *runner) checkDataModes() []Result {
	res := Result{ID: IDDataModes, Title: "Permissions on ServerDock's data"}
	fsys := r.env.fs()
	data := r.dataDir()
	st, err := fsys.Lstat(data)
	switch {
	case err != nil && isNotExist(err):
		res.State, res.Detail = Skipped, "There is no data directory at "+clean(data, 120)+"."
		return []Result{res}
	case err != nil:
		res.State, res.Detail = Unknown, "Could not look at "+clean(data, 120)+"."
		return []Result{res}
	}
	uid := st.UID
	if u, _, ok := r.passwdID("serverdock"); ok {
		uid = u
	}
	w := &walker{r: r, uid: uid, base: data}
	if !st.IsDir() {
		w.problem(".", "is not a directory")
	} else {
		w.check(".", st, true, false)
	}
	for _, p := range datadir.SecretPaths() {
		w.top(p)
	}
	switch {
	case len(w.problems) > 0:
		res.State = Refuse
		shown := w.problems
		more := ""
		if len(shown) > 8 {
			more = fmt.Sprintf("; and %d more", len(shown)-8)
			shown = shown[:8]
		}
		res.Detail = strings.Join(shown, "; ") + more + "."
		res.Fix = "Fix the owner and mode (sudo chown -R serverdock:serverdock and chmod 0700 for directories, 0600 for files), then restart ServerDock."
	case w.unreadable > 0 || w.truncated:
		res.State = Unknown
		res.Detail = "Some entries could not be read or there were too many to look at, so the permissions were not fully checked."
	default:
		res.State = Ok
		res.Detail = fmt.Sprintf("The data directory is private to ServerDock's user; %d entries checked.", w.count)
	}
	return []Result{res}
}

type walker struct {
	r          *runner
	uid        uint32
	base       string
	count      int
	problems   []string
	unreadable int
	truncated  bool
}

func (w *walker) problem(rel, what string) {
	w.problems = append(w.problems, clean(rel, 100)+" "+what)
}

// check judges one entry. exempt is true for caddy/locks/*.lock files (mode only).
func (w *walker) check(rel string, st FileInfo, wantDir, exempt bool) {
	w.count++
	if st.UID != w.uid {
		w.problem(rel, fmt.Sprintf("is owned by user id %d, not ServerDock's user (%d)", st.UID, w.uid))
	}
	want := uint32(0o600)
	if wantDir {
		want = 0o700
	}
	got := uint32(st.Mode.Perm())
	public := !wantDir && got == 0o644 && slices.Contains(pki.PublicFiles(), rel)
	if got != want && !exempt && !public {
		w.problem(rel, fmt.Sprintf("has mode %04o, expected %04o", got, want))
	}
}

// top checks one SecretPaths entry (a trailing "/" means a directory).
func (w *walker) top(entry string) {
	rel := strings.TrimSuffix(entry, "/")
	wantDir := strings.HasSuffix(entry, "/")
	st, err := w.r.env.fs().Lstat(path.Join(w.base, rel))
	if err != nil {
		if !isNotExist(err) {
			w.unreadable++
		}
		return // an entry that does not exist yet is not a problem
	}
	w.visit(rel, st, wantDir)
}

func (w *walker) visit(rel string, st FileInfo, wantDir bool) {
	if w.count > maxWalk {
		w.truncated = true
		return
	}
	switch {
	case rel == "run/tunnel/origin.sock" && st.Mode&fs.ModeSocket != 0: // the proxy's tunnel socket, by its exact name
		w.count++
		return
	case st.Mode.Type() != 0 && !st.IsDir():
		w.count++
		w.problem(rel, "is a link or another special kind of file")
		return
	case wantDir && !st.IsDir():
		w.count++
		w.problem(rel, "should be a directory")
		return
	case !wantDir && !st.IsRegular():
		w.count++
		w.problem(rel, "should be a plain file")
		return
	}
	parts := strings.Split(rel, "/")
	exempt := !wantDir && len(parts) == 3 && parts[0] == "caddy" && parts[1] == "locks" && strings.HasSuffix(parts[2], ".lock")
	w.check(rel, st, wantDir, exempt)
	if !wantDir {
		return
	}
	names, err := w.r.env.fs().ReadDir(path.Join(w.base, rel))
	if err != nil {
		w.unreadable++
		return
	}
	for _, n := range names {
		cs, cerr := w.r.env.fs().Lstat(path.Join(w.base, rel, n))
		if cerr != nil {
			w.unreadable++
			continue
		}
		w.visit(rel+"/"+n, cs, cs.IsDir())
	}
}

// flagsFromEnvFile is the value of the SERVERDOCK_FLAGS= line of server.env (the last such
// line wins), without its quotes.
func flagsFromEnvFile(b []byte) string {
	var flags string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if v, ok := strings.CutPrefix(line, "SERVERDOCK_FLAGS="); ok {
			v = strings.TrimSpace(v)
			if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
				v = v[1 : len(v)-1]
			}
			flags = v
		}
	}
	return flags
}

// bindRootsFromEnvFile reads the --bind-root values of server.env.
func bindRootsFromEnvFile(b []byte) []string { return FlagValues(b, "bind-root") }

// checkBindRoots reports, for each bind root, the nosuid and nodev flags of the mount
// that holds it, read from the HOST's mount table (F1: inside the service every mount
// shows nosuid, so the server cannot say), and who else is in ServerDock's group.
func (r *runner) checkBindRoots() []Result {
	root := Result{ID: IDBindRoot, Title: "Bind mount roots"}
	grp := Result{ID: IDBindGroup, Title: "Group of ServerDock's user"}
	fsys := r.env.fs()
	envb, err := fsys.ReadFile(serverEnvPath, 64<<10)
	if err != nil {
		if isNotExist(err) {
			root.State, root.Detail = Skipped, "There is no "+serverEnvPath+": bind roots cannot be read."
			grp.State, grp.Detail = Skipped, "No bind roots are known."
			return []Result{root, grp}
		}
		root.State, root.Detail = Unknown, "Could not read "+serverEnvPath+", so the bind roots are not known."
		grp.State, grp.Detail = Unknown, "Bind roots are not known."
		return []Result{root, grp}
	}
	roots := bindRootsFromEnvFile(envb)
	if len(roots) == 0 {
		root.State, root.Detail = Ok, "Bind mounts are off: server.env names no --bind-root. (A flag set in a drop-in is not read here.)"
		grp.State, grp.Detail = Skipped, "No bind roots, so the group does not matter."
		return []Result{root, grp}
	}
	mi, merr := fsys.ReadFile("/proc/self/mountinfo", 4<<20)
	var out []Result
	for _, br := range roots {
		x := Result{ID: IDBindRoot, Title: "Bind mount root " + clean(br, 100)}
		switch {
		case merr != nil:
			x.State, x.Detail = Unknown, "Could not read the host's mount table, so the mount flags are not known."
		default:
			real := br
			if e, eerr := fsys.EvalSymlinks(br); eerr == nil {
				real = e
			}
			mf, mferr := policy.MountOf(bytes.NewReader(mi), real)
			switch {
			case mferr != nil:
				x.State, x.Detail = Unknown, "Could not find the mount that holds this root in the host's mount table."
			case mf.NoSuid && mf.NoDev:
				x.State = Ok
				x.Detail = "nosuid: yes. nodev: yes. (Mount " + clean(mf.MountPoint, 100) + ", from the host's mount table.)"
			default:
				x.State = Warn
				x.Detail = "nosuid: " + yesNo(mf.NoSuid) + ". nodev: " + yesNo(mf.NoDev) + ". (Mount " + clean(mf.MountPoint, 100) + ", from the host's mount table.) A container with a writable bind mount can leave a setuid file or a device node there."
				x.Fix = "Put the bind root on a mount with nosuid and nodev."
			}
		}
		out = append(out, x)
	}

	_, gid, found := r.passwdID("serverdock")
	gb, gerr := fsys.ReadFile("/etc/group", 1<<20)
	switch {
	case !found || gerr != nil:
		grp.State, grp.Detail = Unknown, "Could not read ServerDock's user or /etc/group, so the group's members are not known."
	default:
		var others []string
		for _, m := range policy.GroupMembers(bytes.NewReader(gb), gid) {
			if m != "serverdock" {
				others = append(others, clean(m, 32))
			}
		}
		var rootOthers []string
		for _, m := range policy.GroupMembers(bytes.NewReader(gb), 0) {
			if m != "root" {
				rootOthers = append(rootOthers, clean(m, 32))
			}
		}
		switch {
		case len(others) > 0 || len(rootOthers) > 0:
			grp.State = Warn
			var parts []string
			if len(others) > 0 {
				parts = append(parts, "ServerDock's group has other members ("+strings.Join(others, ", ")+")")
			}
			if len(rootOthers) > 0 {
				parts = append(parts, "root's group lists other members ("+strings.Join(rootOthers, ", ")+")")
			}
			grp.Detail = strings.Join(parts, "; ") + ". Each can write wherever the bind rules accept that group."
			grp.Fix = "Make the group private to ServerDock's user."
		default:
			grp.State, grp.Detail = Ok, "ServerDock's group has no other members, and neither has root's."
		}
	}
	return append(out, grp)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// checkDatabase opens the database read-only (never writing, never creating a file).
func (r *runner) checkDatabase() []Result {
	res := Result{ID: IDDatabase, Title: "Database"}
	data := r.dataDir()
	if _, err := r.env.fs().Lstat(path.Join(data, "serverdock.db")); err != nil {
		if isNotExist(err) {
			res.State, res.Detail = Skipped, "There is no database in "+clean(data, 120)+" yet."
		} else {
			res.State, res.Detail = Unknown, "Could not look for the database."
		}
		return []Result{res}
	}
	if r.env.DB == nil {
		res.State, res.Detail = Unknown, "The database was not opened."
		return []Result{res}
	}
	st, err := r.env.DB(data)
	switch {
	case err != nil:
		res.State = Unknown
		res.Detail = "The database could not be read without writing to it: " + clean(err.Error(), 160)
	case st.Unclean:
		res.State = Unknown
		res.Detail = "The database was not read: " + uncleanText
	case st.Refused != "":
		res.State = Refuse
		res.Detail = "A start would refuse this database: " + clean(st.Refused, 160)
		res.Fix = "Run a ServerDock version that knows this database, or restore a matching one."
	default:
		res.State, res.Detail = Ok, "Database schema "+clean(st.Schema, 40)+" is one this program can start on (read-only look)."
	}
	return []Result{res}
}

// checkLegacyAgentToken lists what is left of the shared agent token, which was removed
// (plan 0031 D13): a --agent-token-file flag or an SD_AGENT_TOKEN line in server.env and a
// DATA/agent.token file. Nothing reads them any more. A flag set in a drop-in is not read here.
func (r *runner) checkLegacyAgentToken() []Result {
	res := Result{ID: IDAgentToken, Title: "Shared agent token (removed)"}
	fsys := r.env.fs()
	var left []string
	if envb, err := fsys.ReadFile(serverEnvPath, 64<<10); err == nil {
		for _, line := range strings.Split(string(envb), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "SD_AGENT_TOKEN=") {
				left = append(left, "SD_AGENT_TOKEN in "+serverEnvPath)
				break
			}
		}
		for _, f := range strings.Fields(flagsFromEnvFile(envb)) {
			if tok := strings.TrimLeft(f, "-"); tok == "agent-token-file" || strings.HasPrefix(tok, "agent-token-file=") {
				left = append(left, "--agent-token-file in "+serverEnvPath)
				break
			}
		}
	}
	if _, err := fsys.Lstat(path.Join(r.dataDir(), "agent.token")); err == nil {
		left = append(left, "the file agent.token in ServerDock's data")
	}
	if len(left) == 0 {
		res.State, res.Detail = Ok, "Nothing is left of the shared agent token."
		return []Result{res}
	}
	res.State = Warn
	res.Detail = "The shared agent token was removed and nothing reads it: " + strings.Join(left, "; ") + "."
	res.Fix = "Remove the flag and the variable, and delete agent.token. Connect each remote server with its own certificate (docs/guides/add-a-server.md)."
	return []Result{res}
}
