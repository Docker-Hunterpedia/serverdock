package security

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Docker-Hunterpedia/serverdock/internal/child"
	"github.com/Docker-Hunterpedia/serverdock/internal/eol"
	"github.com/Docker-Hunterpedia/serverdock/internal/fetch"
	"github.com/Docker-Hunterpedia/serverdock/internal/jobs"
	"github.com/Docker-Hunterpedia/serverdock/internal/vuln"
)

// URLs are the sources, compiled in and never a setting; tests replace them. The
// distribution's addresses take the release's code name.
type URLs struct{ Ubuntu, Debian, CISA, EOL string }

// Sources are the real ones. Only the address of this server and the release's name
// leave it.
func Sources() URLs {
	return URLs{
		Ubuntu: "https://security-metadata.canonical.com/oval/com.ubuntu.%s.cve.oval.xml.bz2",
		Debian: "https://security-tracker.debian.org/tracker/debsecan/release/1/%s",
		CISA:   "https://www.cisa.gov/sites/default/files/feeds/known_exploited_vulnerabilities.json",
		EOL:    eol.URL,
	}
}

const (
	sourceList = "list"
	sourceCISA = "cisa"
	sourceEOL  = "eol"

	downloadTime = 3 * time.Minute
	maxUbuntu    = 32 << 20
	maxOther     = 8 << 20
	readTime     = 5 * time.Minute
	eolEvery     = 7*24*time.Hour - 2*time.Hour
)

type source struct {
	name, release, lastModified, contentDate, err string
	lastTry, lastGood                             time.Time
	entries                                       int
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func unstamp(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}

func (d *Deps) source(ctx context.Context, name string) (source, error) {
	s := source{name: name}
	var try, good sql.NullString
	err := d.DB.R.QueryRowContext(ctx, `SELECT release, last_try, last_good, last_modified, content_date, entries, error FROM security_sources WHERE source = ?`, name).
		Scan(&s.release, &try, &good, &s.lastModified, &s.contentDate, &s.entries, &s.err)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil
	}
	s.lastTry, s.lastGood = unstamp(try.String), unstamp(good.String)
	return s, err
}

