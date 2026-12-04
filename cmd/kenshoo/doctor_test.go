package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/config"
	"github.com/Kenshoo-ops/kenshoo/internal/doctor"
	"github.com/Kenshoo-ops/kenshoo/internal/pgdb"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

var doctorT0 = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

// countingStore is a real in-memory store that counts downloads.
type countingStore struct {
	*storage.MemStore
	downloads int
}

func (c *countingStore) Download(context.Context, string, io.Writer) error {
	c.downloads++
	return errors.New("doctor must never download")
}

// doctorRig is a healthy setup with every outside dependency replaced.
type doctorRig struct {
	t            *testing.T
	d            deps
	store        *countingStore
	cfgPath      string
	restorerUsed bool
	storeAsked   *config.Storage // what the store factory was called with, nil if never
	adminGot     string
	clockCalls   int
}

func newDoctorRig(t *testing.T) *doctorRig {
	t.Helper()
	m := storage.NewMemStore()
	m.Put("my-app/backup.dump", make([]byte, 100), doctorT0.Add(-2*time.Hour))
	r := &doctorRig{t: t, store: &countingStore{MemStore: m}, cfgPath: writeWiringConfig(t)}

	r.d = testDeps(func(_ context.Context, s config.Storage) (storage.Store, error) {
		r.storeAsked = &s
		return r.store, nil
	})
	r.d.newRestorer = func(string) (restorer.Restorer, error) {
		r.restorerUsed = true
		return nil, errors.New("doctor must not build a restorer")
	}
	r.d.now = func() time.Time {
		r.clockCalls++
		return doctorT0.Add(time.Duration(r.clockCalls-1) * time.Second)
	}
	r.d.doctor = doctor.Probes{
		Admin: func(_ context.Context, dsn string) (pgdb.AdminInfo, error) {
			r.adminGot = dsn
			return pgdb.AdminInfo{ServerMajor: 16, Superuser: true, CreateDB: true, CreateRole: true}, nil
		},
		PgRestoreMajor: func(context.Context) (int, error) { return 16, nil },
		TempDir:        func() string { return "/tmp" },
		FreeSpace:      func(string) (uint64, error) { return 1 << 30, nil },
	}
	return r
}

func (r *doctorRig) run(args ...string) (code int, stdout, stderr string) {
	r.t.Helper()
	var out, errb bytes.Buffer
	all := append([]string{"doctor"}, args...)
	code = runWith(context.Background(), all, &out, &errb, r.d)
	if r.restorerUsed {
		r.t.Error("doctor built a restorer: it must have no way to fetch or restore")
	}
	if r.store.downloads != 0 {
		r.t.Errorf("doctor downloaded %d time(s)", r.store.downloads)
	}
	for _, s := range []string{out.String(), errb.String()} {
		if strings.Contains(s, "hunter2") {
			r.t.Errorf("a DSN password reached the output:\n%s", s)
		}
	}
	return code, out.String(), errb.String()
}

func decodeDoctor(t *testing.T, s string) doctor.Document {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	var doc doctor.Document
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout is not one doctor document: %v\n%s", err, s)
	}
	if dec.More() {
		t.Fatalf("stdout holds more than the document:\n%s", s)
	}
	return doc
}

func TestDoctorExitCodesAreTheMainCommandsCodes(t *testing.T) {
	if doctor.ExitOK != exitVerified || doctor.ExitFail != exitError {
		t.Errorf("doctor exits %d/%d, the contract says %d/%d", doctor.ExitOK, doctor.ExitFail, exitVerified, exitError)
	}
}

func TestDoctorHealthyText(t *testing.T) {
	r := newDoctorRig(t)
	code, stdout, stderr := r.run("--config", r.cfgPath)

	if code != exitVerified {
		t.Fatalf("exit = %d, want 0\n%s%s", code, stdout, stderr)
	}
	contains(t, "stdout", stdout, "ok   config", "ok   admin_db", "ok   server_version", "ok   pg_restore", "ok   bucket", "ok   disk", "skip results", "result: ok")
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing", stderr)
	}
	if r.adminGot != fakeAdminDSN {
		t.Errorf("the admin probe got %q, want the value of %s", r.adminGot, adminDSNEnv)
	}
	if r.storeAsked == nil || r.storeAsked.Bucket != "backups" || r.storeAsked.Prefix != "my-app/" {
		t.Errorf("the store was built from %+v, want the configured source.storage", r.storeAsked)
	}
}

