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
