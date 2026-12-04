// Package config loads and validates the kenshoo configuration file.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/Kenshoo-ops/kenshoo/internal/check"
)

// DefaultRestoreTimeout applies when limits.restore_timeout is not set.
const DefaultRestoreTimeout = 15 * time.Minute

// Config is the full configuration of one verification run.
type Config struct {
	Source Source  `yaml:"source"`
	Target Target  `yaml:"target"`
	Checks []Check `yaml:"checks"`
	Limits Limits  `yaml:"limits"`
	// Results, when set, says where each run's report is written. It is optional.
	Results *Results `yaml:"results"`
}

// Results is the optional place that keeps the report of every run. It is a different location
// from the backups, reached with different credentials.
type Results struct {
	Storage Storage `yaml:"storage"`
}

// Source says where the backup comes from and in which format.
type Source struct {
	Type    string  `yaml:"type"`
	Storage Storage `yaml:"storage"`
	// MaxAge turns on the backup-age check: the newest backup must be at most this old.
	// Zero (the default) leaves the check off.
	MaxAge time.Duration `yaml:"max_age"`
	// MinSizeRatio turns on the backup-size check: the newest backup must be at least this
	// fraction of the one before it, for example 0.8. Zero (the default) leaves the check off.
	MinSizeRatio float64 `yaml:"min_size_ratio"`
}

// Storage describes S3-compatible object storage.
type Storage struct {
	Type     string `yaml:"type"`
	Endpoint string `yaml:"endpoint"`
	Region   string `yaml:"region"`
	Bucket   string `yaml:"bucket"`
	Prefix   string `yaml:"prefix"`
	Suffix   string `yaml:"suffix"`
}

// Target is the throwaway database the backup is restored into.
type Target struct {
	Engine  string `yaml:"engine"`
	Version string `yaml:"version"`
}

// Check is one assertion run against the restored database.
type Check struct {
	Name   string `yaml:"name"`
	SQL    string `yaml:"sql"`
	Expect string `yaml:"expect"`
	// Builtin names a check kenshoo ships, used instead of sql and expect.
	Builtin string `yaml:"builtin"`
	// Ignore lists tables a built-in check leaves out: table or schema.table.
	Ignore []string `yaml:"ignore"`
}

// Limits bounds a run.
type Limits struct {
	RestoreTimeout time.Duration `yaml:"restore_timeout"`
}

// Load reads, parses and validates the configuration file at path.
// Unknown fields are rejected, so a typo in a key is an error and not silently ignored.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open config: %w", err)
	}
	defer f.Close()

	var cfg Config
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse config %s: %w%s", path, err, durationHint(err))
	}
	if err := noMoreDocuments(dec); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return &cfg, nil
}

