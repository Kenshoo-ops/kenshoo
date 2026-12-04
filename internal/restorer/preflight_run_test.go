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

func TestPreflightTableNamesNeverReachAnyError(t *testing.T) {
	var rec listCall
	a := writeTestArchive(t, "PGDMP")
	list := headerFor("17.0") + "217; 1259 16740 TABLE public customer_secrets_zq9 postgres\n"
	err := (pgDump{}).preflight(context.Background(), fakeList(&rec, list, "", nil), a, Target{ServerMajor: 16})
	if err == nil || strings.Contains(err.Error(), "customer_secrets_zq9") {
		t.Errorf("error = %v: a table name from the archive must never appear", err)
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

// Every way pg_restore --list can fail. Only an archive pg_restore cannot read is a bad backup;
// a dump newer than the server, a cancelled run or a missing tool are not, and no line of
// pg_restore's output reaches the error.
func TestPreflightFailures(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	exit1 := realExitError(t, "1")
	const leak = "pg_restore: error: could not read from input file: Key (email)=(victim@example.com)\nlevel=INFO msg=forged"

	for _, tt := range []struct {
		name   string
		ctx    context.Context
		stdout string // what pg_restore --list prints
		stderr string
		runErr error

		reason      string // the PreflightError's reason; empty for a plain error
		badBackup   bool
		is          error
		contains    []string
		notContains []string
	}{
		{
			name: "the dump is newer than the server", stdout: headerFor("17.2"),
			reason: ReasonDumpNewerThanServer, contains: []string{"17", "16"}, // names both versions
		},
		{
			name: "pg_restore does not know the archive version", runErr: exit1,
			stderr: "pg_restore: error: unsupported version (1.99) in file header",
			reason: ReasonDumpNewerThanServer, notContains: []string{"1.99", "file header"},
		},
		{
			name: "pg_restore cannot read the archive", runErr: exit1, stderr: leak,
			reason: ReasonUnreadableArchive, badBackup: true,
			notContains: []string{"victim@example.com", "forged", "\n"},
		},
		{name: "the run was cancelled", ctx: cancelled, runErr: exit1, is: context.Canceled},
		{name: "pg_restore is not installed", runErr: errors.New("executable file not found")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = context.Background()
			}
			var rec listCall
			err := (pgDump{}).preflight(ctx, fakeList(&rec, tt.stdout, tt.stderr, tt.runErr), writeTestArchive(t, "PGDMP"), Target{ServerMajor: 16})
			if err == nil {
				t.Fatal("expected an error")
			}
			if tt.reason != "" {
				var pe *PreflightError
				if !errors.As(err, &pe) || pe.Reason != tt.reason {
					t.Errorf("error = %v, want a PreflightError with reason %q", err, tt.reason)
				}
			}
			if errors.Is(err, ErrRestoreFailed) != tt.badBackup {
				t.Errorf("error = %v: wraps ErrRestoreFailed = %v, want %v", err, !tt.badBackup, tt.badBackup)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("error = %v, want it to wrap %v", err, tt.is)
			}
			for _, s := range tt.contains {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error = %q, want it to contain %q", err, s)
				}
			}
			for _, s := range tt.notContains {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error = %q, must not contain %q", err, s)
				}
			}
		})
	}
}
