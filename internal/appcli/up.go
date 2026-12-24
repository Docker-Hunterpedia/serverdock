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
  --dry-run        list what would be sent and left out, and send nothing
  --include-env    send the .env files too
  --include PATH   send a file or folder that was left out because it may hold a secret
  --json           print the panel's answer about the deploy as it is

Files that .dockerignore names are left out, and so are .git, .env files and keys.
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
	service                         string
	create, yes, dryRun, includeEnv bool
	port                            int
	include                         []string
}

func (c *cli) up(ctx context.Context, args []string) error {
	var o upOptions
	pos, err := c.parse("up", args, -1, func(fl *flag.FlagSet) {
		fl.StringVar(&o.service, "service", "", "")
		fl.BoolVar(&o.create, "create", false, "")
		fl.IntVar(&o.port, "port", 0, "")
		fl.BoolVar(&o.yes, "yes", false, "")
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
	service, remembered := o.service, ""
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
		if p, n, ok := strings.Cut(service, "/"); !ok || p == "" || n == "" {
			return usageError("an app is named PROJECT/NAME")
		}
	}

	opts := uparchive.Options{IncludeEnv: o.includeEnv, Include: o.include, List: o.dryRun}
	dockerfile := "Dockerfile"
	if cl != nil && !o.create {
		var s deploy.ServiceOut
		var ae *apiError
		switch err := cl.call(ctx, "services.get", m{"service": service}, &s); {
		case errors.As(err, &ae) && ae.Status == http.StatusForbidden: // a one-app token: the usual names
		case errors.As(err, &ae) && ae.Status == http.StatusNotFound:
			return errors.New(plain(err) + " (add --create to make the app)")
		case err != nil:
			return err
		case s.Git != nil:
			dockerfile = path.Join(s.Git.ContextDir, first(s.Git.Dockerfile, "Dockerfile"))
			opts.Dockerfile = dockerfile
		}
	}
	if err := composeOnly(folder, dockerfile, cl); err != nil {
		return err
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
	if cl == nil {
		c.note("%s", folder)
		c.report(rep)
		c.note("Nothing was sent.")
		return nil
	}
	c.note("%s on %s", service, cl.p.URL)
	c.report(rep)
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
	if remembered == "" {
		if err := c.remember(cl.p.URL, folder, service); err != nil {
			c.note("The app could not be remembered for this folder: %s", plain(err))
		}
	}

	if o.create {
		project, name, _ := strings.Cut(service, "/")
		create := m{"project": project, "name": name, "upload": true}
		if o.port != 0 {
			create["container_port"] = o.port
		}
		if err := cl.call(ctx, "services.create", create, nil); err != nil {
			return unsure(err)
		}
		c.note("Created %s.", service)
	}
	var begun deploy.UploadBeginOut
	if err := cl.call(ctx, "builds.upload_begin", m{"service": service, "bytes": rep.Packed, "unpacked_bytes": rep.Unpacked}, &begun); err != nil {
		return err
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
		return err
	}
	if got != sha {
		return errors.New("what the panel received is not what was sent; try again")
	}
	var b deploy.BuildStartOut
	if err := cl.call(ctx, "builds.start_upload", m{"service": service, "upload": begun.Upload, "sha256": sha}, &b); err != nil {
		return unsure(err)
	}
	return c.followBuild(ctx, cl, service, b.Build)
}

// composeOnly refuses a folder that is a Compose project and has nothing to build alone.
func composeOnly(folder, dockerfile string, cl *client) error {
	has := func(name string) bool {
		_, err := os.Lstat(filepath.Join(folder, filepath.FromSlash(name)))
		return !errors.Is(err, fs.ErrNotExist)
	}
	if has(dockerfile) || has("serverdock.toml") || !slices.ContainsFunc([]string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}, has) {
		return nil
	}
	where := "the panel's Compose page"
	if cl != nil {
		where = cl.p.URL + ", on the Compose page"
	}
	return errors.New("this folder is a Compose project without a Dockerfile: it is not sent from here. Add it in " + where)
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
