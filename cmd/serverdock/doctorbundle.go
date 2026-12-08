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
	if b, err := readCapped(h.p(instUnit), 64<<10); err == nil {
		s.Unit = string(b)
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
	s.KnownSecrets, s.SecretsErr = knownSecrets(data)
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

// writeBundleFile builds the bundle in memory, then creates the file (new, mode 0600, no
// link followed) and writes it. A failure leaves no file behind.
func writeBundleFile(path string, s bundle.Source) error {
	var buf bytes.Buffer
	if err := bundle.Build(&buf, s); err != nil {
		return err
	}
	f, err := bundle.Create(path)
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
	if werr != nil {
		os.Remove(path)
		return werr
	}
	return nil
}

func writeSupportBundle(path, data string, rep *checks.Report, stdout, stderr io.Writer) int {
	env, closeDocker := serviceEnv(data)
	defer closeDocker()
	ctx, stop := signalContext()
	defer stop()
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
	if err := writeBundleFile(path, host.source(ctx, rep)); err != nil {
		if errors.Is(err, os.ErrExist) {
			fmt.Fprintf(stderr, "serverdock doctor: %s already exists, so no bundle was written. Name a new file.\n", path)
		} else {
			fmt.Fprintf(stderr, "serverdock doctor: the bundle was not written: %v\n", err)
		}
		return 1
	}
	fmt.Fprintf(stdout, "\nSupport bundle written to %s (mode 0600). Secrets and secret files are left out and common secret shapes are removed, but read it before you share it.\n", path)
	return 0
}
