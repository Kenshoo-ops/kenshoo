package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// validYAML is a complete, valid configuration. Tests add exactly one problem
// to it, so a failure can only come from that problem.
const validYAML = `
source:
  type: pg_dump
  storage:
    type: s3
    bucket: backups
    region: af-casablanca-1
target:
  engine: postgres
  version: "16"
checks:
  - name: users-not-empty
    sql: "SELECT count(*) FROM users"
    expect: "> 0"
`

func writeYAML(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadRejectsUnknownFieldInValidConfig(t *testing.T) {
	if _, err := Load(writeYAML(t, validYAML)); err != nil {
		t.Fatalf("control config should load, got: %v", err)
	}

	typo := strings.Replace(validYAML, "    region: af-casablanca-1\n", "    region: af-casablanca-1\n    buket: typo\n", 1)
	_, err := Load(writeYAML(t, typo))
	if err == nil {
		t.Fatal("expected an error for an unknown field in an otherwise valid config")
	}
	if !strings.Contains(err.Error(), "buket") {
		t.Errorf("error = %v, want it to name the unknown field %q", err, "buket")
	}
}

func TestValidateReportsEveryProblem(t *testing.T) {
	cfg := validConfig()
	cfg.Source.Storage.Bucket = ""
	cfg.Source.Storage.Region = ""
	cfg.Checks = nil

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected validation errors")
	}
	for _, want := range []string{"bucket", "region", "at least one check"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want it to mention %q", err, want)
		}
	}
}

func TestValidateRejectsWrongStorageType(t *testing.T) {
	for _, typ := range []string{"gcs", ""} {
		cfg := validConfig()
		cfg.Source.Storage.Type = typ
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), "storage.type") {
			t.Errorf("storage type %q: error = %v, want it to mention storage.type", typ, err)
		}
	}
}

// withSource adds lines to the source section of validYAML.
func withSource(extra string) string {
	return strings.Replace(validYAML, "  type: pg_dump\n", "  type: pg_dump\n"+extra, 1)
}

