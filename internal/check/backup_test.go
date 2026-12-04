package check

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func i64(n int64) *int64 { return &n }

func TestBackupAge(t *testing.T) {
	const limit = 26 * time.Hour
	tests := []struct {
		name      string
		age       time.Duration
		want      Status
		wantValue string
	}{
		{"fresh", time.Hour, Pass, "3600"},
		{"exactly at the limit passes", limit, Pass, "93600"},
		{"one second over fails", limit + time.Second, Fail, "93601"},
		{"a fraction of a second over fails", limit + 500*time.Millisecond, Fail, "93600"},
		{"upload time ahead of the clock is age zero", -time.Hour, Pass, "0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := BackupAge(t0.Add(-tt.age), t0, limit)
			if r.Name != NameBackupAge {
				t.Errorf("Name = %q, want %q", r.Name, NameBackupAge)
			}
			if r.Status != tt.want {
				t.Errorf("Status = %q, want %q (detail: %s)", r.Status, tt.want, r.Detail)
			}
			if r.Value != tt.wantValue {
				t.Errorf("Value = %q, want %q", r.Value, tt.wantValue)
			}
			if r.Expect != "<= 26h0m0s" {
				t.Errorf("Expect = %q, want %q", r.Expect, "<= 26h0m0s")
			}
		})
	}
}

func TestBackupAgeDetailSaysAgeAndLimit(t *testing.T) {
	r := BackupAge(t0.Add(-30*time.Hour), t0, 26*time.Hour)
	for _, want := range []string{"30h0m0s", "26h0m0s"} {
		if !strings.Contains(r.Detail, want) {
			t.Errorf("Detail = %q, want it to say %q", r.Detail, want)
		}
	}
}

func TestBackupSize(t *testing.T) {
	tests := []struct {
		name     string
		size     int64
		previous *int64
		want     Status
	}{
		{"same size", 1000, i64(1000), Pass},
		{"grew", 2000, i64(1000), Pass},
		{"exactly at the ratio passes", 800, i64(1000), Pass},
		{"one byte under the ratio fails", 799, i64(1000), Fail},
		{"collapsed to nothing fails", 0, i64(1000), Fail},
		{"previous was empty, nothing to shrink from", 0, i64(0), Pass},
		{"no previous backup is a skip, not a pass", 1000, nil, Skip},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := BackupSize(tt.size, tt.previous, 0.8)
			if r.Name != NameBackupSize {
				t.Errorf("Name = %q, want %q", r.Name, NameBackupSize)
			}
			if r.Status != tt.want {
				t.Errorf("Status = %q, want %q (detail: %s)", r.Status, tt.want, r.Detail)
			}
		})
	}
}

func TestBackupSizeValueIsTheNewestSizeAndExpectNamesTheRatio(t *testing.T) {
	r := BackupSize(799, i64(1000), 0.8)
	if r.Value != "799" {
		t.Errorf("Value = %q, want 799", r.Value)
	}
	if r.Expect != ">= 0.8 x the previous backup" {
		t.Errorf("Expect = %q", r.Expect)
	}
	if !strings.Contains(r.Detail, "799") || !strings.Contains(r.Detail, "1000") {
		t.Errorf("Detail = %q, want both sizes", r.Detail)
	}
}

func TestBackupSizeSkipHasAValueAndSaysWhy(t *testing.T) {
	r := BackupSize(1234, nil, 0.8)
	if r.Value != "1234" {
		t.Errorf("Value = %q, want 1234 even for a skip", r.Value)
	}
	if !strings.Contains(r.Detail, "only one backup") {
		t.Errorf("Detail = %q, want it to say why", r.Detail)
	}
}

func TestBackupResultsAreValidJSONNumbers(t *testing.T) {
	for _, r := range []Result{
		BackupAge(t0.Add(-time.Hour), t0, time.Hour),
		BackupSize(5, i64(5), 1),
		BackupSize(5, nil, 1),
	} {
		if exactNumber(r.Value) != r.Value || r.Value == "" {
			t.Errorf("%s: Value %q is not a plain number", r.Name, r.Value)
		}
	}
}