// Validate checks the configuration and fills in defaults. It reports every problem at once.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, args ...any) {
		errs = append(errs, fmt.Errorf(format, args...))
	}

	if c.Source.Type != "pg_dump" {
		add("source.type must be %q (got %q)", "pg_dump", c.Source.Type)
	}
	if c.Source.Storage.Type != "s3" {
		add("source.storage.type must be %q (got %q)", "s3", c.Source.Storage.Type)
	}
	if c.Source.Storage.Bucket == "" {
		add("source.storage.bucket is required")
	}
	if c.Source.Storage.Region == "" {
		add("source.storage.region is required (for OCI, the region identifier such as af-casablanca-1)")
	}
	for _, r := range c.Source.Storage.Suffix {
		if r == '/' || r < 0x20 || r == 0x7f {
			add("source.storage.suffix must not contain '/' or control characters")
			break
		}
	}
	if c.Source.MaxAge < 0 {
		add("source.max_age must not be negative")
	}
	// Zero means "off". Written as a negated range so that NaN, which compares false with
	// everything, is rejected too.
	if r := c.Source.MinSizeRatio; r != 0 && !(r > 0 && r <= 1) {
		add("source.min_size_ratio must be above 0 and at most 1, for example 0.8 (got %v)", r)
	}
	if c.Results != nil {
		c.validateResults(add)
	}
	if c.Target.Engine != "postgres" {
		add("target.engine must be %q (got %q)", "postgres", c.Target.Engine)
	}
	if v, _ := strconv.Atoi(c.Target.Version); v <= 0 || strconv.Itoa(v) != c.Target.Version {
		add("target.version must be a PostgreSQL major version such as \"16\" (got %q)", c.Target.Version)
	}
	if len(c.Checks) == 0 {
		add("at least one check is required")
	}

	seen := make(map[string]bool)
	for i := range c.Checks {
		ch := &c.Checks[i]
		if ch.Name == "" && ch.Builtin != "" {
			ch.Name = ch.Builtin // a built-in check is named after itself unless told otherwise
		}
		switch {
		case ch.Name == "":
			add("checks[%d].name is required", i)
		case ch.Name == check.NameBackupAge || ch.Name == check.NameBackupSize:
			add("checks[%d]: the name %q is reserved for a built-in check", i, ch.Name)
		case seen[ch.Name]:
			add("checks[%d]: duplicate check name %q", i, ch.Name)
		default:
			seen[ch.Name] = true
		}
		if ch.Builtin != "" {
			if ch.SQL != "" || ch.Expect != "" {
				add("checks[%d] %q: a builtin check takes no sql or expect, its expectation is fixed", i, ch.Name)
			}
			if err := check.ValidateBuiltin(ch.Builtin, ch.Ignore); err != nil {
				add("checks[%d] %q: %v", i, ch.Name, err)
			}
			continue
		}
		if len(ch.Ignore) > 0 {
			add("checks[%d] %q: ignore only applies to a builtin check", i, ch.Name)
		}
		if ch.SQL == "" {
			add("checks[%d].sql is required (or set builtin)", i)
		}
		if ch.Expect == "" {
			add("checks[%d] %q: expect is required", i, ch.Name)
		} else if _, err := check.ParseExpect(ch.Expect); err != nil {
			add("checks[%d] %q: invalid expect: %v", i, ch.Name, err)
		}
	}

	if c.Limits.RestoreTimeout < 0 {
		add("limits.restore_timeout must not be negative")
	}
	if c.Limits.RestoreTimeout == 0 {
		c.Limits.RestoreTimeout = DefaultRestoreTimeout
	}

	return errors.Join(errs...)
}

// durationHint explains the one duration mistake people make: Go durations have no day unit.
// The decoder's own message names the type but not the fix.
func durationHint(err error) string {
	if err != nil && strings.Contains(err.Error(), "time.Duration") {
		return " (a duration is a number with a unit, such as 90m or 24h; there is no day unit, so write 24h, not 1d)"
	}
	return ""
}

// validateResults checks the results block. Beyond the fields a store needs, it refuses a results
// location that is the backup location or sits inside it (or the other way round): reports must
// never be written next to the backups, and the two get different credentials for that reason.
func (c *Config) validateResults(add func(format string, args ...any)) {
	r, src := c.Results.Storage, c.Source.Storage
	if r.Type != "s3" {
		add("results.storage.type must be %q (got %q)", "s3", r.Type)
	}
	if r.Bucket == "" {
		add("results.storage.bucket is required")
	}
	if r.Region == "" {
		add("results.storage.region is required")
	}
	if r.Suffix != "" {
		add("results.storage.suffix is not used: reports are always named .json")
	}
	if r.Bucket != "" && r.Bucket == src.Bucket &&
		strings.TrimRight(r.Endpoint, "/") == strings.TrimRight(src.Endpoint, "/") &&
		(strings.HasPrefix(r.Prefix, src.Prefix) || strings.HasPrefix(src.Prefix, r.Prefix)) {
		add("results.storage must not be the backup location or inside it: bucket %q with prefix %q overlaps source.storage prefix %q; use another bucket, or a prefix that neither contains nor is contained by the backup prefix", r.Bucket, r.Prefix, src.Prefix)
	}
}
