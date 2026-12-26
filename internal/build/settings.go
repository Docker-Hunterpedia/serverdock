package build

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// Settings are the build caps (plan 0007 D11). They live in meta keys; a missing key
// is its default.
type Settings struct {
	MemoryMB  int `json:"memory_mb" doc:"memory of the BuildKit container, no swap (256 to 16384, default 1024)"`
	CPUsMilli int `json:"cpus_milli" doc:"CPU of the BuildKit container in thousandths (250 to 16000, default 1000)"`
	CacheMB   int `json:"cache_mb" doc:"size cap of the build cache (512 to 102400, default 5120)"`
	// Concurrency is kept as a cap of 1: builds share the scheduler's one slot for long
	// jobs (with backups, restores and housekeeping), so one worker always stays free
	// for deploys and restarts. A stored 2 (an older version's setting) reads as 1.
	Concurrency int `json:"concurrency" doc:"builds that may run at once: always 1 (builds share one slot with backups and restores, so a deploy or restart is never held up behind them)"`
	TimeoutS    int `json:"timeout_s" doc:"the longest a build may take (300 to 7200, default 1800)"`
}

// Defaults are the settings of a new install.
func Defaults() Settings {
	return Settings{MemoryMB: 1024, CPUsMilli: 1000, CacheMB: 5120, Concurrency: 1, TimeoutS: 1800}
}

// PidsLimit bounds the processes of the BuildKit container.
const PidsLimit = 1024

// OOMScoreAdj is the BuildKit container's: when the server runs out of memory, the kernel
// takes the build before an app. Its processes, the RUN steps among them, inherit it.
const OOMScoreAdj = 1000

// Validate checks the ranges.
func (s Settings) Validate() error {
	switch {
	case s.MemoryMB < 256 || s.MemoryMB > 16384:
		return errors.New("memory_mb must be 256 to 16384")
	case s.CPUsMilli < 250 || s.CPUsMilli > 16000:
		return errors.New("cpus_milli must be 250 to 16000")
	case s.CacheMB < 512 || s.CacheMB > 102400:
		return errors.New("cache_mb must be 512 to 102400")
	case s.Concurrency != 1:
		return errors.New("concurrency must be 1: builds run one at a time, so a deploy or restart always has a free worker")
	case s.TimeoutS < 300 || s.TimeoutS > 7200:
		return errors.New("timeout_s must be 300 to 7200")
	}
	return nil
}

// configKey changes when a setting that is part of the container changes, so the
// next build recreates it (the label serverdock.builder.config).
func (s Settings) configKey() string {
	return fmt.Sprintf("m%d-c%d-g%d-p%d-o%d", s.MemoryMB, s.CPUsMilli, s.CacheMB, PidsLimit, OOMScoreAdj)
}

var metaKeys = []string{"build.memory_mb", "build.cpus_milli", "build.cache_mb", "build.concurrency", "build.timeout_s"}

func (s *Settings) fields() []*int {
	return []*int{&s.MemoryMB, &s.CPUsMilli, &s.CacheMB, &s.Concurrency, &s.TimeoutS}
}

// Querier is *sql.DB or *sql.Tx.
type Querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

// Execer is *sql.Tx.
type Execer interface {
	ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error)
}

// LoadSettings reads the settings; a missing or unreadable value is its default.
func LoadSettings(ctx context.Context, q Querier) (Settings, error) {
	s := Defaults()
	f := s.fields()
	for i, k := range metaKeys {
		var v string
		err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, k).Scan(&v)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return Defaults(), err
		}
		if n, err := strconv.Atoi(v); err == nil {
			*f[i] = n
		}
	}
	if s.Concurrency == 2 { // an older version's setting
		s.Concurrency = 1
	}
	if s.Validate() != nil {
		return Defaults(), nil
	}
	return s, nil
}

// SaveSettings writes every setting.
func SaveSettings(ctx context.Context, tx Execer, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	f := s.fields()
	for i, k := range metaKeys {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, k, strconv.Itoa(*f[i])); err != nil {
			return err
		}
	}
	return nil
}

// builderKey is the meta key of the default builder for a processor (plan 0045).
func builderKey(arch string) string { return "build.server." + arch }

// BuilderArchs are the processors a default builder can be chosen for.
var BuilderArchs = []string{"amd64", "arm64"}

// DefaultBuilder is the server chosen to build for arch, "" when none is.
func DefaultBuilder(ctx context.Context, q Querier, arch string) (string, error) {
	var name string
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, builderKey(arch)).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// SaveDefaultBuilder chooses the server that builds for arch; "" chooses none.
func SaveDefaultBuilder(ctx context.Context, tx Execer, arch, name string) error {
	if name == "" {
		_, err := tx.ExecContext(ctx, `DELETE FROM meta WHERE key = ?`, builderKey(arch))
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, builderKey(arch), name)
	return err
}
