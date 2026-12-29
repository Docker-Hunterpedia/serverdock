package appcli

// `serverdock up` (plan 0044, C): the folder goes to the panel, is built there and deployed.
//
// The folder may be a stranger's: the app it goes to is never read from it, and nothing in
// it decides where the token is sent. The person sees what is left out before anything is
// sent.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/appconfig"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/uparchive"
	"github.com/Docker-Hunterpedia/serverdock/internal/uploads"
)

const upUsage = `usage: serverdock up [FOLDER] [--service PROJECT/NAME]

Sends the folder (default: this one) to your panel, builds it there and deploys it.
Sign in first: serverdock app login https://your-panel

  --service APP    the app it goes to; asked for the first time, then remembered for the folder
  --create         make the app first (needs an admin token)
  --port N         with --create: the port the app listens on in its container
  --yes            do not ask before sending (needs --service)
  --start          if the app is stopped, start it with this version (not with an upload-only token)
  --dry-run        list what would be sent and left out, and send nothing
  --include-env    send the .env files too
  --include PATH   send a file or folder that was left out because it may hold a secret
  --json           print the panel's answer about the deploy as it is

Files that .dockerignore names are left out, and so are .git, .env files and keys.
For an app that builds a folder of its repository, give the repository's root.
Ctrl-C while it builds or deploys does not stop the build.
Exit code: 0 live, 1 not (or not known), 2 wrong use, 130 no longer waiting.
`

// Up runs `serverdock up`.
func Up(args []string, stdout, stderr io.Writer) int {
	c, err := newCLI(stdout, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock up:", err)
		return exitFailed
	}
	return c.runUp(args)
}

func (c *cli) runUp(args []string) int {
	err := c.up(context.Background(), args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(c.out, upUsage)
		return exitOK
	}
	return c.exit("serverdock up", err)
}

type upOptions struct {
	service                                string
	create, yes, dryRun, includeEnv, start bool
	port                                   int
	include                                []string
}