func (d *Deps) save(ctx context.Context, s source) error {
	return d.DB.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO security_sources(source, release, last_try, last_good, last_modified, content_date, entries, error)
			VALUES (?, ?, nullif(?, ''), nullif(?, ''), ?, ?, ?, ?) ON CONFLICT(source) DO UPDATE SET release = excluded.release, last_try = excluded.last_try,
			last_good = excluded.last_good, last_modified = excluded.last_modified, content_date = excluded.content_date, entries = excluded.entries,
			error = excluded.error`,
			s.name, s.release, stamp(s.lastTry), stamp(s.lastGood), s.lastModified, s.contentDate, s.entries, s.err)
		return err
	})
}

// result is result.json.
type result struct {
	Release  string      `json:"release"`
	ListDate string      `json:"list_date"` // the content's date
	CISADate string      `json:"cisa_date,omitempty"`
	ReadAt   time.Time   `json:"read_at"`
	Packages string      `json:"packages_sha256"` // of dpkg's status file when it was read
	Answer   vuln.Answer `json:"answer"`
}

func (d *Deps) result() (*result, bool) {
	b, err := os.ReadFile(d.path(fileResult))
	if err != nil || len(b) > vuln.MaxAnswer+4096 {
		return nil, false
	}
	var r result
	if json.Unmarshal(b, &r) != nil {
		return nil, false
	}
	return &r, true
}

// writeJSON writes by temporary file and rename.
func (d *Deps) writeJSON(name string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(d.dir(), fetch.TempPattern)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), d.path(name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func (d *Deps) packagesHash() string {
	f, err := os.Open(d.Paths.Status)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Run is the security_check job. Each source records its own failure and does not stop
// the others.
func (d *Deps) Run(ctx context.Context, j jobs.Job) error {
	var p jobs.SecurityPayload
	if err := json.Unmarshal(j.Payload, &p); err != nil {
		return errors.New("security: the job's payload is not readable")
	}
	if !d.On(ctx) {
		return nil // switched off since it was queued
	}
	if err := os.MkdirAll(d.dir(), 0o700); err != nil {
		return err
	}
	fetch.RemoveTemps(d.dir())
	sys := d.system()
	// The job has jobs.SecurityTimeoutS. Three downloads and one reading at their limits fit
	// it, so a reading that ran out of time is not tried a second time. Two readings do not
	// fit: the second comes only after a first that ended in time (a new list that was
	// refused), and the job's own limit bounds it; the next daily run reads again.
	done := false // nothing is to be read again
	if p.Download {
		if err := d.setMeta(ctx, metaReadMemory, ""); err != nil {
			return err
		}
		if err := d.fetchCISA(ctx); err != nil {
			return err
		}
		if err := d.fetchEOL(ctx); err != nil {
			return err
		}
		if sys.supported {
			var err error
			if done, err = d.fetchList(ctx, sys); err != nil {
				return err
			}
		}
	}
	if !done && sys.supported {
		if err := d.reread(ctx, sys); err != nil {
			return err
		}
	}
	// Off was pressed while this ran: what was written is removed again.
	if !d.On(ctx) {
		_, err := d.set(ctx, false)
		return err
	}
	d.vulnAlerts(ctx)
	d.staleAlert(ctx)
	d.eolAlerts(ctx)
	return nil
}

// reader runs the child over the list and records why it could not.
func (d *Deps) reader(ctx context.Context, sys system, list string) (vuln.Answer, error) {
	err := d.MayRead()
	var a vuln.Answer
	if err == nil {
		rctx, cancel := context.WithTimeout(ctx, readTime)
		defer cancel()
		cisa := ""
		if _, serr := os.Stat(d.path(fileCISA)); serr == nil {
			cisa = d.path(fileCISA)
		}
		kernel := ""
		if d.Kernel != nil {
			kernel = d.Kernel()
		}
		a, err = d.read()(rctx, vuln.Task{Distro: sys.distro, Release: sys.release, Number: sys.number, List: list, Status: d.Paths.Status,
			AptDir: d.Paths.AptDir, Kernel: kernel, CISA: cisa})
	}
	why := ""
	if err != nil {
		why = err.Error()
	}
	if errors.Is(err, errMemory) {
		if merr := d.setMeta(ctx, metaReadMemory, "1"); merr != nil {
			return a, merr
		}
	}
	if merr := d.setMeta(ctx, metaReadError, why); merr != nil {
		return a, merr
	}
	return a, err
}

func (d *Deps) keep(ctx context.Context, sys system, a vuln.Answer, content, packages string) error {
	cisa, err := d.source(ctx, sourceCISA)
	if err != nil {
		return err
	}
	return d.writeJSON(fileResult, result{Release: sys.release, ListDate: content, CISADate: cisa.contentDate, ReadAt: d.now().UTC(),
		Packages: packages, Answer: a})
}

// reread reads the kept list again. After a child killed for memory there is no second try
// before the next daily run.
func (d *Deps) reread(ctx context.Context, sys system) error {
	s, err := d.source(ctx, sourceList)
	if err != nil {
		return err
	}
	if _, serr := os.Stat(d.path(fileList)); serr != nil || s.release != sys.release || d.meta(ctx, metaReadMemory) != "" {
		return nil
	}
	hash := d.packagesHash()
	a, err := d.reader(ctx, sys, d.path(fileList))
	if err != nil {
		return nil // recorded
	}
	if err := d.keep(ctx, sys, a, s.contentDate, hash); err != nil {
		d.log().Warn("security: the result was not stored", "err", err.Error())
		s.err = whyNotStored
		return d.save(ctx, s)
	}
	return nil
}

// shorter: a list with under half the entries of the last good one of the same release. It
// is refused for as long as it stays so, and the last one is kept: what a part of a list no
// longer says would close alerts. Switching the check off and on forgets the last one.
func shorter(s source, entries int) bool { return s.entries != 0 && entries*2 < s.entries }

const (
	whyShorter = "refused: the list is much shorter than the one before. If this stays so, turn the daily check off and on to accept the new list"
	whyOlder   = "refused: the list is older than the one before"
	whyFuture  = "refused: the list is dated in the future"
	// A failed write is this source's alone: the others are fetched all the same.
	whyNotStored = "the list could not be stored. Is the disk full?"
)

func (d *Deps) get(ctx context.Context, s source, url, file string, max int64) (tmp, modified string, err error) {
	c := d.Client(ctx, downloadTime)
	defer c.CloseIdleConnections()
	r := fetch.Request{URL: url}
	if _, serr := os.Stat(d.path(file)); serr == nil {
		r.IfModifiedSince = s.lastModified
	}
	return fetch.ToTemp(ctx, c, r, d.dir(), max)
}

// fetchList downloads the distribution's file. It is read before it replaces the old one;
// done is true when a new result was written, or the reading ran out of time.
func (d *Deps) fetchList(ctx context.Context, sys system) (done bool, err error) {
	s, err := d.source(ctx, sourceList)
	if err != nil {
		return false, err
	}
	if s.release != sys.release {
		s = source{name: sourceList, release: sys.release}
		_ = os.Remove(d.path(fileList))
		_ = os.Remove(d.path(fileResult))
	}
	url, max := sprintf(d.URLs.Ubuntu, sys.release), int64(maxUbuntu)
	if sys.distro == "debian" {
		url, max = sprintf(d.URLs.Debian, sys.release), maxOther
	}
	now := d.now()
	tmp, modified, ferr := d.get(ctx, s, url, fileList, max)
	defer func() {
		if tmp != "" {
			_ = os.Remove(tmp)
		}
	}()
	switch {
	case errors.Is(ferr, fetch.ErrNotModified):
		s.lastTry, s.lastGood, s.err = now, now, ""
		return false, d.save(ctx, s)
	case ferr != nil:
		s.lastTry, s.err = now, ferr.Error()
		return false, d.save(ctx, s)
	}
	hash := d.packagesHash() // before the reading: an update during it makes the result old
	a, rerr := d.reader(ctx, sys, tmp)
	if rerr != nil {
		s.lastTry, s.err = now, "the new list was not read: "+rerr.Error()
		return errors.Is(rerr, child.ErrTime), d.save(ctx, s)
	}
	// Debian's file has no date of its own.
	content := a.ListDate
	if sys.distro == "debian" {
		content = ""
		if t, perr := httpTime(modified); perr == nil {
			content = stamp(t)
		}
	}
	switch {
	case future(content, now):
		s.lastTry, s.err = now, whyFuture
		return false, d.save(ctx, s)
	case s.contentDate != "" && unstamp(content).Before(unstamp(s.contentDate)):
		s.lastTry, s.err = now, whyOlder
		return false, d.save(ctx, s)
	case shorter(s, a.Entries):
		s.lastTry, s.err = now, whyShorter
		return false, d.save(ctx, s)
	}
	if err := os.Rename(tmp, d.path(fileList)); err != nil {
		s.lastTry, s.err = now, whyNotStored
		return false, d.save(ctx, s)
	}
	tmp = ""
	if err := d.keep(ctx, sys, a, content, hash); err != nil {
		d.log().Warn("security: the result was not stored", "err", err.Error())
		s.lastTry, s.err = now, whyNotStored
		return false, d.save(ctx, s)
	}
	s.lastTry, s.lastGood, s.lastModified, s.contentDate, s.entries, s.err = now, now, modified, content, a.Entries, ""
	return true, d.save(ctx, s)
}

// future: a date more than a day ahead. Taken once, it would never grow old and every
// later list would be "older".
func future(content string, now time.Time) bool {
	return content != "" && unstamp(content).After(now.Add(24*time.Hour))
}

// small fetches one of the two JSON lists: reduce gives what is kept, its content date and
// its number of entries.
func (d *Deps) small(ctx context.Context, name, url, file string, reduce func(io.Reader) (any, string, int, error)) error {
	s, err := d.source(ctx, name)
	if err != nil {
		return err
	}
	now := d.now()
	fail := func(why string) error {
		s.lastTry, s.err = now, why
		return d.save(ctx, s)
	}
	tmp, modified, ferr := d.get(ctx, s, url, file, maxOther)
	switch {
	case errors.Is(ferr, fetch.ErrNotModified):
		s.lastTry, s.lastGood, s.err = now, now, ""
		return d.save(ctx, s)
	case ferr != nil:
		return fail(ferr.Error())
	}
	defer os.Remove(tmp)
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer f.Close()
	v, content, n, err := reduce(f)
	switch {
	case err != nil:
		return fail("refused: the list is not in the expected form")
	case future(content, now):
		return fail(whyFuture)
	case s.contentDate != "" && unstamp(content).Before(unstamp(s.contentDate)):
		return fail(whyOlder)
	case shorter(s, n):
		return fail(whyShorter)
	}
	if err := d.writeJSON(file, v); err != nil {
		d.log().Warn("security: a list was not stored", "err", err.Error())
		return fail(whyNotStored)
	}
	s.lastTry, s.lastGood, s.lastModified, s.contentDate, s.entries, s.err = now, now, modified, content, n, ""
	return d.save(ctx, s)
}

func (d *Deps) fetchCISA(ctx context.Context) error {
	return d.small(ctx, sourceCISA, d.URLs.CISA, fileCISA, func(r io.Reader) (any, string, int, error) {
		var in struct {
			DateReleased string `json:"dateReleased"`
			Vulns        []struct {
				ID   string `json:"cveID"`
				Name string `json:"vulnerabilityName"`
			} `json:"vulnerabilities"`
		}
		if err := json.NewDecoder(r).Decode(&in); err != nil {
			return nil, "", 0, err
		}
		at, err := time.Parse(time.RFC3339Nano, in.DateReleased)
		if err != nil || len(in.Vulns) == 0 {
			return nil, "", 0, errors.New("no date or no entries")
		}
		k := vuln.Known{Date: stamp(at), Known: make(map[string]string, len(in.Vulns))}
		named := false
		for _, v := range in.Vulns {
			if len(v.ID) <= 32 && strings.HasPrefix(v.ID, "CVE-") {
				k.Known[v.ID] = cut(v.Name, vuln.MaxSummary)
				named = named || v.Name != ""
			}
		}
		if len(k.Known) == 0 || !named {
			return nil, "", 0, errors.New("the entries are not in the form that is read")
		}
		return k, k.Date, len(k.Known), nil
	})
}

// fetchEOL fetches the dates once a week.
func (d *Deps) fetchEOL(ctx context.Context) error {
	s, err := d.source(ctx, sourceEOL)
	if err != nil {
		return err
	}
	if _, serr := os.Stat(d.path(fileDates)); serr == nil && !older(stamp(s.lastGood), d.now(), eolEvery) {
		return nil
	}
	return d.small(ctx, sourceEOL, d.URLs.EOL, fileDates, func(r io.Reader) (any, string, int, error) {
		dates, err := eol.Reduce(r)
		if err != nil {
			return nil, "", 0, err
		}
		n := 0
		for _, l := range dates.Products {
			for _, x := range l {
				if x.End != "" {
					n++
				}
			}
		}
		return dates, dates.Date + "T00:00:00Z", n, nil
	})
}
