package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/release"
)

// `serverdock upgrade` (plan 0009 step 8, D4a). It runs from the installed program (for
// root, through the wrapper's check). It downloads the release manifest and its signature
// into a root-owned staging directory under /var/lib, verifies them with the keys of the
// program that is running (and refuses a retired signer), enforces that program's floor,
// checks free space, downloads the binary, checks its hash, and runs the NEW program's
// `install --stage ...`, which verifies a second time with its own keys.

// defaultReleasesURL is GitHub's releases URL. A --base-url has the same meaning as in
// install.sh: it points at the same ".../releases" place, and the paths below are added.
const defaultReleasesURL = "https://github.com/Docker-Hunterpedia/serverdock/releases"

const (
	manifestFileName = "serverdock-release.txt"
	sigFileName      = "serverdock-release.txt.sig"
	stagedBinaryName = "serverdock"
	// limitFetchSmall bounds the manifest and signature downloads; limitFetchBinary the binary.
	limitFetchSmall  = 60 * time.Second
	limitFetchBinary = 20 * time.Minute
)

// lifeHooks are the things upgrade and uninstall need beyond the installer's. A test fills
// them in; realLifeHooks is the real host.
type lifeHooks struct {
	HTTP  *http.Client
	Floor string // this program's build-time floor
	// FreeSpace is the space a writer may use on the file system holding path, and its st_dev.
	FreeSpace func(path string) (avail, dev uint64, err error)
	// RunNew runs the new program (stdin /dev/null) and returns its exit status.
	RunNew func(ctx context.Context, path string, args []string, out io.Writer) (int, error)
	// Uninstall.
	Hostname   func() (string, error)
	Containers func(ctx context.Context, instance string) ([]string, error)
	InstallID  func(dir string) string
}

// upgradeOpts is the command line of `serverdock upgrade`.
type upgradeOpts struct {
	Version         string
	Reinstall       bool
	DowngradeTo     string
	AllowBelowFloor bool
	NoHostUpdates   bool
	BaseURL         string
	Yes             bool
}

func upgradeMain(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var o upgradeOpts
	fs.StringVar(&o.Version, "version", "", "install this release (X.Y.Z, no leading v); default: the latest")
	fs.BoolVar(&o.Reinstall, "reinstall", false, "repair: install again even when the install is complete")
	fs.StringVar(&o.DowngradeTo, "downgrade-to", "", "consent to install this older version over a newer one")
	fs.BoolVar(&o.AllowBelowFloor, "allow-below-floor", false, "accept a version below the security floor (recorded)")
	fs.BoolVar(&o.NoHostUpdates, "no-host-updates", false, "do not set up server (Linux) updates from the panel, and turn them off if they are on")
	fs.StringVar(&o.BaseURL, "base-url", "", "the releases URL to download from (https; http only for localhost); default: GitHub")
	fs.BoolVar(&o.Yes, "yes", false, "answer the questions of an update with yes (the jobs and DATA-copy questions)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(stderr, "serverdock upgrade: unexpected arguments: %v\n", fs.Args())
		return 2
	}
	env, err := realInstallEnv(stdout, installOpts{})
	if err != nil {
		fmt.Fprintln(stderr, "serverdock upgrade:", err)
		return 1
	}
	env.Life = realLifeHooks()
	installTestHook(env) // nothing in a release build
	// A dead pipe (a closed `| tee`) must not kill this process while the new program runs.
	defer holdSIGPIPE()()
	// The new program runs under this one. A Ctrl-C at the terminal reaches both; this one must
	// survive it, so it does not die under the child (the child decides what a signal means).
	ctx, stop := signalContext()
	defer stop()
	return runUpgrade(ctx, env, o)
}

func realLifeHooks() lifeHooks {
	return lifeHooks{
		HTTP:      newReleaseClient(),
		Floor:     floor,
		FreeSpace: statfsFree,
		RunNew:    execNew,
		Hostname:  os.Hostname,
		InstallID: readInstallID,
		Containers: func(ctx context.Context, instance string) ([]string, error) {
			return listAppContainers(ctx, instance)
		},
	}
}

