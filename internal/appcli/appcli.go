package appcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf16"

	"golang.org/x/term"

	"github.com/Docker-Hunterpedia/serverdock/internal/actions"
	"github.com/Docker-Hunterpedia/serverdock/internal/agent"
	"github.com/Docker-Hunterpedia/serverdock/internal/deploy"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/pki"
)

// Exit codes. `run` ends with the command's own.
const (
	exitOK       = 0
	exitFailed   = 1
	exitUsage    = 2
	exitTimedOut = 124 // like timeout(1)
	exitNotRun   = 125 // like docker run: ServerDock could not run it, or its end is not known
	exitStopped  = 130 // like a shell after Ctrl-C
)

const usageText = `usage: serverdock app <command>

  login https://PANEL [--fingerprint AB:CD:...]   sign in with an API token (asked for, never an argument)
  logout                                           forget the token on this computer
  list                                             the apps
  info APP                                         one app
  deploy APP [--image REF | --commit SHA]          deploy it (an app from git is built first)
  redeploy APP                                     run the live version again in a new container
  rollback APP --to N                              run an earlier version again
  restart APP                                      restart its container (a short outage)
  envs PROJECT                                     its environments, side by side
  previews PROJECT                                 the previews of its pull requests
  previews PROJECT rebuild NUMBER                  build and deploy one again
  promote APP [--to APP]                           what it runs when this arrives, on another app (default: production's)
  logs APP [--tail N] [--grep PATTERN]             its newest output
  run APP [--timeout 1h] -- COMMAND [ARG...]       run a command once in its live version
  jobs APP                                         its scheduled jobs
  adopt list                                       apps taken over from containers that already ran (admin token)
  adopt status PROJECT                             one of them (admin token); exit 0 adopted or closed by a
                                                   person, 1 not, 125 still working
  call ACTION [JSON | -]                           any action of the API

Adopting, going back and finishing are done in the panel: they need a signed-in session.
To send the folder you are in to an app, see: serverdock up --help

APP is PROJECT/NAME. deploy, redeploy, rollback and promote wait for the end; --no-wait returns at once.
A stopped app is not deployed unless you add --start, which starts it too. One that an administrator
stopped needs an admin token.
--json prints the panel's answer as it is.
`

type cli struct {
	in       io.Reader
	out, err io.Writer
	tty      bool // standard input is a terminal
	password func() (string, error)
	path     string // the stored sign-in
	poll     time.Duration
	patience time.Duration // how long an unreachable panel is waited for
	signals  chan os.Signal
	listen   func() // from here on a signal goes to signals
	json     bool
}

// Main runs `serverdock app ...`.
func Main(args []string, stdout, stderr io.Writer) int {
	c, err := newCLI(stdout, stderr)
	if err != nil {
		fmt.Fprintln(stderr, "serverdock app:", err)
		return exitFailed
	}
	return c.run(args)
}

func newCLI(stdout, stderr io.Writer) (*cli, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return nil, err
	}
	c := &cli{
		in: os.Stdin, out: stdout, err: stderr, path: filepath.Join(dir, "serverdock", "cli.json"),
		tty: term.IsTerminal(int(os.Stdin.Fd())), poll: time.Second, patience: 2 * time.Minute, signals: make(chan os.Signal, 2),
	}
	// Ctrl-C ends the program as usual, except while it waits for something that goes on.
	c.listen = func() { signal.Notify(c.signals, os.Interrupt, syscall.SIGTERM) }
	c.password = func() (string, error) {
		fd := int(os.Stdin.Fd())
		if was, err := term.GetState(fd); err == nil { // a Ctrl-C here must not leave the terminal silent
			sig, done := make(chan os.Signal, 1), make(chan struct{})
			signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
			defer func() { signal.Stop(sig); close(done) }()
			go func() {
				select {
				case <-sig:
					_ = term.Restore(fd, was)
					fmt.Fprintln(stderr)
					os.Exit(exitStopped)
				case <-done:
				}
			}()
		}
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(stderr)
		return string(b), err
	}
	return c, nil
}