func (c *cli) up(ctx context.Context, args []string) error {
	var o upOptions
	pos, err := c.parse("up", args, -1, func(fl *flag.FlagSet) {
		fl.StringVar(&o.service, "service", "", "")
		fl.BoolVar(&o.create, "create", false, "")
		fl.IntVar(&o.port, "port", 0, "")
		fl.BoolVar(&o.yes, "yes", false, "")
		fl.BoolVar(&o.start, "start", false, "")
		fl.BoolVar(&o.dryRun, "dry-run", false, "")
		fl.BoolVar(&o.includeEnv, "include-env", false, "")
		fl.Func("include", "", func(s string) error { o.include = append(o.include, filepath.ToSlash(s)); return nil })
	})
	switch {
	case err != nil:
		return err
	case len(pos) > 1:
		return usageError("give one folder at most (serverdock up --help)")
	case o.yes && o.service == "":
		return usageError("--yes needs --service: nothing is sent to an app you did not name")
	case o.port != 0 && (!o.create || o.port < 1 || o.port > 65535):
		return usageError("--port is a number from 1 to 65535, and goes with --create")
	}
	folder := "."
	if len(pos) == 1 {
		folder = pos[0]
	}
	folder, err = filepath.Abs(folder)
	if err != nil {
		return err
	}
	if st, err := os.Stat(folder); err != nil || !st.IsDir() {
		return usageError(folder + " is not a folder")
	}
	in := bufio.NewReader(c.in)

	var cl *client
	service, remembered, assumed := o.service, "", ""
	if !o.dryRun {
		if cl, err = c.client(); err != nil {
			return err
		}
		remembered = c.target(cl.p.URL, folder)
		if service == "" {
			service = remembered
		}
		if service == "" {
			if !c.tty {
				return usageError("say which app with --service PROJECT/NAME")
			}
			fmt.Fprint(c.err, "Which app does this folder go to (project/name)? ")
			line, _ := in.ReadString('\n')
			service = strings.TrimSpace(line)
		}
	} else if got, cerr := c.client(); cerr != nil {
		assumed = "not signed in (" + plain(cerr) + ")"
		if service != "" {
			assumed += ", so " + agent.CleanText(service, 200) + " was not looked up"
		}
	} else {
		if service == "" {
			service = c.target(got.p.URL, folder)
		}
		if service == "" {
			assumed = "no app is known for this folder (--service)"
		} else {
			cl = got
		}
	}
	if service != "" {
		if p, n, ok := strings.Cut(service, "/"); !ok || p == "" || n == "" {
			return usageError("an app is named PROJECT/NAME")
		}
	}

	// A new app has no Git source: the plain names, and serverdock.toml at the top.
	app := deploy.UploadInfoOut{Dockerfile: "Dockerfile", ConfigPath: appconfig.FileName}
	if cl != nil && !o.create {
		var got deploy.UploadInfoOut
		var ae *apiError
		switch err := cl.call(ctx, "builds.upload_info", m{"service": service}, &got); {
		case errors.As(err, &ae) && ae.Code == "unknown_action":
			return errors.New(oldPanel)
		case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
			return errors.New(plain(err) + " (add --create to make the app)")
		case err != nil:
			return err
		}
		app = got
	} else if o.create && o.dryRun {
		assumed = "--create makes a new app"
	}
	named, port, err := peekConfig(folder, app.ConfigPath)
	if err != nil {
		return err
	}
	// Where the build looks: the Dockerfile is inside the context folder.
	dockerfile := path.Join(app.ContextDir, first(named, app.Dockerfile, "Dockerfile"))
	if err := hasDockerfile(folder, dockerfile, app.ContextDir, cl); err != nil {
		return err
	}
	opts := uparchive.Options{IncludeEnv: o.includeEnv, Include: o.include, List: o.dryRun,
		Dockerfile: dockerfile, Context: app.ContextDir,
		// Where the build would look, when the app does not read the file.
		Config: first(app.ConfigPath, path.Join(app.ContextDir, appconfig.FileName))}
	if assumed != "" {
		c.note("Assumed ./Dockerfile and all of the folder: %s.", assumed)
	}

	// The archive has no name on disk, so nothing is left behind however this ends.
	f, err := os.CreateTemp("", "serverdock-up-*")
	if err != nil {
		return err
	}
	defer f.Close()
	if err := os.Remove(f.Name()); err != nil {
		return err
	}
	sum := sha256.New()
	rep, err := uparchive.Write(ctx, io.MultiWriter(f, sum), folder, opts)
	if err != nil {
		return err
	}
	if o.dryRun {
		c.note("%s", folder)
		c.report(rep)
		c.noteSyntax(folder, dockerfile)
		c.note("Nothing was sent.")
		return nil
	}
	c.note("%s on %s", service, cl.p.URL)
	c.report(rep)
	c.noteSyntax(folder, dockerfile)
	if !o.yes {
		if !c.tty {
			return usageError("add --yes to send without being asked")
		}
		fmt.Fprintf(c.err, "Deploy this folder to %s? [y/N] ", agent.CleanText(service, 200))
		line, _ := in.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			return errors.New("nothing was sent")
		}
	}
	if o.create {
		project, name, _ := strings.Cut(service, "/")
		create := m{"project": project, "name": name, "upload": true}
		if o.port != 0 {
			create["container_port"] = o.port
		}
		if err := cl.call(ctx, "services.create", create, nil); err != nil {
			if strings.Contains(plain(err), `unknown field "upload"`) {
				return errors.New(oldPanel)
			}
			var ae *apiError
			switch {
			case errors.As(err, &ae) && ae.Status == http.StatusConflict && strings.Contains(ae.Message, "already exists"):
				return errors.New(sentence(err) + ": run this again without --create")
			case errors.As(err, &ae) && ae.Status >= http.StatusInternalServerError && ae.Code != "unavailable" && ae.Code != "updating":
				// Something on the way answered, not the action: it may have run.
				return errors.New(sentence(err) + ". It may have started all the same: look before you try again")
			}
			return unsure(err)
		}
		c.note("Created %s.", service)
	}
	// Until a build is queued, every failure leaves nothing built, and after --create an app.
	nothing := func(err error) error {
		text := sentence(err) + ". Nothing was built"
		if o.create {
			text += ", but " + agent.CleanText(service, 200) + " exists now: run this again without --create"
		}
		return errors.New(text)
	}
	var begun deploy.UploadBeginOut
	if err := cl.call(ctx, "builds.upload_begin", m{"service": service, "bytes": rep.Packed, "unpacked_bytes": rep.Unpacked}, &begun); err != nil {
		return nothing(err)
	}
	// Only a name that the panel took is kept; --service replaces what was kept.
	if remembered != service {
		if err := c.remember(cl.p.URL, folder, service); err != nil {
			c.note("The app could not be remembered for this folder: %s", plain(err))
		}
	}
	// A domain can be added once the version with the file's port is live.
	if port != 0 && begun.NoPort {
		c.note("Note: serverdock.toml names port %d, but the app has no port of its own. A domain or a public port can be added once this version is live.", port)
	}
	if begun.ReplacedByPush {
		c.note("Note: %s is built from git too: the next push replaces this.", service)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	c.note("Sending %s.", size(rep.Packed))
	sha := hex.EncodeToString(sum.Sum(nil))
	got, err := cl.put(ctx, begun.Upload, f, rep.Packed)
	if err != nil {
		return nothing(err)
	}
	if got != sha {
		return nothing(errors.New("what the panel received is not what was sent"))
	}
	// A Ctrl-C from here on is answered by followBuild: the build may be queued.
	c.listen()
	var b deploy.BuildStartOut
	if err := cl.call(ctx, "builds.start_upload", alsoStart(m{"service": service, "upload": begun.Upload, "sha256": sha}, o.start), &b); err != nil {
		var ae *apiError
		switch {
		// "unavailable" and "updating" are refusals: nothing was queued.
		case errors.As(err, &ae) && (ae.Status < http.StatusInternalServerError || ae.Code == "unavailable" || ae.Code == "updating"):
			return nothing(err)
		case ae != nil: // something on the way answered, not the action: it may have run
			return errors.New(sentence(err) + ". It may have started all the same: look before you try again")
		}
		return unsure(err)
	}
	return c.followBuild(ctx, cl, service, b.Build)
}