func statfsFree(path string) (uint64, uint64, error) {
	var sfs syscall.Statfs_t
	if err := syscall.Statfs(path, &sfs); err != nil {
		return 0, 0, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	var dev uint64
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		dev = uint64(sys.Dev) //nolint:unconvert // field types differ per OS
	}
	return uint64(sfs.Bavail) * uint64(sfs.Bsize), dev, nil //nolint:unconvert // field types differ per OS
}

// signalExit is a child that was ended by a signal (it has no exit status).
type signalExit struct{ Sig syscall.Signal }

func (s signalExit) Error() string {
	return fmt.Sprintf("the program was ended by signal %d", int(s.Sig))
}

// execNew runs the staged new program. Its stdin is /dev/null (it asks on /dev/tty itself)
// and its environment is fixed.
func execNew(ctx context.Context, path string, args []string, out io.Writer) (int, error) {
	cmd := exec.Command(path, args...) // not CommandContext: a signal must not kill an install half way
	cmd.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	err := cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 0, signalExit{Sig: ws.Signal()}
		}
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

// ---- the download client ----

func isLoopbackHost(h string) bool { return h == "localhost" || h == "127.0.0.1" || h == "::1" }

// validateBaseURL accepts https, and http only for localhost, 127.0.0.1 and [::1]. A URL with
// a user name or password, a query or a fragment is refused (and never echoed back).
func validateBaseURL(s string) (string, error) {
	if s == "" {
		return strings.TrimRight(defaultReleasesURL, "/"), nil
	}
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("--base-url is not a URL with a host")
	}
	if u.User != nil {
		return "", errors.New("--base-url must not hold a user name or password")
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", errors.New("--base-url must not hold a query or a fragment")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", errors.New("--base-url may use http only for localhost, 127.0.0.1 or [::1]; use https")
		}
	default:
		return "", errors.New("--base-url must be an https URL")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// releaseRedirectPolicy refuses a redirect from https to http (and any other scheme), and
// more than five redirects. A plain-http chain is allowed only between loopback hosts.
func releaseRedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	switch req.URL.Scheme {
	case "https":
		return nil
	case "http":
		for _, v := range via {
			if v.URL.Scheme != "http" {
				return errors.New("refused a redirect from https to http")
			}
		}
		if isLoopbackHost(req.URL.Hostname()) {
			return nil
		}
	}
	return errors.New("refused a redirect to an address that is not https")
}

func newReleaseClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		DisableKeepAlives:     true,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{Transport: tr, CheckRedirect: releaseRedirectPolicy}
}

// downloadURL is base + /latest/download/NAME, or base + /download/vV/NAME (GitHub's layout).
func downloadURL(base, version, name string) string {
	if version == "" {
		return base + "/latest/download/" + name
	}
	return base + "/download/v" + url.PathEscape(version) + "/" + name
}

func (e *installEnv) client() *http.Client {
	c := *newReleaseClient()
	if e.Life.HTTP != nil {
		c = *e.Life.HTTP
	}
	c.CheckRedirect = releaseRedirectPolicy // whatever the client, https never goes to http
	return &c
}

func (e *installEnv) get(ctx context.Context, urlStr string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "serverdock-upgrade")
	resp, err := e.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the server answered %d for %s", resp.StatusCode, lastPart(urlStr))
	}
	return resp, nil
}

func lastPart(u string) string {
	if i := strings.LastIndex(u, "/"); i >= 0 {
		return u[i+1:]
	}
	return u
}

// fetchSmall downloads at most limit bytes. It reads to limit + 1 and fails on the extra byte.
func (e *installEnv) fetchSmall(ctx context.Context, urlStr string, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limitFetchSmall)
	defer cancel()
	resp, err := e.get(ctx, urlStr)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", lastPart(urlStr), limit)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%s could not be read: %v", lastPart(urlStr), err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", lastPart(urlStr), limit)
	}
	return b, nil
}