// usageError is a command line that can't be run.
type usageError string

func (e usageError) Error() string { return string(e) }

// codeError ends the program with a code; its text, if any, is printed.
type codeError struct {
	code int
	text string
}

func (e *codeError) Error() string { return e.text }

func (c *cli) run(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(c.err, usageText)
		return exitUsage
	}
	cmds := map[string]func(context.Context, []string) error{
		"login": c.login, "logout": c.logout, "list": c.list, "info": c.info, "deploy": c.deploy, "redeploy": c.redeploy, "rollback": c.rollback,
		"restart": c.restart, "envs": c.envs, "previews": c.previews, "promote": c.promote, "logs": c.logs, "run": c.command, "jobs": c.jobs, "call": c.call, "adopt": c.adopt,
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.out, usageText)
		return exitOK
	}
	cmd, ok := cmds[args[0]]
	if !ok {
		fmt.Fprintf(c.err, "serverdock app: unknown command %q\n\n%s", args[0], usageText)
		return exitUsage
	}
	return c.exit("serverdock app "+args[0], cmd(context.Background(), args[1:]))
}

// exit prints why a command failed and gives its exit code.
func (c *cli) exit(name string, err error) int {
	var ue usageError
	var ce *codeError
	switch {
	case err == nil:
		return exitOK
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(c.out, usageText)
		return exitOK
	case errors.As(err, &ue):
		fmt.Fprintf(c.err, "%s: %s\n", name, ue)
		return exitUsage
	case errors.As(err, &ce):
		if ce.text != "" {
			fmt.Fprintf(c.err, "%s: %s\n", name, ce.text)
		}
		return ce.code
	}
	fmt.Fprintf(c.err, "%s: %s\n", name, plain(err))
	return exitFailed
}

// plain says what went wrong in words a person can use.
func plain(err error) string {
	var ae *apiError
	var ue *url.Error
	switch {
	case errors.Is(err, errPin):
		return errPin.Error()
	case untrusted(err):
		return "this computer does not trust the panel's certificate (any more): sign in again"
	case errors.As(err, &ae):
		if ae.Code == "unauthenticated" || ae.Code == "token_expired" {
			return "the panel did not accept the token (" + ae.Message + "): sign in again with a new one"
		}
		if ae.Code == jobs.LockedCode {
			return lockedText(ae)
		}
		return ae.Message
	case errors.As(err, &ue):
		return "the panel could not be reached: " + agent.CleanText(ue.Err.Error(), 300)
	}
	return agent.CleanText(err.Error(), 600)
}

// lockedText is the refusal of a locked app. In a CI job, whose log may be public, it leaves
// out the reason and who locked it (plan 0074).
func lockedText(e *apiError) string {
	text := e.Message
	if inCI() {
		text = e.Service + ": " + strings.TrimSuffix(e.Public, ".") + "."
	}
	return text + " Lift it in the dashboard."
}

// inCI is whether this runs in a CI job: CI services set CI.
func inCI() bool { return os.Getenv("CI") != "" }

// parse reads flags that stand before, between and after the arguments.
func (c *cli) parse(name string, args []string, want int, def func(*flag.FlagSet)) ([]string, error) {
	fl := flag.NewFlagSet(name, flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	if name != "login" && name != "logout" {
		fl.BoolVar(&c.json, "json", false, "")
	}
	if def != nil {
		def(fl)
	}
	var pos []string
	for {
		if err := fl.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, usageError(err.Error())
		}
		if fl.NArg() == 0 {
			break
		}
		pos, args = append(pos, fl.Arg(0)), fl.Args()[1:]
	}
	if want >= 0 && len(pos) != want {
		return nil, usageError("see serverdock app help")
	}
	return pos, nil
}

func (c *cli) client() (*client, error) {
	p, err := loadProfile(c.path)
	if err != nil {
		return nil, err
	}
	return newClient(p)
}

type m = map[string]any

