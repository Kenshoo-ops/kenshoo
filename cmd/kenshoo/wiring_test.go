package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
	"github.com/Kenshoo-ops/kenshoo/internal/verify"
)

// fakeRestorer fetches a real temporary file, so tests can see it being removed.
type fakeRestorer struct {
	dir               string
	fetchErr          error
	restoreErr        error
	restoreFn         func(ctx context.Context) error
	fetches, restores int
	target            restorer.Target
	obj               storage.Object // what the run handed to Fetch
	artPath           string
	onFetch           func() // runs when Fetch is called, before it answers
}

func (f *fakeRestorer) Name() string { return "pg_dump" }

func (f *fakeRestorer) Fetch(_ context.Context, _ storage.Store, obj storage.Object) (restorer.Artifact, error) {
	f.fetches++
	f.obj = obj
	if f.onFetch != nil {
		f.onFetch()
	}
	if f.fetchErr != nil {
		return restorer.Artifact{}, f.fetchErr
	}
	f.artPath = filepath.Join(f.dir, "backup.dump")
	if err := os.WriteFile(f.artPath, []byte("x"), 0o600); err != nil {
		return restorer.Artifact{}, err
	}
	return restorer.Artifact{Name: path.Base(obj.Key), Path: f.artPath, Size: obj.Size, LastModified: obj.LastModified}, nil
}

func (f *fakeRestorer) Restore(ctx context.Context, _ restorer.Artifact, t restorer.Target) error {
	f.restores++
	f.target = t
	if f.restoreFn != nil {
		return f.restoreFn(ctx)
	}
	return f.restoreErr
}

// recDB records what the run did to it. dropCtxErr is the state of the context Drop received.
type recDB struct {
	major      int
	scalar     string
	queryErr   error
	dropErr    error
	drops      int
	dropCtxErr error
	onQuery    func()   // runs for every query, before it answers
	queries    []string // the SQL of every query, in order
}

func (r *recDB) Name() string     { return "kenshoo_rec" }
func (r *recDB) DSN() string      { return "postgres://u:hunter2@db.example/kenshoo_rec" }
func (r *recDB) ServerMajor() int { return r.major }
func (r *recDB) Drop(ctx context.Context) error {
	r.drops++
	r.dropCtxErr = ctx.Err()
	return r.dropErr
}
func (r *recDB) QueryScalar(_ context.Context, sql string) (string, error) {
	r.queries = append(r.queries, sql)
	if r.onQuery != nil {
		r.onQuery()
	}
	return r.scalar, r.queryErr
}

// ExtensionStatus makes recDB a restorer.ExtensionProber: every extension is installed.
func (r *recDB) ExtensionStatus(context.Context, string) (installed, available, needsSuperuser bool, err error) {
	return true, true, false, nil
}

type harness struct {
	fr           *fakeRestorer
	rs           restorer.Restorer    // used instead of fr when set
	res          *storage.MemStore    // the results bucket, empty by default
	resStore     storage.ResultsStore // what the run is given as results store; res unless a test wraps it
	resErr       error                // makes building the results store fail
	resCreds     [][2]string          // the credentials every results store was built with
	env          map[string]string    // extra environment variables
	ids          int
	mem          *storage.MemStore // the bucket, holding one backup by default
	store        storage.Store     // what the run is given as its store; mem unless a test wraps it
	db           *recDB
	provisionErr error
	onProvision  func() // runs when the database is provisioned, before it answers
	provisions   int
	cfg          string
	noAdminDSN   bool
	debugRestore bool
	args         []string       // flags added after --config, for example --format json
	rep          *report.Report // the report of the last run; nil when the run had none
	now          func() time.Time
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{
		fr:  &fakeRestorer{dir: t.TempDir()},
		db:  &recDB{major: 16, scalar: "123456789"},
		cfg: wiringConfig,
		now: func() time.Time { return reportT0 },
		mem: storage.NewMemStore(),
	}
	h.store = h.mem
	h.res = storage.NewMemStore()
	h.resStore = h.res
	h.backup(4096, reportUploaded)
	return h
}

// backupKey is where the harness keeps its backup: under the prefix of wiringConfig.
const backupKey = "my-app/backup.dump"

