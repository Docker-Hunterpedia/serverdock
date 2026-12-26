package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/bundle"
	"github.com/Docker-Hunterpedia/serverdock/internal/checks"
	"github.com/Docker-Hunterpedia/serverdock/internal/datadir"
)

// `serverdock doctor --bundle FILE` (plan 0009 step 9, D15). This file reads the host and
// hands the parts to internal/bundle, which redacts and writes them.

// bundleHost is the host as the bundle sees it. Root is "" on a real host and a temporary
// directory in a test.
type bundleHost struct {
	Root string
	// DataDir overrides DATA's path (a test points it at a real data directory).
	DataDir    string
	Run        checks.Runner
	StatusJSON func(ctx context.Context) string
	Docker     func(ctx context.Context) string
	Database   func(dir string) (checks.DBState, error)
	// AppSecrets decrypts the app secrets held in the database (nil: appSecretValues).
	AppSecrets func(dir string) ([]string, error)
	Now        func() time.Time
}

func (h bundleHost) p(abs string) string { return filepath.Join(h.Root, abs) }

// source reads every part. A part that cannot be read says so in its own text; it never
// stops the bundle, except that unreadable known secrets leave the journal out.
func (h bundleHost) source(ctx context.Context, rep *checks.Report) bundle.Source {
	var doctor, vj bytes.Buffer
	rep.WriteText(&doctor)
	enc := json.NewEncoder(&vj)
	enc.SetIndent("", "  ")
	_ = enc.Encode(currentVersionInfo())
	s := bundle.Source{Time: time.Now(), VersionJSON: vj.String(), DoctorText: doctor.String()}
	if h.Now != nil {
		s.Time = h.Now()
	}
	if h.StatusJSON != nil {
		s.StatusJSON = h.StatusJSON(ctx)
	}
	unitExists := false
	if b, err := readCapped(h.p(instUnit), 64<<10); err == nil {
		s.Unit = string(b)
		unitExists = true
		// Verbatim only when it is exactly the unit ServerDock writes.
		if m := unitGroupRe().FindStringSubmatch(s.Unit); m != nil {
			s.UnitStock = s.Unit == unitText(m[1])
		}
	}
	for _, n := range listConf(h.p(instDropIns)) {
		if b, err := readCapped(filepath.Join(h.p(instDropIns), n), 64<<10); err == nil {
			s.DropIns = append(s.DropIns, bundle.DropIn{Name: n, Body: string(b)})
		} else {
			s.DropIns = append(s.DropIns, bundle.DropIn{Name: n + " (could not be read)"})
		}
	}
	if b, err := readCapped(h.p(instServerEnv), 64<<10); err == nil {
		s.ServerEnv = string(b)
	}
	if h.Docker != nil {
		s.Docker = h.Docker(ctx)
	}
	data := h.p(instData)
	if h.DataDir != "" {
		data = h.DataDir
	}
	s.SecretsErr = dataWasRead(data, unitExists)
	if s.SecretsErr == nil {
		s.KnownSecrets, s.SecretsErr = knownSecrets(data)
	}
	if s.SecretsErr == nil {
		app, err := h.appSecrets(data)
		s.KnownSecrets = append(s.KnownSecrets, app...)
		s.SecretsErr = err
	}
	s.Journal = func() (string, error) {
		if h.Run == nil {
			return "", errors.New("no way to run journalctl")
		}
		jctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		out, err := h.Run.Run(jctx, "journalctl", "-u", "serverdock", "-n", fmt.Sprint(bundle.MaxJournalLines), "--no-pager", "-o", "short-iso")
		if err != nil && len(out) == 0 {
			return "", err
		}
		return string(out), nil
	}
	if r, err := os.OpenRoot(data); err == nil {
		s.DataListing = bundle.ListData(r, datadir.SecretPaths())
		s.DatabaseFacts = h.databaseFacts(r, data)
		r.Close()
	} else {
		s.DataListing = "DATA could not be opened.\n"
		s.DatabaseFacts = "The database was not looked at.\n"
	}
	return s
}

// dataWasRead says whether DATA was found and looked at well enough for "no secret files
// here" to mean "no secrets". Only then may the journal in. A wrong --data would otherwise
// look like an install without secrets. A missing DATA, or a DATA without the database,
// leaves the journal out.
func dataWasRead(data string, unitExists bool) error {
	r, err := os.OpenRoot(data)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("DATA was not found at %s, so the journal is left out", data)
	}
	if err != nil {
		return fmt.Errorf("DATA at %s could not be opened, so the journal is left out", data)
	}
	defer r.Close()
	if _, err := r.Lstat("serverdock.db"); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// With no database there is nothing to check the journal against. The journal
			// can still hold an earlier install's lines (after a purge that kept DATA as a
			// mount point, say), so it is always left out.
			if unitExists {
				return fmt.Errorf("DATA at %s has no serverdock.db although the service is installed (is --data right?), so the journal is left out", data)
			}
			return fmt.Errorf("DATA at %s has no serverdock.db, so there is nothing to check the journal against and it is left out", data)
		}
		return fmt.Errorf("the database file in DATA could not be looked at, so the journal is left out")
	}
	return nil
}

func listConf(dir string) []string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".conf") {
			out = append(out, e.Name())
		}
	}
	return out
}