// oldPanel is said of a panel that does not know these actions.
const oldPanel = "this panel cannot take a folder yet: update ServerDock on the server first"

// noteSyntax says before anything is sent that a "# syntax=" line is not followed. Nothing
// outside the folder is read.
func (c *cli) noteSyntax(folder, dockerfile string) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return
	}
	defer root.Close()
	name := filepath.FromSlash(dockerfile)
	if st, err := root.Stat(name); err != nil || !st.Mode().IsRegular() {
		return
	}
	f, err := root.Open(name)
	if err != nil {
		return
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, uparchive.SyntaxHead))
	if line := uparchive.SyntaxLine(head); err == nil && line != "" {
		c.note("Note: %s", uparchive.SyntaxIgnored(line))
	}
}

// peekConfig is the Dockerfile and the port that the folder's config file names, at where
// the build reads it; none when there is no file, or the app does not read it. Nothing
// outside the folder is read.
func peekConfig(folder, where string) (string, int, error) {
	if where == "" {
		return "", 0, nil
	}
	root, err := os.OpenRoot(folder)
	if err != nil {
		return "", 0, err
	}
	defer root.Close()
	// Not a plain file, or not there: the build says what it makes of that.
	if st, err := root.Stat(filepath.FromSlash(where)); err != nil || !st.Mode().IsRegular() {
		return "", 0, nil
	}
	f, err := root.Open(filepath.FromSlash(where))
	if err != nil {
		return "", 0, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, appconfig.MaxBytes+1))
	if err != nil {
		return "", 0, err
	}
	return appconfig.Peek(data)
}

