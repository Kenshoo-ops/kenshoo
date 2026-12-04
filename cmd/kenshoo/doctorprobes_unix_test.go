//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Kenshoo-ops/kenshoo/internal/doctor"
)

// fakePgRestore puts an executable named pg_restore, with the given script body, alone on PATH.
func fakePgRestore(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "pg_restore"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+"/usr/bin:/bin")
}

func TestPgRestoreMajorRunsTheToolOnPath(t *testing.T) {
	fakePgRestore(t, `echo "pg_restore (PostgreSQL) 17.2"`)
	got, err := pgRestoreMajor(t.Context())
	if err != nil || got != 17 {
		t.Errorf("got %d, %v; want 17", got, err)
	}
}

func TestPgRestoreMajorWhenThereIsNone(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := pgRestoreMajor(t.Context()); !errors.Is(err, doctor.ErrNotFound) {
		t.Errorf("got %v, want ErrNotFound", err)
	}
}

func TestPgRestoreMajorRejectsOutputItCannotRead(t *testing.T) {
	fakePgRestore(t, `echo "hello"`)
	if _, err := pgRestoreMajor(t.Context()); err == nil {
		t.Error("expected an error for output that is not a version line")
	}
	fakePgRestore(t, `exit 3`)
	if _, err := pgRestoreMajor(t.Context()); err == nil || errors.Is(err, doctor.ErrNotFound) {
		t.Errorf("got %v, want a run error that is not ErrNotFound", err)
	}
}

func TestPgRestoreMajorDoesNotHandTheToolOurSecrets(t *testing.T) {
	// The script fails if it can see the admin DSN, which holds a password.
	t.Setenv(adminDSNEnv, "postgres://admin:hunter2@db/postgres")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s3cret")
	fakePgRestore(t, `[ -z "$KENSHOO_ADMIN_DSN" ] && [ -z "$AWS_SECRET_ACCESS_KEY" ] || exit 9
echo "pg_restore (PostgreSQL) 16.1"`)
	if got, err := pgRestoreMajor(t.Context()); err != nil || got != 16 {
		t.Errorf("got %d, %v: the tool must run with a small environment", got, err)
	}
}

// freeSpace must answer in bytes. `df -Pk` is an independent reading of the same number, in
// KiB. The disk moves while the test runs, so the comparison is loose: it catches a unit mistake
// (blocks instead of bytes is off by a factor of thousands) and nothing finer.
func TestFreeSpaceIsInBytes(t *testing.T) {
	if _, err := exec.LookPath("df"); err != nil {
		t.Skip("df is not available")
	}
	dir := t.TempDir()
	out, err := exec.Command("df", "-Pk", dir).Output()
	if err != nil {
		t.Skipf("df failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		t.Skipf("cannot read df output %q", out)
	}
	kib, err := strconv.ParseUint(fields[3], 10, 64)
	if err != nil {
		t.Skipf("cannot read df output %q", out)
	}
	want := kib * 1024
	got, err := freeSpace(dir)
	if err != nil {
		t.Skip("free space is not readable on this platform")
	}
	const slack = 1 << 20
	if got+slack < want/2 || got > want*2+slack {
		t.Errorf("freeSpace = %d bytes but df says about %d: the unit is wrong", got, want)
	}
}