func (h bundleHost) appSecrets(data string) ([]string, error) {
	if h.AppSecrets != nil {
		return h.AppSecrets(data)
	}
	return appSecretValues(data)
}

func (h bundleHost) databaseFacts(r *os.Root, data string) string {
	var b strings.Builder
	for _, n := range []string{"serverdock.db", "serverdock.db-wal"} {
		if st, err := r.Lstat(n); err == nil {
			fmt.Fprintf(&b, "%s: %d bytes\n", n, st.Size())
		} else {
			fmt.Fprintf(&b, "%s: not there\n", n)
		}
	}
	if h.Database != nil {
		st, err := h.Database(data)
		switch {
		case err != nil:
			b.WriteString("The database could not be read.\n")
		case st.Refused != "":
			fmt.Fprintf(&b, "A start would refuse this database: %s\n", st.Refused)
		case st.Unclean:
			b.WriteString("The last run did not close the database; it is read at the next start.\n")
		default:
			fmt.Fprintf(&b, "schema: %s\n", st.Schema)
		}
	}
	return b.String()
}

// knownSecrets reads the secret files of DATA and returns their exact values (the text, its
// trimmed form, and its hex and base64 forms). A file that is missing is fine; any other
// failure is an error, and the bundle then leaves the journal out.
func knownSecrets(data string) ([]string, error) {
	r, err := os.OpenRoot(data)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var files []string
	// agent.token: the shared agent token was removed (plan 0031 D13) but an older release's file
	// may still be in DATA, and it is still a secret, so it stays on this list.
	files = append(files, "agent.token", "setup-token")
	if d, err := openDirIn(r, "keys"); err == nil {
		names, rerr := d.Readdirnames(-1)
		d.Close()
		if rerr != nil {
			return nil, rerr
		}
		for _, n := range names {
			files = append(files, filepath.Join("keys", n))
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []string
	for _, f := range files {
		b, err := readSecretFile(r, f)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("a secret file could not be read (%v)", err)
		}
		out = append(out, string(b), strings.TrimSpace(string(b)),
			hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b), base64.RawURLEncoding.EncodeToString(b))
	}
	return out, nil
}

func readSecretFile(r *os.Root, name string) ([]byte, error) {
	f, err := r.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, os.ErrNotExist // a subdirectory of keys/ holds no value of its own
	}
	if !st.Mode().IsRegular() || st.Size() > 64<<10 {
		return nil, errors.New("not a plain small file")
	}
	return io.ReadAll(io.LimitReader(f, 64<<10))
}

// writeBundleFile builds the bundle in memory, writes it to a new temporary file next to
// the target (O_EXCL, mode 0600, no link followed), then link(2)s it to the final name,
// which fails when that name exists (also when it is a link), and removes the temporary
// name. A failure leaves no file behind, and the name never holds a half-written bundle.
func writeBundleFile(path string, s bundle.Source) error {
	var buf bytes.Buffer
	if err := bundle.Build(&buf, s); err != nil {
		return err
	}
	dir, base := filepath.Split(path)
	tmp := dir + "." + base + ".tmp-" + randHex(6)
	f, err := bundle.Create(tmp)
	if err != nil {
		return err
	}
	_, werr := f.Write(buf.Bytes())
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Link(tmp, path)
	}
	os.Remove(tmp)
	return werr
}

func writeSupportBundle(path, data string, rep *checks.Report, _, stderr io.Writer) int {
	env, closeDocker := serviceEnv(data)
	defer closeDocker()
	ctx, stop := signalContext()
	defer stop()
	return writeSupportBundleCtx(ctx, env, path, data, rep, stderr)
}

// writeSupportBundleCtx reads the sources, then writes the bundle unless ctx ended. Its
// message goes to stderr: stdout may hold the --json report, and must stay valid JSON.
func writeSupportBundleCtx(ctx context.Context, env checks.Env, path, data string, rep *checks.Report, stderr io.Writer) int {
	host := bundleHost{
		Run: checks.ExecRunner{Timeout: 30 * time.Second},
		StatusJSON: func(ctx context.Context) string {
			var b bytes.Buffer
			_ = checks.Status(ctx, env).WriteJSON(&b)
			return b.String()
		},
		Docker: func(ctx context.Context) string {
			if env.Docker == nil {
				return "Docker was not asked.\n"
			}
			dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			f, err := env.Docker.Facts(dctx)
			if err != nil {
				return "Docker did not answer.\n"
			}
			return fmt.Sprintf("engine: %s\ndata root: %s\n", f.Version, f.DataRoot)
		},
		Database: readDatabaseReadOnly,
	}
	src := host.source(ctx, rep)
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "serverdock doctor: it was interrupted while the parts were read, so no bundle was written.")
		return 1
	}
	if err := writeBundleFile(path, src); err != nil {
		if errors.Is(err, os.ErrExist) {
			fmt.Fprintf(stderr, "serverdock doctor: %s already exists, so no bundle was written. Name a new file.\n", path)
		} else {
			fmt.Fprintf(stderr, "serverdock doctor: the bundle was not written: %v\n", err)
		}
		return 1
	}
	fmt.Fprintf(stderr, "\nSupport bundle written to %s (mode 0600). Secrets and secret files are left out and common secret shapes are removed, but read it before you share it.\n", path)
	return 0
}