// backup puts a backup of the given size and upload time in the bucket, replacing the last one.
func (h *harness) backup(size int, modified time.Time) {
	h.mem.Put(backupKey, make([]byte, size), modified)
}

// deps is the harness as the seams a run takes from the outside world.
func (h *harness) deps() deps {
	return deps{
		newStore: func(context.Context, config.Storage) (storage.Store, error) { return h.store, nil },
		now:      h.now,
		newRestorer: func(string) (restorer.Restorer, error) {
			if h.rs != nil {
				return h.rs, nil
			}
			return h.fr, nil
		},
		provision: func(context.Context, string) (database, error) {
			h.provisions++
			if h.onProvision != nil {
				h.onProvision()
			}
			if h.provisionErr != nil {
				return nil, h.provisionErr
			}
			return h.db, nil
		},
		getenv: func(k string) string {
			if k == debugRestoreEnv && h.debugRestore {
				return "1"
			}
			if k == adminDSNEnv && !h.noAdminDSN {
				return fakeAdminDSN
			}
			return h.env[k]
		},
		newResults: func(_ context.Context, _ config.Storage, id, secret string) (storage.ResultsStore, error) {
			h.resCreds = append(h.resCreds, [2]string{id, secret})
			if h.resErr != nil {
				return nil, h.resErr
			}
			return h.resStore, nil
		},
		newID: func() string {
			h.ids++
			return fmt.Sprintf("id%04d", h.ids)
		},
	}
}

// run executes one full run with fakes. Every output of every test is checked for the DSN password.
func (h *harness) run(ctx context.Context, t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte(h.cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	d := h.deps()
	var out, errOut bytes.Buffer
	code, h.rep = runReport(ctx, append([]string{"--config", path}, h.args...), &out, &errOut, d)
	h.checkReportInvariants(t, code)
	if all := out.String() + errOut.String(); strings.Contains(all, "hunter2") {
		t.Errorf("output leaks a DSN password:\n%s", all)
	}
	return code, out.String(), errOut.String()
}

func gone(t *testing.T, path string) {
	t.Helper()
	if path == "" {
		t.Fatal("no artifact was fetched")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s was not removed", path)
	}
}

func contains(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(got, w) {
			t.Errorf("%s = %q, want it to contain %q", what, got, w)
		}
	}
}

