package restorer

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testDSN = "postgres://verifier:s3cret@localhost:5432/kenshoo_verify_ab12?sslmode=disable"

// realExitError returns the *exec.ExitError of a command that really exited with code.
func realExitError(t *testing.T, code string) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit "+code).Run()
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("expected an ExitError, got %v", err)
	}
	return err
}

func writeTestArchive(t *testing.T, content string) Artifact {
	t.Helper()
	p := filepath.Join(t.TempDir(), "backup.dump")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return Artifact{Name: "backup.dump", Path: p}
}

type recorded struct {
	calls int
	name  string
	args  []string
	env   []string
}

func recordingRunner(r *recorded, stderr string, err error) commandRunner {
	return func(_ context.Context, name string, args, env []string) (string, error) {
		r.calls++
		r.name, r.args, r.env = name, args, env
		return stderr, err
	}
}

func hasItem(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func TestExecRunnerReturnsStderrAndExitStatus(t *testing.T) {
	stderr, err := execRunner(context.Background(), "sh", []string{"-c", "echo oops >&2; exit 4"}, os.Environ())
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 4 {
		t.Fatalf("error = %v, want exit status 4", err)
	}
	if stderr != "oops" {
		t.Errorf("stderr = %q, want %q", stderr, "oops")
	}
}

func TestExecRunnerBoundsStderr(t *testing.T) {
	stderr, _ := execRunner(context.Background(), "sh", []string{"-c", "yes x | head -c 10000 >&2; exit 1"}, os.Environ())
	if len(stderr) == 0 || len(stderr) > stderrTailBytes {
		t.Errorf("stderr length = %d, want between 1 and %d", len(stderr), stderrTailBytes)
	}
}

func TestExecRunnerStopsCommandWhenContextEnds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := execRunner(ctx, "sleep", []string{"30"}, os.Environ())
	if err == nil {
		t.Fatal("expected an error when the command is stopped")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("command ran for %s after a 100ms deadline", elapsed)
	}
}

// Every way the restore step can end, with the pg_restore run replaced by a fake. What matters
// is whose fault the error says it was: a bad backup wraps ErrRestoreFailed, anything else
// (a missing tool, a bad DSN, the deadline) must not, or a good backup would be reported as bad.
func TestRestoreOutcomes(t *testing.T) {
	exit1, exit3 := realExitError(t, "1"), realExitError(t, "3")
	notFound := &exec.Error{Name: "pg_restore", Err: exec.ErrNotFound}
	const leak = "DETAIL: Key (email)=(victim@example.com) already exists\nlevel=INFO msg=forged"
	blocking := func(ctx context.Context, _ string, _, _ []string) (string, error) {
		<-ctx.Done()
		return "", exit1 // a killed process reports an ExitError, like a failed restore does
	}

	for _, tt := range []struct {
		name    string
		archive string        // the file's content; "-" for an artifact with no file
		dsn     string        // testDSN when empty
		debug   bool          //
		stderr  string        // what the fake pg_restore prints
		runErr  error         // what running it returns
		run     commandRunner // replaces the recording fake when set
		timeout time.Duration // a deadline for the run, when set

		wantErr     bool
		badBackup   bool  // the error wraps ErrRestoreFailed
		is          error // the error also wraps this
		contains    []string
		notContains []string
		runs        int // how many times pg_restore ran
	}{
		{name: "success", archive: "PGDMP-rest-of-archive", runs: 1},
		{name: "plain SQL is not an archive", archive: "SELECT 1;\n", wantErr: true, badBackup: true},
		{name: "an empty file is not an archive", archive: "", wantErr: true, badBackup: true},
		{name: "a file too short to be an archive", archive: "PGD", wantErr: true, badBackup: true},
		{name: "an artifact with no file", archive: "-", wantErr: true},
		{name: "a bad DSN", archive: "PGDMP", dsn: "postgres://u:secret@localhost", wantErr: true},
		{
			// pg_restore's stderr can quote backup data and forge log lines: it stays out.
			name: "pg_restore fails", archive: "PGDMP", stderr: leak, runErr: exit3,
			wantErr: true, badBackup: true, runs: 1,
			contains:    []string{"status 3"},
			notContains: []string{"victim@example.com", "forged", "\n"},
		},
		{
			name: "pg_restore fails with debug on", archive: "PGDMP", debug: true,
			stderr: "line1\nlevel=INFO msg=forged", runErr: exit1,
			wantErr: true, badBackup: true, runs: 1,
			contains:    []string{`line1\nlevel=INFO`}, // quoted onto one line
			notContains: []string{"\n"},
		},
		{
			name: "pg_restore is not installed", archive: "PGDMP", runErr: notFound,
			wantErr: true, is: exec.ErrNotFound, runs: 1,
		},
		{
			name: "the deadline stops pg_restore", archive: "PGDMP", run: blocking, timeout: 20 * time.Millisecond,
			wantErr: true, is: context.DeadlineExceeded,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := Artifact{}
			if tt.archive != "-" {
				a = writeTestArchive(t, tt.archive)
			}
			dsn := tt.dsn
			if dsn == "" {
				dsn = testDSN
			}
			var rec recorded
			run := tt.run
			if run == nil {
				run = recordingRunner(&rec, tt.stderr, tt.runErr)
			}
			ctx := context.Background()
			if tt.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}

			err := (pgDump{}).restore(ctx, run, a, Target{DSN: dsn, Debug: tt.debug})

			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want an error: %v", err, tt.wantErr)
			}
			if err == nil {
				if rec.calls != tt.runs {
					t.Errorf("pg_restore ran %d times, want %d", rec.calls, tt.runs)
				}
				return
			}
			if errors.Is(err, ErrRestoreFailed) != tt.badBackup {
				t.Errorf("error = %v: wraps ErrRestoreFailed = %v, want %v", err, !tt.badBackup, tt.badBackup)
			}
			if errors.Is(err, ErrNotImplemented) {
				t.Errorf("error = %v, must not wrap ErrNotImplemented", err)
			}
			if tt.is != nil && !errors.Is(err, tt.is) {
				t.Errorf("error = %v, want it to wrap %v", err, tt.is)
			}
			for _, s := range tt.contains {
				if !strings.Contains(err.Error(), s) {
					t.Errorf("error = %q, want it to contain %q", err, s)
				}
			}
			for _, s := range append(tt.notContains, "secret", "s3cret") {
				if strings.Contains(err.Error(), s) {
					t.Errorf("error = %q, must not contain %q", err, s)
				}
			}
			if tt.run == nil && rec.calls != tt.runs {
				t.Errorf("pg_restore ran %d times, want %d", rec.calls, tt.runs)
			}
		})
	}
}