// fetchBinary downloads the program into path (mode 0700, never through a link), reading
// at most size + 1 bytes, and checks the size and the SHA-256 against the manifest.
func (e *installEnv) fetchBinary(ctx context.Context, urlStr, path string, bf release.File) error {
	ctx, cancel := context.WithTimeout(ctx, limitFetchBinary)
	defer cancel()
	resp, err := e.get(ctx, urlStr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength > bf.Size {
		return fmt.Errorf("the program is larger than the %d bytes the manifest lists", bf.Size)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o700)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, bf.Size+1))
	if err != nil {
		return fmt.Errorf("the program could not be downloaded: %v", err)
	}
	if n != bf.Size {
		if n > bf.Size {
			return fmt.Errorf("the program is larger than the %d bytes the manifest lists", bf.Size)
		}
		return fmt.Errorf("the program is %d bytes, the manifest lists %d (the download was cut off)", n, bf.Size)
	}
	if hex.EncodeToString(h.Sum(nil)) != bf.SHA256 {
		return errors.New("the downloaded program does not have the SHA-256 the signed manifest lists")
	}
	return f.Sync()
}

// ---- free space (FP2-2) ----

// spaceNeeded is 2.5 x the binary plus serverdock.db and its -wal (the migration backup
// copies the database).
func (e *installEnv) spaceNeeded(binSize int64) (need int64, dbBytes int64) {
	if r, err := e.dataRoot(); err == nil {
		defer r.Close()
		for _, n := range []string{"serverdock.db", "serverdock.db-wal"} {
			if st, err := r.Lstat(n); err == nil && st.Mode().IsRegular() {
				dbBytes += st.Size()
			}
		}
	}
	return (binSize*5+1)/2 + dbBytes, dbBytes
}

// checkSpace refuses when the file system of the staging directory, of DATA, or (when it
// differs) of the CLI cache has less than the need. A file system is counted once.
func (e *installEnv) checkSpace(binSize int64) *refusal {
	free := e.Life.FreeSpace
	if free == nil {
		free = statfsFree
	}
	need, db := e.spaceNeeded(binSize)
	seen := map[uint64]bool{}
	for _, p := range []string{instVarLib, instData, instCLI} {
		avail, dev, err := free(e.p(p))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && p != instVarLib {
				continue
			}
			return refuseWith(guardChecks, "Free space on %s could not be read (%v), so the upgrade was not started. Nothing was changed.", p, err)
		}
		if seen[dev] {
			continue
		}
		seen[dev] = true
		if avail < uint64(need) {
			return refuseWith(guardChecks, "Not enough free space on the file system of %s: %s are needed (2.5 times the new program, plus %s for the database and its log, which the migration backup copies) and %s are free. Free some space (df -h), then run this again.%s Nothing was downloaded and nothing was changed.",
				p, humanBytes(need), humanBytes(db), humanBytes(int64(avail)), e.leftoverStagesNote())
		}
	}
	return nil
}

// leftoverStagesNote names staging directories that an earlier cut-off run left under
// /var/lib (older than one hour) and the command that removes them. It deletes nothing:
// this process cannot know whether another install is still using one.
func (e *installEnv) leftoverStagesNote() string {
	ents, err := os.ReadDir(e.p(instVarLib))
	if err != nil {
		return ""
	}
	var words []string
	for _, en := range ents {
		if !en.IsDir() || !strings.HasPrefix(en.Name(), instStagePrefix) {
			continue
		}
		info, err := en.Info()
		if err != nil || e.now().Sub(info.ModTime()) < time.Hour {
			continue
		}
		words = append(words, shQuote(instVarLib+"/"+safeWord(en.Name())))
	}
	if len(words) == 0 {
		return ""
	}
	return " Staging directories left by an earlier run, older than 1 hour, take space: " + strings.Join(words, ", ") + ". If no install or upgrade is running, remove them with: sudo rm -rf -- " + strings.Join(words, " ") + "."
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	}
	return fmt.Sprintf("%d bytes", n)
}