func TestRunVerified(t *testing.T) {
	h := newHarness(t)
	code, out, errOut := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, errOut)
	}
	contains(t, "stdout", out, "fetched backup backup.dump", "provisioned kenshoo_rec on PostgreSQL 16",
		"restored backup into kenshoo_rec", "users-not-empty: expected > 0", "verdict: verified")
	if strings.Contains(out, "123456789") {
		t.Errorf("stdout echoes a query result: %q", out)
	}
	if h.fr.target.DSN != h.db.DSN() {
		t.Errorf("restored into %q, want the provisioned database", h.fr.target.DSN)
	}
	if h.db.drops != 1 {
		t.Errorf("drops = %d, want 1", h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunCheckFailedIsABadBackup(t *testing.T) {
	h := newHarness(t)
	h.db.scalar = "0"
	code, out, _ := h.run(context.Background(), t)
	if code != 6 {
		t.Fatalf("exit code = %d, want 6", code)
	}
	contains(t, "stdout", out, "verdict: check_failed")
	if h.db.drops != 1 {
		t.Errorf("drops = %d, want 1", h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunCheckErrorIsABrokenVerifierNotABadBackup(t *testing.T) {
	h := newHarness(t)
	h.db.queryErr = errors.New("boom")
	code, out, _ := h.run(context.Background(), t)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1: a check that could not run says nothing about the backup", code)
	}
	contains(t, "stdout", out, "query failed: boom", "verdict: error")
}

func TestRunRestoreFailedIsABadBackup(t *testing.T) {
	h := newHarness(t)
	h.fr.restoreErr = fmt.Errorf("pg_restore: %w", restorer.ErrRestoreFailed)
	code, out, errOut := h.run(context.Background(), t)
	if code != 5 {
		t.Fatalf("exit code = %d, want 5", code)
	}
	contains(t, "stderr", errOut, "backup could not be restored")
	if strings.Contains(out, "verdict") || strings.Contains(out, "users-not-empty") {
		t.Errorf("checks ran after a failed restore: %q", out)
	}
	if h.db.drops != 1 {
		t.Errorf("drops = %d, want 1", h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunRestoreInfraErrorIsABrokenVerifier(t *testing.T) {
	h := newHarness(t)
	h.fr.restoreErr = errors.New("pg_restore not found")
	code, out, errOut := h.run(context.Background(), t)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	contains(t, "stderr", errOut, "error: restore: pg_restore not found")
	if strings.Contains(out, "verdict") {
		t.Errorf("checks ran after a failed restore: %q", out)
	}
}

func TestRunNotImplementedStillCleansUp(t *testing.T) {
	h := newHarness(t)
	h.fr.restoreErr = fmt.Errorf("pg_dump restore: %w", restorer.ErrNotImplemented)
	code, _, errOut := h.run(context.Background(), t)
	if code != 3 {
		t.Fatalf("exit code = %d, want 3", code)
	}
	contains(t, "stderr", errOut, "not implemented yet")
	if h.db.drops != 1 {
		t.Errorf("drops = %d, want 1", h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunVersionMismatchNeverRestores(t *testing.T) {
	h := newHarness(t)
	h.db.major = 14
	code, _, errOut := h.run(context.Background(), t)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	contains(t, "stderr", errOut, "PostgreSQL 14", "target.version is 16", adminDSNEnv)
	if h.fr.restores != 0 {
		t.Errorf("restores = %d, want 0: a wrong server version must stop the run first", h.fr.restores)
	}
	if h.db.drops != 1 {
		t.Errorf("drops = %d, want 1", h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunFetchFailuresNeverProvision(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		want    int
		message string
	}{
		{"no backup", fmt.Errorf("list: %w", storage.ErrNoBackup), 4, "no backup found"},
		{"storage broken", errors.New("connection reset"), 1, "fetch backup: connection reset"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.fr.fetchErr = tt.err
			code, _, errOut := h.run(context.Background(), t)
			if code != tt.want {
				t.Errorf("exit code = %d, want %d", code, tt.want)
			}
			contains(t, "stderr", errOut, tt.message)
			if h.provisions != 0 {
				t.Errorf("provisions = %d, want 0: no database for a run that has no backup", h.provisions)
			}
		})
	}
}

func TestRunProvisionFailure(t *testing.T) {
	h := newHarness(t)
	h.provisionErr = errors.New("connect: refused")
	code, _, errOut := h.run(context.Background(), t)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	contains(t, "stderr", errOut, "provision database: connect: refused")
	if h.fr.restores != 0 || h.db.drops != 0 {
		t.Errorf("restores = %d, drops = %d, want 0 and 0", h.fr.restores, h.db.drops)
	}
	gone(t, h.fr.artPath)
}

func TestRunMissingAdminDSNFailsBeforeAnyWork(t *testing.T) {
	h := newHarness(t)
	h.noAdminDSN = true
	code, _, errOut := h.run(context.Background(), t)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
	contains(t, "stderr", errOut, adminDSNEnv)
	if h.fr.fetches != 0 || h.provisions != 0 {
		t.Errorf("fetches = %d, provisions = %d, want 0 and 0", h.fr.fetches, h.provisions)
	}
}

func TestRunTimeoutStillDropsWithALiveContext(t *testing.T) {
	h := newHarness(t)
	h.cfg = strings.Replace(wiringConfig, "target:", "limits:\n  restore_timeout: 50ms\ntarget:", 1)
	h.fr.restoreFn = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

	parent, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	code, _, errOut := h.run(parent, t)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr: %s)", code, errOut)
	}
	contains(t, "stderr", errOut, "timed out after 50ms")
	if h.db.drops != 1 {
		t.Fatalf("drops = %d, want 1: a timeout must not leave the database behind", h.db.drops)
	}
	if h.db.dropCtxErr != nil {
		t.Errorf("Drop received an ended context (%v): it would fail on the real server", h.db.dropCtxErr)
	}
	gone(t, h.fr.artPath)
}

func TestRunCancelStillDropsWithALiveContext(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// A SIGTERM from Kubernetes arrives as a cancelled context in the middle of the restore.
	h.fr.restoreFn = func(c context.Context) error { cancel(); <-c.Done(); return c.Err() }

	code, _, errOut := h.run(ctx, t)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stderr: %s)", code, errOut)
	}
	contains(t, "stderr", errOut, "error: restore:")
	if h.db.drops != 1 {
		t.Fatalf("drops = %d, want 1", h.db.drops)
	}
	if h.db.dropCtxErr != nil {
		t.Errorf("Drop received an ended context (%v)", h.db.dropCtxErr)
	}
	gone(t, h.fr.artPath)
}

func TestRunDropFailureWarnsButKeepsTheVerdict(t *testing.T) {
	h := newHarness(t)
	h.db.dropErr = errors.New("boom")
	code, out, errOut := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0: a leaked database must not change the verdict", code)
	}
	contains(t, "stdout", out, "verdict: verified")
	contains(t, "stderr", errOut, "could not drop database kenshoo_rec, remove it by hand")
}

func TestExitCode(t *testing.T) {
	tests := []struct {
		state verify.State
		want  int
	}{
		{verify.Verified, 0},
		{verify.Error, 1},
		{verify.NoBackup, 4},
		{verify.RestoreFailed, 5},
		{verify.CheckFailed, 6},
		{verify.State("something new"), 1}, // an unknown verdict must never look like success
	}
	for _, tt := range tests {
		if got := exitCode(tt.state); got != tt.want {
			t.Errorf("exitCode(%q) = %d, want %d", tt.state, got, tt.want)
		}
	}
}

func TestRunDebugRestoreEnvReachesTargetAndHidesTheHint(t *testing.T) {
	for _, on := range []bool{false, true} {
		h := newHarness(t)
		h.debugRestore = on
		h.fr.restoreErr = fmt.Errorf("pg_restore: %w", restorer.ErrRestoreFailed)
		code, _, errOut := h.run(context.Background(), t)
		if code != 5 {
			t.Fatalf("debug=%v: exit code = %d, want 5", on, code)
		}
		if h.fr.target.Debug != on {
			t.Errorf("debug=%v: Target.Debug = %v", on, h.fr.target.Debug)
		}
		if hint := strings.Contains(errOut, debugRestoreEnv); hint == on {
			t.Errorf("debug=%v: hint shown = %v, want the opposite", on, hint)
		}
	}
}

// The run lists the bucket with the configured prefix and suffix, and hands Fetch the newest
// object that matches both: an unrelated newer object must never be the one that is restored.
func TestRunListsWithThePrefixAndSuffixAndFetchesTheNewestMatch(t *testing.T) {
	h := newHarness(t)
	h.cfg = strings.Replace(wiringConfig, "prefix: my-app/", "prefix: my-app/\n    suffix: .dump", 1)
	newer := reportUploaded.Add(time.Hour)
	h.mem.Put("my-app/notes.txt", []byte("wrong suffix"), newer)
	h.mem.Put("other/backup.dump", []byte("wrong prefix"), newer)
	h.mem.Put("my-app/older.dump", []byte("older"), reportUploaded.Add(-time.Hour))

	code, _, errOut := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, errOut)
	}
	if h.fr.fetches != 1 || h.fr.obj.Key != backupKey {
		t.Errorf("Fetch got %+v (%d fetches), want %s once", h.fr.obj, h.fr.fetches, backupKey)
	}
}

// checkReportInvariants holds for every run of every test: the report agrees with the exit code,
// can be written, and carries no DSN.
func (h *harness) checkReportInvariants(t *testing.T, code int) {
	t.Helper()
	if h.rep == nil {
		return
	}
	if h.rep.ExitCode != code {
		t.Errorf("report exit_code = %d, process exit code = %d", h.rep.ExitCode, code)
	}
	b, err := h.rep.JSON()
	if err != nil {
		t.Errorf("the report cannot be written: %v", err)
	}
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "postgres://") {
		t.Errorf("the report leaks a DSN:\n%s", b)
	}
}
