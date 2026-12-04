package main

import (
	"errors"
	"testing"

	"github.com/Kenshoo-ops/kenshoo/internal/doctor"
)

func TestParsePgRestoreMajor(t *testing.T) {
	tests := []struct {
		out     string
		want    int
		wantErr bool
	}{
		{"pg_restore (PostgreSQL) 16.15 (Ubuntu 16.15-0ubuntu0.24.04.1)\n", 16, false},
		{"pg_restore (PostgreSQL) 17.0\n", 17, false},
		{"pg_restore (PostgreSQL) 9.6.24\n", 9, false},
		{"pg_restore (PostgreSQL) 18beta1\n", 18, false},
		{"  pg_restore (PostgreSQL) 15.4  \nsecond line\n", 15, false},
		{"", 0, true},
		{"pg_restore\n", 0, true},
		{"something else (PostgreSQL) 16.1\n", 0, true},
		{"\npg_restore (PostgreSQL) 16.1\n", 16, false}, // leading blank line is trimmed
	}
	for _, tc := range tests {
		got, err := parsePgRestoreMajor(tc.out)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("parsePgRestoreMajor(%q) = %d, %v; want %d, error=%v", tc.out, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestFreeSpaceIsReadableOrSaysItIsNot(t *testing.T) {
	n, err := freeSpace(t.TempDir())
	switch {
	case errors.Is(err, doctor.ErrUnsupported):
		// A platform without Statfs: the doctor turns this into a warning.
	case err != nil:
		t.Fatal(err)
	case n == 0:
		t.Error("a temp directory with 0 free bytes: the read is wrong")
	}
	if _, err := freeSpace("/no/such/directory/for/kenshoo"); err == nil {
		t.Error("an unreadable directory must be an error, not a free-space number")
	}
}