func TestDoctorJSONIsOnlyTheDocument(t *testing.T) {
	r := newDoctorRig(t)
	code, stdout, stderr := r.run("--config", r.cfgPath, "--format", "json")

	doc := decodeDoctor(t, stdout)
	if doc.Kind != "doctor" || doc.SchemaVersion != 1 || doc.KenshooVersion != version {
		t.Errorf("kind %q schema %d version %q", doc.Kind, doc.SchemaVersion, doc.KenshooVersion)
	}
	if !doc.OK || doc.ExitCode != code || code != 0 {
		t.Errorf("ok=%v document exit_code=%d process exit=%d, want true, 0, 0", doc.OK, doc.ExitCode, code)
	}
	if len(doc.Checks) != 7 {
		t.Errorf("got %d checks, want 7", len(doc.Checks))
	}
	if stderr != "" {
		t.Errorf("stderr = %q: nothing but the document is printed", stderr)
	}
	started, finished := time.Time(doc.StartedAt), time.Time(doc.FinishedAt)
	if !started.Equal(doctorT0) || !finished.After(started) {
		t.Errorf("started %v finished %v: the first reading of the clock starts the run, a later one ends it", started, finished)
	}
}

func TestDoctorFailureExitsOneAndSaysWhy(t *testing.T) {
	r := newDoctorRig(t)
	r.d.doctor.Admin = func(context.Context, string) (pgdb.AdminInfo, error) {
		return pgdb.AdminInfo{}, errors.New("password authentication failed for user admin: hunter2")
	}
	for _, format := range []string{"text", "json"} {
		code, stdout, _ := r.run("--config", r.cfgPath, "--format", format)
		if code != exitError {
			t.Errorf("%s: exit = %d, want 1", format, code)
		}
		if format == "text" {
			contains(t, "stdout", stdout, "fail admin_db", "fix:", "result: fail")
			continue
		}
		doc := decodeDoctor(t, stdout)
		if doc.OK || doc.ExitCode != 1 {
			t.Errorf("document ok=%v exit_code=%d, want false and 1", doc.OK, doc.ExitCode)
		}
	}
}

func TestDoctorWarningAloneStillExitsZero(t *testing.T) {
	r := newDoctorRig(t)
	r.store.MemStore = storage.NewMemStore() // reachable, but no backup yet
	code, stdout, _ := r.run("--config", r.cfgPath)
	if code != exitVerified {
		t.Errorf("exit = %d, want 0 for a warning", code)
	}
	contains(t, "stdout", stdout, "warn bucket", "skip disk", "result: ok (1 warn)")
}

func TestDoctorWithABadConfigFailsButKeepsChecking(t *testing.T) {
	r := newDoctorRig(t)
	code, stdout, _ := r.run("--config", filepath.Join(t.TempDir(), "missing.yaml"))
	if code != exitError {
		t.Errorf("exit = %d, want 1", code)
	}
	contains(t, "stdout", stdout, "fail config", "ok   admin_db", "skip server_version", "skip bucket", "skip disk")
	if r.storeAsked != nil {
		t.Error("the store must not be built from a configuration that did not load")
	}
}

func TestDoctorUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"unknown flag":       {"--nope"},
		"bad format":         {"--format", "xml"},
		"stray word":         {"extra"},
		"run-only flag":      {"--report", "x.json"},
		"flag lacks a value": {"--config"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newDoctorRig(t)
			code, stdout, stderr := r.run(args...)
			if code != exitUsage {
				t.Errorf("exit = %d, want 2", code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			if stderr == "" {
				t.Error("a usage error must say what is wrong on stderr")
			}
			if r.storeAsked != nil || r.adminGot != "" {
				t.Error("nothing may be contacted after a usage error")
			}
		})
	}
}

