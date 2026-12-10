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
	MemoryMB    int `json:"memory_mb" doc:"memory of the BuildKit container, no swap (256 to 16384, default 1024)"`
	CPUsMilli   int `json:"cpus_milli" doc:"CPU of the BuildKit container in thousandths (250 to 16000, default 1000)"`
	CacheMB     int `json:"cache_mb" doc:"size cap of the build cache (512 to 102400, default 5120)"`
	Concurrency int `json:"concurrency" doc:"builds that may run at once (1 or 2, default 1)"`
	TimeoutS    int `json:"timeout_s" doc:"the longest a build may take (300 to 7200, default 1800)"`
}

// Defaults are the settings of a new install.
func Defaults() Settings {
	return Settings{MemoryMB: 1024, CPUsMilli: 1000, CacheMB: 5120, Concurrency: 1, TimeoutS: 1800}
}

// PidsLimit bounds the processes of the BuildKit container.
const PidsLimit = 1024

// Validate checks the ranges.
func (s Settings) Validate() error {
	switch {
	case s.MemoryMB < 256 || s.MemoryMB > 16384:
		return errors.New("memory_mb must be 256 to 16384")
	case s.CPUsMilli < 250 || s.CPUsMilli > 16000:
		return errors.New("cpus_milli must be 250 to 16000")
	case s.CacheMB < 512 || s.CacheMB > 102400:
		return errors.New("cache_mb must be 512 to 102400")
	case s.Concurrency < 1 || s.Concurrency > 2:
		return errors.New("concurrency must be 1 or 2")
	case s.TimeoutS < 300 || s.TimeoutS > 7200:
		return errors.New("timeout_s must be 300 to 7200")
	}
	return nil
}

// configKey changes when a setting that is part of the container changes, so the
// next build recreates it (the label serverdock.builder.config).
func (s Settings) configKey() string {
	return fmt.Sprintf("m%d-c%d-g%d-p%d", s.MemoryMB, s.CPUsMilli, s.CacheMB, PidsLimit)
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