// ask runs one action; with --json its answer is printed and out stays empty.
func (c *cli) ask(ctx context.Context, action string, in, out any) (printed bool, err error) {
	cl, err := c.client()
	if err != nil {
		return false, err
	}
	raw, err := cl.raw(ctx, action, in)
	if err != nil {
		return false, err
	}
	if c.json {
		return true, c.printJSON(raw)
	}
	if json.Unmarshal(raw, out) != nil {
		return false, errAnswer
	}
	return false, nil
}

// withoutLockWords leaves the reason and the name out of every deploy lock in an answer: a CI
// log may be public, and lockedText and info leave them out there too (plan 0074).
func withoutLockWords(raw json.RawMessage) (json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case m:
			if lock, ok := v["lock"].(m); ok {
				delete(lock, "reason")
				delete(lock, "by")
			}
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(v)
	return json.Marshal(v)
}

// printJSON prints an answer without changing it: what could steer a terminal is escaped. In a
// CI job the words of a deploy lock are left out.
func (c *cli) printJSON(raw json.RawMessage) error {
	if inCI() {
		var err error
		if raw, err = withoutLockWords(raw); err != nil {
			return errAnswer
		}
	}
	var v strings.Builder
	enc := json.NewEncoder(&v)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(raw); err != nil {
		return errAnswer
	}
	var b strings.Builder
	for _, r := range v.String() {
		switch {
		case r == '\n' || (!unicode.IsControl(r) && !unicode.Is(unicode.Cf, r)):
			b.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, hi, lo)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	_, err := io.WriteString(c.out, b.String())
	return err
}

func (c *cli) printValue(v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.printJSON(raw)
}

// say prints one line made of the panel's text.
func (c *cli) say(format string, a ...any) {
	fmt.Fprintln(c.out, agent.CleanText(fmt.Sprintf(format, a...), 4096))
}

// note prints a line about the progress, apart from the result.
func (c *cli) note(format string, a ...any) {
	fmt.Fprintln(c.err, agent.CleanText(fmt.Sprintf(format, a...), 4096))
}

func (c *cli) table(rows [][]string) {
	tw := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	for _, r := range rows {
		for i := range r {
			if r[i] = strings.TrimSpace(agent.CleanText(r[i], 200)); r[i] == "" {
				r[i] = "-"
			}
		}
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

// ---- sign-in ----

func (c *cli) login(ctx context.Context, args []string) error {
	var pin string
	given := false
	pos, err := c.parse("login", args, 1, func(fl *flag.FlagSet) {
		fl.Func("fingerprint", "", func(s string) error { pin, given = pinOf(s), true; return nil })
	})
	if err != nil {
		return err
	}
	base, err := panelURL(pos[0])
	if err != nil {
		return usageError(err.Error())
	}
	in := bufio.NewReader(c.in)
	if given {
		if _, err := pki.ParseFingerprint(pin); err != nil { // an empty one too: never "accept any"
			return usageError("--fingerprint: " + err.Error())
		}
	} else {
		leaf, err := probe(ctx, base)
		if err != nil {
			return err
		}
		if leaf != nil {
			if pin, err = c.trust(in, base, leaf.Raw); err != nil {
				return err
			}
		}
	}
	tok, err := c.token(in)
	if err != nil {
		return err
	}
	p := profile{URL: base, Pin: pin, Token: tok}
	if err := p.check(); err != nil {
		return errors.New("that is not an API token: it starts with sd_ (Settings › Security › API tokens)")
	}
	cl, err := newClient(p)
	if err != nil {
		return err
	}
	// A token that may only upload is refused here, but only after it was accepted.
	var refused *apiError
	if err := cl.call(ctx, "system.info", m{}, nil); err != nil && !(errors.As(err, &refused) && refused.Status == http.StatusForbidden && refused.Code == "denied") {
		return err
	}
	if err := saveProfile(c.path, p); err != nil {
		return err
	}
	fmt.Fprintf(c.out, "Signed in to %s. The token is in %s, for you only.\n", base, c.path)
	return nil
}

// pinOf also takes a fingerprint as the server's log and browsers show it: AB:CD:… .
func pinOf(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) == 95 && strings.Count(s, ":") == 31 {
		return "sha256:" + strings.ReplaceAll(s, ":", "")
	}
	return s
}

// trust asks a person to compare a certificate the system does not trust.
func (c *cli) trust(in *bufio.Reader, base string, der []byte) (string, error) {
	const where = "On the server, `sudo journalctl -u serverdock | grep 'panel certificate'` prints the real one."
	if !c.tty {
		return "", errors.New("this computer does not trust the certificate of " + base + ". Give the panel's own with --fingerprint AB:CD:... " + where)
	}
	fmt.Fprintf(c.err, "This computer does not trust the certificate of %s. A panel without a domain has its own.\n\n  %s\n\n%s\nType yes only if they are the same: ", base, pki.PanelFingerprint(der), where)
	line, _ := in.ReadString('\n')
	if strings.TrimSpace(line) != "yes" {
		return "", errors.New("not signed in: the certificate was not accepted")
	}
	return pki.Fingerprint(der), nil
}

func (c *cli) token(in *bufio.Reader) (string, error) {
	if c.tty {
		fmt.Fprint(c.err, "API token: ")
		s, err := c.password()
		if err != nil {
			return "", errors.New("the token could not be read from the terminal")
		}
		return strings.TrimSpace(s), nil
	}
	s, err := in.ReadString('\n')
	if err != nil && strings.TrimSpace(s) == "" {
		return "", errors.New("no token was given on standard input")
	}
	return strings.TrimSpace(s), nil
}

func (c *cli) logout(_ context.Context, args []string) error {
	if _, err := c.parse("logout", args, 0, nil); err != nil {
		return err
	}
	if err := os.Remove(c.path); errors.Is(err, fs.ErrNotExist) {
		return errNotSignedIn
	} else if err != nil {
		return err
	}
	fmt.Fprintln(c.out, "The token is gone from this computer. It still works until you revoke it in Settings › Security.")
	return nil
}

// ---- reads ----

func (c *cli) list(ctx context.Context, args []string) error {
	if _, err := c.parse("list", args, 0, nil); err != nil {
		return err
	}
	var out deploy.ServicesOut
	if done, err := c.ask(ctx, "services.list", m{}, &out); done || err != nil {
		return err
	}
	if len(out.Services) == 0 {
		c.say("There are no apps yet.")
		return nil
	}
	rows := [][]string{{"APP", "STATE", "VERSION", "SERVER", "IMAGE"}}
	for _, s := range out.Services {
		rows = append(rows, []string{s.Service, state(s), version(s), s.Server, s.ImageRef})
	}
	c.table(rows)
	return nil
}

func version(s deploy.ServiceOut) string {
	if s.ActiveDeploy == nil {
		return ""
	}
	return fmt.Sprintf("#%d", *s.ActiveDeploy)
}

func state(s deploy.ServiceOut) string {
	st := strings.ReplaceAll(s.State, "_", " ")
	if s.Maintenance {
		st += ", maintenance"
	}
	return st
}

func (c *cli) info(ctx context.Context, args []string) error {
	pos, err := c.parse("info", args, 1, nil)
	if err != nil {
		return err
	}
	var s deploy.ServiceOut
	if done, err := c.ask(ctx, "services.get", m{"service": pos[0]}, &s); done || err != nil {
		return err
	}
	rows := [][]string{{"App", s.Service}, {"State", state(s)}, {"Live version", version(s)}, {"Server", s.Server}}
	if l := s.Lock; l != nil {
		rows = append(rows, []string{"Deploys", lockRow(*l)})
	}
	if s.Git != nil {
		rows = append(rows, []string{"Source", s.Git.RepoURL + " (" + s.Git.Branch + ")"})
	} else {
		rows = append(rows, []string{"Image", s.ImageRef})
	}
	for _, d := range s.Domains {
		rows = append(rows, []string{"Domain", d.Name})
	}
	if l := s.LastDeploy; l != nil {
		rows = append(rows, []string{"Last deploy", fmt.Sprintf("#%d %s", l.Number, l.Status)})
	}
	if len(s.PendingChanges) > 0 {
		rows = append(rows, []string{"Applies at the next deploy", strings.Join(s.PendingChanges, ", ")})
	}
	for _, w := range s.Warnings {
		rows = append(rows, []string{"Warning", w.Message})
	}
	c.table(rows)
	return nil
}

// lockRow says that an app's deploys are locked; outside CI also since when and why.
func lockRow(l deploy.LockOut) string {
	if inCI() {
		return "locked"
	}
	text := "locked"
	if l.By != "" {
		text += " by " + l.By
	}
	if at, err := time.Parse(time.RFC3339, l.At); err == nil {
		text += " since " + at.UTC().Format("2 January")
	}
	return text + ": '" + agent.CleanText(l.Reason, 800) + "'"
}

func (c *cli) jobs(ctx context.Context, args []string) error {
	pos, err := c.parse("jobs", args, 1, nil)
	if err != nil {
		return err
	}
	var out deploy.CronListOut
	if done, err := c.ask(ctx, "cron.list", m{"service": pos[0]}, &out); done || err != nil {
		return err
	}
	if len(out.Jobs) == 0 {
		c.say("%s has no scheduled jobs.", pos[0])
		return nil
	}
	rows := [][]string{{"JOB", "SCHEDULE", "NEXT", "LAST", "COMMAND"}}
	for _, j := range out.Jobs {
		next, last := j.NextAt, ""
		if j.Off {
			next = "off"
		}
		if j.Last != nil {
			last = strings.ReplaceAll(j.Last.State, "_", " ")
		}
		rows = append(rows, []string{j.Name, j.Schedule + " " + j.Timezone, next, last, strings.Join(j.Command, " ")})
	}
	c.table(rows)
	return nil
}

func (c *cli) logs(ctx context.Context, args []string) error {
	tail, grep := 200, "^"
	pos, err := c.parse("logs", args, 1, func(fl *flag.FlagSet) {
		fl.IntVar(&tail, "tail", tail, "")
		fl.StringVar(&grep, "grep", grep, "")
	})
	if err != nil {
		return err
	}
	// A search returns the first matches of the lines it reads, so without a pattern more
	// lines than it returns would drop the newest ones.
	if grep == "^" && tail > deploy.SearchMaxMatches {
		return usageError(fmt.Sprintf("--tail can be at most %d without --grep", deploy.SearchMaxMatches))
	}
	var out deploy.SearchOut
	if done, err := c.ask(ctx, "logs.search", m{"services": pos, "query": grep, "tail": tail}, &out); done || err != nil {
		return err
	}
	for _, l := range out.Matches {
		fmt.Fprintln(c.out, agent.CleanLogText(l.Line, 64<<10))
	}
	for _, s := range out.Services {
		if s.Note != "" {
			c.note("%s: %s", s.Service, s.Note)
		}
	}
	if out.Truncated {
		c.note("More lines matched than the %d shown, and the newest are among the missing: use a narrower pattern or a smaller --tail.", len(out.Matches))
	}
	return nil
}

func (c *cli) call(ctx context.Context, args []string) error {
	pos, err := c.parse("call", args, -1, nil)
	if err != nil {
		return err
	}
	if len(pos) < 1 || len(pos) > 2 {
		return usageError("give an action, and its input as JSON or - to read it from standard input")
	}
	in := []byte("{}")
	if len(pos) == 2 {
		in = []byte(pos[1])
		if pos[1] == "-" {
			if in, err = io.ReadAll(io.LimitReader(c.in, actions.MaxInputBytes+1)); err != nil {
				return err
			}
		}
	}
	if !json.Valid(in) {
		return usageError("the input is not JSON") // never quoted: it may hold a secret
	}
	c.json = true
	_, err = c.ask(ctx, pos[0], json.RawMessage(in), nil)
	return err
}