func TestAStrayWordAfterTheFlagsIsNotASilentFullRun(t *testing.T) {
	// `kenshoo --config k.yaml doctor` used to ignore "doctor" and start a download and a restore.
	r := newDoctorRig(t)
	var out, errb bytes.Buffer
	code := runWith(context.Background(), []string{"--config", r.cfgPath, "doctor"}, &out, &errb, r.d)
	if code != exitUsage {
		t.Errorf("exit = %d, want 2", code)
	}
	contains(t, "stderr", errb.String(), `unexpected argument "doctor"`, "kenshoo doctor")
	if r.storeAsked != nil || r.restorerUsed {
		t.Error("a stray word must not start a run")
	}
}

func TestDoctorVerdictSurvivesABrokenStdout(t *testing.T) {
	r := newDoctorRig(t)
	var errb bytes.Buffer
	code := runWith(context.Background(), []string{"doctor", "--config", r.cfgPath, "--format", "json"}, failingWriter{}, &errb, r.d)
	if code != exitVerified {
		t.Errorf("exit = %d: a failed write must not change the verdict", code)
	}
	contains(t, "stderr", errb.String(), "warning: could not write the document")
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestDoctorReportsAConfigThatFailsValidation(t *testing.T) {
	// A file that loads but fails validation (here: no checks) is a failed check, not a crash.
	r := newDoctorRig(t)
	bad := filepath.Join(t.TempDir(), "k.yaml")
	if err := os.WriteFile(bad, []byte(strings.Split(wiringConfig, "checks:")[0]), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := r.run("--config", bad)
	if code != exitError {
		t.Errorf("exit = %d, want 1", code)
	}
	contains(t, "stdout", stdout, "fail config", "at least one check is required")
}

// resultsConfig is the test config with a results block.
func (r *doctorRig) withResults(t *testing.T, env map[string]string) {
	t.Helper()
	cfg := strings.Replace(wiringConfig, "target:", "results:\n  storage:\n    type: s3\n    bucket: kenshoo-results\n    region: af-casablanca-1\n    prefix: runs/\ntarget:", 1)
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	r.cfgPath = path
	base := r.d.getenv
	r.d.getenv = func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return base(k)
	}
}

func TestDoctorChecksTheResultsStoreWithTheResultsCredentials(t *testing.T) {
	r := newDoctorRig(t)
	var gotID, gotSecret string
	var gotStorage config.Storage
	r.d.newResults = func(_ context.Context, s config.Storage, id, secret string) (storage.ResultsStore, error) {
		gotStorage, gotID, gotSecret = s, id, secret
		return storage.NewMemStore(), nil
	}
	r.withResults(t, map[string]string{resultsKeyEnv: "RKEY", resultsSecretEnv: "rsecret", "AWS_ACCESS_KEY_ID": "BACKUPKEY"})
	code, stdout, _ := r.run("--config", r.cfgPath)
	if code != exitVerified {
		t.Fatalf("exit = %d\n%s", code, stdout)
	}
	contains(t, "stdout", stdout, "ok   results")
	if gotID != "RKEY" || gotSecret != "rsecret" || gotStorage.Bucket != "kenshoo-results" {
		t.Errorf("the results client got id=%q secret=%q storage=%+v, want the KENSHOO_RESULTS_* pair and the results storage", gotID, gotSecret, gotStorage)
	}
	if strings.Contains(stdout, "rsecret") {
		t.Errorf("stdout leaks the results secret:\n%s", stdout)
	}
}

func TestDoctorFailsWhenAResultsCredentialIsMissing(t *testing.T) {
	r := newDoctorRig(t)
	r.withResults(t, map[string]string{resultsKeyEnv: "RKEY"})
	code, stdout, _ := r.run("--config", r.cfgPath)
	if code != exitError {
		t.Fatalf("exit = %d, want 1\n%s", code, stdout)
	}
	contains(t, "stdout", stdout, "fail results", resultsSecretEnv)
	if strings.Contains(stdout, resultsKeyEnv) {
		t.Errorf("stdout names %s, which is set:\n%s", resultsKeyEnv, stdout)
	}
}
