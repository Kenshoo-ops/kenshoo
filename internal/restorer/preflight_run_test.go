package restorer

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type listCall struct {
	calls int
	name  string
	args  []string
	env   []string
}

// fakeList is a listRunner that records the call, writes stdout to the parser and returns err.
func fakeList(rec *listCall, stdout, stderr string, err error) listRunner {
	return func(_ context.Context, name string, args, env []string, w io.Writer) (string, error) {
		rec.calls++
		rec.name, rec.args, rec.env = name, args, env
		io.WriteString(w, stdout)
		return stderr, err
	}
}

func headerFor(major string) string {
	return ";     Dumped by pg_dump version: " + major + "\n2; 3079 16403 EXTENSION - vector \n"
}

func TestPreflightCleanArchivePasses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		list   string
		server int
	}{
		{"same major", headerFor("16.4"), 16},
		{"older dump", headerFor("14.9"), 16},
		{"server unknown", headerFor("99.0"), 0},
		{"no header", "2; 3079 16403 EXTENSION - vector \n", 16},
		{"unparseable header", headerFor("abc"), 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rec listCall
			a := writeTestArchive(t, "PGDMP")
			err := (pgDump{}).preflight(context.Background(), fakeList(&rec, tc.list, "", nil), a, Target{ServerMajor: tc.server})
			if err != nil {
				t.Errorf("preflight = %v, want nil", err)
			}
		})
	}
}

func TestPreflightDumpNewerThanServerIsAnEnvironmentProblem(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, headerFor("17.2"), "", nil), a, Target{ServerMajor: 16})
	var pe *PreflightError
	if !errors.As(err, &pe) {
		t.Fatalf("error = %v, want a *PreflightError", err)
	}
	if pe.Reason != ReasonDumpNewerThanServer {
		t.Errorf("Reason = %q, want %q", pe.Reason, ReasonDumpNewerThanServer)
	}
	if errors.Is(err, ErrRestoreFailed) {
		t.Error("a too-new dump must not count as a bad backup (that is exit 5)")
	}
	if !strings.Contains(err.Error(), "17") || !strings.Contains(err.Error(), "16") {
		t.Errorf("message should name both versions: %v", err)
	}
}

func TestPreflightUnsupportedArchiveVersionIsAnEnvironmentProblem(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	stderr := "pg_restore: error: unsupported version (1.99) in file header"
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, "", stderr, realExitError(t, "1")), a, Target{ServerMajor: 16})
	var pe *PreflightError
	if !errors.As(err, &pe) || pe.Reason != ReasonDumpNewerThanServer {
		t.Fatalf("error = %v, want reason %q", err, ReasonDumpNewerThanServer)
	}
	if errors.Is(err, ErrRestoreFailed) {
		t.Error("an unsupported archive version is not a bad backup")
	}
	if strings.Contains(err.Error(), "1.99") || strings.Contains(err.Error(), "file header") {
		t.Errorf("error copied pg_restore output: %v", err)
	}
}

func TestPreflightOtherListFailureIsABadBackup(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	const leak = "pg_restore: error: could not read from input file: Key (email)=(victim@example.com)\nlevel=INFO msg=forged"
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, "", leak, realExitError(t, "1")), a, Target{ServerMajor: 16})
	var pe *PreflightError
	if !errors.As(err, &pe) || pe.Reason != ReasonUnreadableArchive {
		t.Fatalf("error = %v, want reason %q", err, ReasonUnreadableArchive)
	}
	if !errors.Is(err, ErrRestoreFailed) {
		t.Error("an unreadable archive is a bad backup and must wrap ErrRestoreFailed")
	}
	for _, bad := range []string{"victim@example.com", "forged", "\n"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("error carries pg_restore output (%q): %v", bad, err)
		}
	}
}

func TestPreflightTableNamesNeverReachAnyError(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	list := headerFor("17.0") + "217; 1259 16740 TABLE public customer_secrets_zq9 postgres\n"
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, list, "", nil), a, Target{ServerMajor: 16})
	if err == nil || strings.Contains(err.Error(), "customer_secrets_zq9") {
		t.Errorf("error = %v: a table name from the archive must never appear", err)
	}
}

func TestPreflightCancelledIsNotABadBackup(t *testing.T) {
	var rec listCall
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a := writeTestArchive(t, "PGDMP")
	err := (pgDump{}).preflight(ctx, fakeList(&rec, "", "", realExitError(t, "1")), a, Target{ServerMajor: 16})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
	if errors.Is(err, ErrRestoreFailed) {
		t.Error("a cancelled run is not a bad backup")
	}
}

func TestPreflightMissingBinaryIsNotABadBackup(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, "", "", errors.New("executable file not found")), a, Target{ServerMajor: 16})
	if err == nil || errors.Is(err, ErrRestoreFailed) {
		t.Errorf("error = %v, want a plain error that is not ErrRestoreFailed", err)
	}
}

func TestPreflightRunsListWithAMinimalEnvironment(t *testing.T) {
	t.Setenv("KENSHOO_ADMIN_DSN", "postgres://admin:topsecret@db/postgres")
	t.Setenv("PGPASSWORD", "topsecret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "topsecret")
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	if err := (pgDump{}).preflight(context.Background(), fakeList(&rec, headerFor("16.1"), "", nil), a, Target{ServerMajor: 16}); err != nil {
		t.Fatal(err)
	}
	if rec.name != "pg_restore" || len(rec.args) != 2 || rec.args[0] != "--list" || rec.args[1] != a.Path {
		t.Errorf("ran %s %q, want pg_restore --list <file>", rec.name, rec.args)
	}
	if !hasItem(rec.env, "LC_ALL=C") {
		t.Errorf("env %q lacks LC_ALL=C: the unsupported-version check needs English messages", rec.env)
	}
	if strings.Contains(strings.Join(rec.env, "\n"), "topsecret") {
		t.Errorf("a secret leaked into the child environment: %q", rec.env)
	}
}

func TestPreflightRejectsNonArchivesWithoutRunningAnything(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "not a dump")
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, "", "", nil), a, Target{ServerMajor: 16})
	if !errors.Is(err, ErrRestoreFailed) {
		t.Errorf("error = %v, want ErrRestoreFailed", err)
	}
	if rec.calls != 0 {
		t.Error("pg_restore --list ran on a file that is not an archive")
	}
	if err := (pgDump{}).preflight(context.Background(), fakeList(&rec, "", "", nil), Artifact{}, Target{}); err == nil {
		t.Error("an artifact with no file must be rejected")
	}
}

// The public Restore must run the preflight before pg_restore does any restoring.
func TestRestoreStopsAtAnEnvironmentProblemBeforeRestoring(t *testing.T) {
	dir := fakePgRestore(t, "0", "")
	if err := os.WriteFile(filepath.Join(dir, "list.out"), []byte(headerFor("17.2")), 0o600); err != nil {
		t.Fatal(err)
	}
	err := (pgDump{}).Restore(context.Background(), Artifact{Name: "b.dump", Path: dumpFile(t)}, Target{DSN: restoreDSN, ServerMajor: 16})
	var pe *PreflightError
	if !errors.As(err, &pe) || pe.Reason != ReasonDumpNewerThanServer {
		t.Fatalf("Restore = %v, want reason %q", err, ReasonDumpNewerThanServer)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "args"))
	if strings.Contains(string(args), "--dbname") {
		t.Errorf("pg_restore ran the restore anyway: %q", args)
	}
}