func TestBackupCheckSettingsLoad(t *testing.T) {
	cfg, err := Load(writeYAML(t, withSource("  max_age: 26h\n  min_size_ratio: 0.8\n")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Source.MaxAge != 26*time.Hour {
		t.Errorf("MaxAge = %v, want 26h", cfg.Source.MaxAge)
	}
	if cfg.Source.MinSizeRatio != 0.8 {
		t.Errorf("MinSizeRatio = %v, want 0.8", cfg.Source.MinSizeRatio)
	}
}

func TestBackupCheckSettingsAreOffByDefault(t *testing.T) {
	cfg, err := Load(writeYAML(t, validYAML))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Source.MaxAge != 0 || cfg.Source.MinSizeRatio != 0 {
		t.Errorf("MaxAge = %v, MinSizeRatio = %v, want both 0 (off)", cfg.Source.MaxAge, cfg.Source.MinSizeRatio)
	}
}

func TestBackupCheckSettingsRejectBadValues(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"negative max_age", "  max_age: -1h\n", "source.max_age must not be negative"},
		{"max_age in days", "  max_age: 1d\n", "no day unit"},
		{"max_age without a unit", "  max_age: 26\n", "time.Duration"},
		{"ratio zero is off, not an error", "", ""},
		{"negative ratio", "  min_size_ratio: -0.5\n", "source.min_size_ratio"},
		{"ratio above one", "  min_size_ratio: 1.5\n", "source.min_size_ratio"},
		{"ratio is NaN", "  min_size_ratio: .nan\n", "source.min_size_ratio"},
		{"ratio is infinite", "  min_size_ratio: .inf\n", "source.min_size_ratio"},
		{"ratio of exactly one is allowed", "  min_size_ratio: 1\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeYAML(t, withSource(tt.yaml)))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestBuiltInCheckNamesAreReserved(t *testing.T) {
	for _, name := range []string{"backup-age", "backup-size"} {
		yaml := strings.Replace(validYAML, "name: users-not-empty", "name: "+name, 1)
		_, err := Load(writeYAML(t, yaml))
		if err == nil || !strings.Contains(err.Error(), "reserved") || !strings.Contains(err.Error(), name) {
			t.Errorf("name %q: error = %v, want it to say the name is reserved", name, err)
		}
	}
}

// withChecks replaces the checks section of validYAML.
func withChecks(checks string) string {
	return validYAML[:strings.Index(validYAML, "checks:")] + "checks:\n" + checks
}

func TestBuiltinCheckLoadsAndIsNamedAfterItself(t *testing.T) {
	cfg, err := Load(writeYAML(t, withChecks("  - builtin: no_empty_tables\n    ignore: [audit_log, app.sessions]\n")))
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Checks[0]
	if c.Name != "no_empty_tables" || c.Builtin != "no_empty_tables" {
		t.Errorf("check = %+v, want it named no_empty_tables", c)
	}
	if len(c.Ignore) != 2 || c.Ignore[0] != "audit_log" || c.Ignore[1] != "app.sessions" {
		t.Errorf("Ignore = %v", c.Ignore)
	}
}

func TestBuiltinCheckKeepsAnExplicitName(t *testing.T) {
	cfg, err := Load(writeYAML(t, withChecks("  - name: nothing-empty\n    builtin: no_empty_tables\n")))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Checks[0].Name != "nothing-empty" {
		t.Errorf("Name = %q, want the one given", cfg.Checks[0].Name)
	}
}

func TestBuiltinCheckMixesWithSQLChecks(t *testing.T) {
	_, err := Load(writeYAML(t, withChecks("  - name: users\n    sql: SELECT 1\n    expect: \"> 0\"\n  - builtin: no_empty_tables\n")))
	if err != nil {
		t.Fatal(err)
	}
}

func TestBuiltinCheckRejectsBadConfigurations(t *testing.T) {
	tests := []struct {
		name, checks, want string
	}{
		{"unknown builtin", "  - builtin: invalid_indexes\n", "unknown builtin"},
		{"with sql", "  - builtin: no_empty_tables\n    sql: SELECT 1\n", "takes no sql or expect"},
		{"with expect", "  - builtin: no_empty_tables\n    expect: \"= 0\"\n", "takes no sql or expect"},
		{"bad ignore entry", "  - builtin: no_empty_tables\n    ignore: [\"a'b\"]\n", "ignore entry"},
		{"ignore on an sql check", "  - name: users\n    sql: SELECT 1\n    expect: \"> 0\"\n    ignore: [t]\n", "ignore only applies to a builtin"},
		{"two unnamed copies clash", "  - builtin: no_empty_tables\n  - builtin: no_empty_tables\n", "duplicate check name"},
		{"no sql and no builtin", "  - name: users\n    expect: \"> 0\"\n", "sql is required"},
		{"a typo in the key", "  - builtin: no_empty_tables\n    ignroe: [t]\n", "ignroe"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeYAML(t, withChecks(tt.checks)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestTwoBuiltinsWithDifferentNamesAndIgnoreListsLoad(t *testing.T) {
	_, err := Load(writeYAML(t, withChecks("  - name: a\n    builtin: no_empty_tables\n    ignore: [x]\n  - name: b\n    builtin: no_empty_tables\n    ignore: [y]\n")))
	if err != nil {
		t.Fatal(err)
	}
}

// withResults adds a results block to validYAML.
func withResults(block string) string { return validYAML + "results:\n" + block }

const goodResults = "  storage:\n    type: s3\n    bucket: kenshoo-results\n    region: af-casablanca-1\n    prefix: runs/\n"

func TestResultsAreOptionalAndLoad(t *testing.T) {
	cfg, err := Load(writeYAML(t, validYAML))
	if err != nil || cfg.Results != nil {
		t.Fatalf("no results block: err = %v, Results = %+v, want nil", err, cfg.Results)
	}
	cfg, err = Load(writeYAML(t, withResults(goodResults)))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Results == nil || cfg.Results.Storage.Bucket != "kenshoo-results" || cfg.Results.Storage.Prefix != "runs/" {
		t.Errorf("Results = %+v", cfg.Results)
	}
}

func TestResultsRejectBadBlocks(t *testing.T) {
	tests := []struct{ name, block, want string }{
		{"no type", "  storage:\n    bucket: b\n    region: r\n", "results.storage.type"},
		{"no bucket", "  storage:\n    type: s3\n    region: r\n", "results.storage.bucket is required"},
		{"no region", "  storage:\n    type: s3\n    bucket: b\n", "results.storage.region is required"},
		{"a suffix", "  storage:\n    type: s3\n    bucket: b\n    region: r\n    suffix: .json\n", "suffix is not used"},
		{"a typo", goodResults + "  stoarge: {}\n", "stoarge"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeYAML(t, withResults(tt.block)))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

// Reports must never land next to the backups. validYAML's backups are in bucket "backups" with no prefix.
func TestResultsMayNotOverlapTheBackupLocation(t *testing.T) {
	src := func(prefix string) string {
		y := strings.Replace(validYAML, "    region: af-casablanca-1\n", "    region: af-casablanca-1\n    prefix: "+prefix+"\n", 1)
		return y
	}
	res := func(bucket, prefix, endpoint string) string {
		b := "  storage:\n    type: s3\n    bucket: " + bucket + "\n    region: af-casablanca-1\n    prefix: " + prefix + "\n"
		if endpoint != "" {
			b += "    endpoint: " + endpoint + "\n"
		}
		return b
	}
	tests := []struct {
		name    string
		yaml    string
		wantErr bool
	}{
		{"another bucket", src("db/") + "results:\n" + res("other", "db/", ""), false},
		{"same bucket, sibling prefixes", src("db/") + "results:\n" + res("backups", "runs/", ""), false},
		{"same bucket and prefix", src("db/") + "results:\n" + res("backups", "db/", ""), true},
		{"results inside the backup prefix", src("db/") + "results:\n" + res("backups", "db/runs/", ""), true},
		{"backups inside the results prefix", src("db/runs/") + "results:\n" + res("backups", "db/", ""), true},
		{"results at the bucket root, backups under a prefix", src("db/") + "results:\n" + res("backups", `""`, ""), true},
		{"same bucket name on another endpoint is another bucket", src("db/") + "results:\n" + res("backups", "db/", "https://other.example"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeYAML(t, tt.yaml))
			if tt.wantErr && (err == nil || !strings.Contains(err.Error(), "must not be the backup location")) {
				t.Errorf("error = %v, want an overlap error", err)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}