// hasDockerfile refuses a folder with nothing to build, before anything is sent or made.
func hasDockerfile(folder, dockerfile, contextDir string, cl *client) error {
	has := func(name string) bool {
		_, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(name)))
		return !errors.Is(err, fs.ErrNotExist)
	}
	if has(dockerfile) {
		return nil
	}
	if slices.ContainsFunc([]string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}, has) {
		where := "the panel's Compose page"
		if cl != nil {
			where = cl.p.URL + ", on the Compose page"
		}
		return errors.New("this folder is a Compose project without a Dockerfile: it is not sent from here. Add it in " + where)
	}
	text := "there is no Dockerfile at " + agent.CleanText(dockerfile, 200) + " in this folder, so nothing was sent"
	if contextDir != "" {
		text += ". This app builds its folder " + agent.CleanText(contextDir, 200) + ": give the root of the repository, not that folder"
	}
	return errors.New(text)
}

// report says what goes and what stays, what may be secret first.
func (c *cli) report(r uparchive.Report) {
	for _, s := range r.Secrets {
		c.note("  Left out, %s: %s", s.Reason, s.Path)
	}
	for _, s := range r.Included {
		c.note("  SENT, although by its name it may hold a secret: %s", s)
	}
	for _, s := range r.Maybe {
		c.note("  SENT, may hold a secret: %s", s)
	}
	for _, s := range r.Names {
		c.note("  Sends: %s", s)
	}
	c.note("  %d files, %s (%s to send).", r.Files, size(r.Unpacked), size(r.Packed))
	if len(r.LeftOut) == 0 {
		return
	}
	var names []string
	for _, l := range r.LeftOut[:min(len(r.LeftOut), 20)] {
		names = append(names, l.Path+" ("+l.Reason+")")
	}
	more := len(r.LeftOut) - len(names) + r.More
	if more > 0 {
		names = append(names, fmt.Sprintf("and %d more", more))
	}
	c.note("  Left out: %s", strings.Join(names, ", "))
}

func size(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

// put sends the archive to the upload that was begun, over the same pinned connection
// rules as every call, and returns the SHA-256 the panel counted.
func (c *client) put(ctx context.Context, id string, body io.Reader, n int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, c.p.URL+"/api/v1/uploads/"+url.PathEscape(id), io.NopCloser(body))
	if err != nil {
		return "", err
	}
	req.ContentLength = n
	req.Header.Set("Authorization", "Bearer "+c.p.Token)
	req.Header.Set("Content-Type", "application/gzip")
	hc := *c.http
	hc.Timeout = uploads.Total
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		SHA256 string `json:"sha256"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	jerr := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out)
	switch {
	case jerr == nil && out.Error != nil:
		return "", &apiError{Status: resp.StatusCode, Code: out.Error.Code, Message: agent.CleanLogText(out.Error.Message, 2048)}
	case jerr != nil || resp.StatusCode != http.StatusOK:
		return "", &apiError{Status: resp.StatusCode, Code: "not_a_panel", Message: fmt.Sprintf("the upload was not taken (HTTP %d)", resp.StatusCode)}
	}
	return out.SHA256, nil
}

// ---- which app a folder goes to --------------------------------------------------

// targets are kept beside the sign-in, never in the folder: panel and folder to app.
func (c *cli) targetsPath() string { return filepath.Join(filepath.Dir(c.path), "up.json") }

func (c *cli) targets() map[string]string {
	t := map[string]string{}
	f, err := os.Open(c.targetsPath())
	if err != nil {
		return t
	}
	defer f.Close()
	if json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&t) != nil || t == nil {
		return map[string]string{}
	}
	return t
}

func (c *cli) target(panel, folder string) string { return c.targets()[panel+" "+folder] }

func (c *cli) remember(panel, folder, service string) error {
	t := c.targets()
	t[panel+" "+folder] = service
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	// The directory holds the sign-in, so it is there and private.
	f, err := os.CreateTemp(filepath.Dir(c.path), ".up-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, werr := f.Write(b)
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), c.targetsPath())
}
