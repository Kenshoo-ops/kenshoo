package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/Kenshoo-ops/kenshoo/internal/doctor"
	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
)

// productionDoctorProbes is the part of the doctor that touches the real machine. The store
// factory and the clock come from deps, like in a run.
func productionDoctorProbes() doctor.Probes {
	return doctor.Probes{
		Admin:          pgdb.Inspect,
		PgRestoreMajor: pgRestoreMajor,
		TempDir:        os.TempDir,
		FreeSpace:      freeSpace,
	}
}

// pgRestoreMajor runs `pg_restore --version` and returns the major version. The command gets the
// same small environment a restore gets (PATH, TMPDIR, LANG), so nothing secret reaches it.
func pgRestoreMajor(ctx context.Context) (int, error) {
	path, err := exec.LookPath("pg_restore")
	if err != nil {
		return 0, doctor.ErrNotFound
	}
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "LANG=" + os.Getenv("LANG")}
	out, err := cmd.Output()
	if err != nil {
		return 0, err
	}
	return parsePgRestoreMajor(string(out))
}

// versionLine matches the first line of `pg_restore --version`, for example
// "pg_restore (PostgreSQL) 16.15 (Ubuntu 16.15-0ubuntu0.24.04.1)" or "pg_restore (PostgreSQL) 17.0".
var versionLine = regexp.MustCompile(`^pg_restore \(PostgreSQL\) (\d+)`)

func parsePgRestoreMajor(out string) (int, error) {
	first, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	m := versionLine.FindStringSubmatch(strings.TrimSpace(first))
	if m == nil {
		return 0, errors.New("unexpected pg_restore --version output")
	}
	return strconv.Atoi(m[1])
}