// ---- the run ----

func (e *installEnv) makeStage() (string, error) {
	return os.MkdirTemp(e.p(instVarLib), instStagePrefix)
}

// runUpgrade is `serverdock upgrade`. It returns the exit status.
func runUpgrade(ctx context.Context, e *installEnv, o upgradeOpts) int {
	if e.EUID != e.RootUID {
		e.say("serverdock upgrade: it must run as root. Run: sudo serverdock upgrade. Nothing was changed.")
		return 1
	}
	base, err := validateBaseURL(o.BaseURL)
	if err != nil {
		e.say("serverdock upgrade: %v. Nothing was changed.", err)
		return 2
	}
	for _, v := range []struct{ flag, val string }{{"--version", o.Version}, {"--downgrade-to", o.DowngradeTo}} {
		if v.val == "" {
			continue
		}
		if _, err := release.ParseSemVer(v.val); err != nil || strings.HasPrefix(v.val, "v") {
			e.say("serverdock upgrade: %s takes a version such as 0.1.0 (no leading v). Nothing was changed.", v.flag)
			return 2
		}
	}
	// --downgrade-to V names the release to fetch: it implies --version V.
	if o.DowngradeTo != "" {
		if o.Version != "" && o.Version != o.DowngradeTo {
			e.say("serverdock upgrade: --version %s and --downgrade-to %s name different releases. Give one of them, or the same version twice. Nothing was changed.", o.Version, o.DowngradeTo)
			return 2
		}
		o.Version = o.DowngradeTo
	}
	st, endCode, ended, err := e.gatherSettled(ctx, installOpts{})
	if err != nil {
		e.say("serverdock upgrade: could not look at this host: %v. Nothing was changed.", err)
		return 1
	}
	if ended {
		return endCode
	}

	stage, err := e.makeStage()
	if err != nil {
		e.say("serverdock upgrade: could not make a staging directory under %s: %v. Nothing was changed.", instVarLib, err)
		return 1
	}
	defer e.removeStage(stage)

	// 1. The manifest and its signature, capped, then verified with this program's keys.
	src := "latest release"
	if o.Version != "" {
		src = "release " + o.Version
	}
	e.say("Fetching the signed manifest of the %s.", src)
	mb, err := e.fetchSmall(ctx, downloadURL(base, o.Version, manifestFileName), release.MaxManifestSize)
	if err != nil {
		e.say("serverdock upgrade: %v. Nothing was changed.", err)
		return 1
	}
	sb, err := e.fetchSmall(ctx, downloadURL(base, o.Version, sigFileName), release.MaxSignatureSize)
	if err != nil {
		e.say("serverdock upgrade: %v. Nothing was changed.", err)
		return 1
	}
	m, err := e.verifySigned(mb, sb)
	if err != nil {
		e.say("serverdock upgrade: this release could not be verified, so nothing was installed: %v. Nothing was changed.", err)
		return 1
	}
	if o.Version != "" && m.Version != o.Version {
		e.say("serverdock upgrade: you asked for %s but the signed manifest is for %s. Nothing was changed.", o.Version, m.Version)
		return 1
	}
	bf, ok := m.FindBinary(e.GOOS, e.GOARCH)
	if !ok {
		e.say("serverdock upgrade: the release has no program for %s %s. Nothing was changed.", e.GOOS, e.GOARCH)
		return 1
	}
	e.say("Release %s is signed by a key this program trusts.", m.Version)

	// 2. The floor of this (outer) program, and of the host.
	if !o.AllowBelowFloor {
		fl := "0.0.0"
		for _, c := range []string{e.Life.Floor, st.FloorFile} {
			if _, perr := release.ParseSemVer(c); perr == nil && versionNewer(c, fl) {
				fl = c
			}
		}
		if versionOlder(m.Version, fl) {
			e.say("Version %s is below the security floor %s (a floor protects against going back to a release with a known flaw). --allow-below-floor accepts it and is recorded. Nothing was changed.", m.Version, fl)
			return 1
		}
	}

	// 3. Same, older or newer than what is installed.
	if st.Installed != nil {
		c, _ := release.CompareVersions(m.Version, st.Installed.Version)
		switch {
		case c < 0 && o.DowngradeTo != m.Version:
			e.say("ServerDock %s is installed and %s is older. If you mean to go back, say so: --downgrade-to %s. Nothing was changed.", st.Installed.Version, m.Version, m.Version)
			return 1
		case c > 0 && hasCapability(st.Installed.Capabilities, "self-update"):
			e.say("This ServerDock can update itself, so the update is not done here. Use: sudo serverdock update. Nothing was changed.")
			return 1
		case c == 0 && !o.Reinstall:
			if st.complete(target{Version: m.Version, ManifestFlr: m.Floor}) {
				// Sweep leftovers of an interrupted run too, under the install lock (this run holds none yet).
				unlock, ref := e.acquireLock()
				if ref != nil {
					e.say("%s", ref.Msg)
					return ref.Exit
				}
				// The host is looked at again under the lock: it may have changed since the first look.
				if again, gerr := e.gather(ctx, installOpts{}); gerr == nil && again.complete(target{Version: m.Version, ManifestFlr: m.Floor}) {
					if err := e.sweep(); err != nil {
						e.say("Note: the leftovers of an earlier run could not be removed (%v); the install itself is complete.", err)
					}
					unlock()
					e.say("ServerDock %s is already installed and complete (our unit, enabled and active; the wrapper, the keys and the floor in place). Nothing was changed. To repair anyway: sudo serverdock upgrade --reinstall", m.Version)
					return 0
				}
				unlock()
			}
			e.say("ServerDock %s is installed, but the install is not complete; it is repaired.", m.Version)
		}
	}

	// 4. Free space, before the program is downloaded.
	if ref := e.checkSpace(bf.Size); ref != nil {
		e.say("%s", ref.Msg)
		return 1
	}

	// 5. Stage the verified files and the program, and hand over.
	if err := writeStaged(stage, manifestFileName, mb); err != nil {
		e.say("serverdock upgrade: %v. Nothing was changed.", err)
		return 1
	}
	if err := writeStaged(stage, sigFileName, sb); err != nil {
		e.say("serverdock upgrade: %v. Nothing was changed.", err)
		return 1
	}
	e.say("Downloading the program (%s).", humanBytes(bf.Size))
	bin := stage + "/" + stagedBinaryName
	if err := e.fetchBinary(ctx, downloadURL(base, o.Version, bf.Name), bin, bf); err != nil {
		e.say("serverdock upgrade: %v. Nothing was changed.", err)
		return 1
	}
	args := []string{"install", "--stage", stage, "--manifest", stage + "/" + manifestFileName, "--sig", stage + "/" + sigFileName}
	if o.Yes {
		args = append(args, "--yes")
	}
	if o.Reinstall {
		args = append(args, "--reinstall")
	}
	if o.DowngradeTo != "" {
		args = append(args, "--downgrade-to", o.DowngradeTo)
	}
	if o.AllowBelowFloor {
		args = append(args, "--allow-below-floor")
	}
	if o.NoHostUpdates {
		args = append(args, "--no-host-updates")
	}
	e.logf("run new install")
	e.say("The program matches the manifest. Handing over to it: it verifies the release again and does the install.")
	run := e.Life.RunNew
	if run == nil {
		run = execNew
	}
	code, err := run(ctx, bin, args, e.Out)
	var se signalExit
	if errors.As(err, &se) {
		e.say("The install was cut off by signal %d; the service may be stopped. Check: sudo serverdock status, then re-run the same command (it is safe to repeat).", int(se.Sig))
		return 1
	}
	if err != nil {
		e.say("serverdock upgrade: the new program could not be run: %v. Nothing was changed.", err)
		return 1
	}
	return code
}

// writeStaged writes a verified file into the staging directory (root only, never a link).
func writeStaged(stage, name string, b []byte) error {
	f, err := os.OpenFile(stage+"/"+name, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
