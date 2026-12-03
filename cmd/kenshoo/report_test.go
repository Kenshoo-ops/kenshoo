package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

var (
	reportT0       = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	reportUploaded = reportT0.Add(-26 * time.Hour)
)

// reportHarness is a harness whose fake restorer returns a backup of known size and age.
func reportHarness(t *testing.T) *harness {
	h := newHarness(t)
	h.fr.size = 4096
	h.fr.modified = reportUploaded
	return h
}

// wantReport checks the parts every report has and returns it for the rest.
func wantReport(t *testing.T, h *harness, code, wantCode int, wantState, wantReason string) *report.Report {
	t.Helper()
	if code != wantCode {
		t.Fatalf("exit code = %d, want %d", code, wantCode)
	}
	r := h.rep
	if r == nil {
		t.Fatal("no report was built")
	}
	if r.State != wantState || r.Reason != wantReason || r.ExitCode != wantCode {
		t.Errorf("state/reason/exit = %q/%q/%d, want %q/%q/%d", r.State, r.Reason, r.ExitCode, wantState, wantReason, wantCode)
	}
	if r.SchemaVersion != report.SchemaVersion || r.KenshooVersion != version {
		t.Errorf("schema/version = %d/%q, want %d/%q", r.SchemaVersion, r.KenshooVersion, report.SchemaVersion, version)
	}
	if time.Time(r.StartedAt) != reportT0 || time.Time(r.FinishedAt) != reportT0 {
		t.Errorf("times = %v / %v, want the fixed clock %v", time.Time(r.StartedAt), time.Time(r.FinishedAt), reportT0)
	}
	return r
}

func wantBackup(t *testing.T, r *report.Report) {
	t.Helper()
	if r.Backup == nil {
		t.Fatal("backup is missing")
	}
	want := report.Backup{Name: "backup.dump", SizeBytes: 4096, LastModified: report.Time(reportUploaded), AgeSeconds: 93600}
	if *r.Backup != want {
		t.Errorf("backup = %+v, want %+v", *r.Backup, want)
	}
}

func wantNoBackupOrServer(t *testing.T, r *report.Report, backup, server bool) {
	t.Helper()
	if (r.Backup != nil) != backup {
		t.Errorf("backup present = %v, want %v", r.Backup != nil, backup)
	}
	if (r.Server != nil) != server {
		t.Errorf("server present = %v, want %v", r.Server != nil, server)
	}
}

func TestReportVerified(t *testing.T) {
	h := reportHarness(t)
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	wantBackup(t, r)
	if r.Server == nil || r.Server.Major != 16 {
		t.Errorf("server = %+v, want major 16", r.Server)
	}
	want := []report.Check{{Name: "users-not-empty", Status: "pass", Value: "123456789", Expect: "> 0"}}
	if len(r.Checks) != 1 || r.Checks[0] != want[0] {
		t.Errorf("checks = %+v, want %+v", r.Checks, want)
	}
}

func TestReportCheckFailed(t *testing.T) {
	h := reportHarness(t)
	h.db.scalar = "0"
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 6, "check_failed", "")
	if len(r.Checks) != 1 || r.Checks[0].Status != "fail" || r.Checks[0].Value != "0" {
		t.Errorf("checks = %+v, want one failed check that got 0", r.Checks)
	}
}

func TestReportACheckThatCouldNotRunHasNoValue(t *testing.T) {
	h := reportHarness(t)
	h.db.queryErr = errors.New("boom")
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 1, "error", "")
	if len(r.Checks) != 1 || r.Checks[0].Status != "error" || r.Checks[0].Value != "" {
		t.Errorf("checks = %+v, want one errored check without a value", r.Checks)
	}
}

func TestReportNoBackup(t *testing.T) {
	h := reportHarness(t)
	h.fr.fetchErr = fmt.Errorf("find latest backup: %w", storage.ErrNoBackup)
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 4, "no_backup", "")
	wantNoBackupOrServer(t, r, false, false)
	if r.Checks == nil || len(r.Checks) != 0 {
		t.Errorf("checks = %#v, want an empty list", r.Checks)
	}
}

func TestReportFetchError(t *testing.T) {
	h := reportHarness(t)
	h.fr.fetchErr = errors.New("network down")
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 1, "error", "")
	wantNoBackupOrServer(t, r, false, false)
}

func TestReportProvisionError(t *testing.T) {
	h := reportHarness(t)
	h.provisionErr = errors.New("no such server")
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 1, "error", "")
	wantBackup(t, r)
	wantNoBackupOrServer(t, r, true, false)
}

func TestReportServerOfTheWrongMajorStillSaysWhichMajor(t *testing.T) {
	h := reportHarness(t)
	h.db.major = 15
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 1, "error", "")
	if r.Server == nil || r.Server.Major != 15 {
		t.Errorf("server = %+v, want the major that was found (15)", r.Server)
	}
}

func TestReportUsageHasNoVerdict(t *testing.T) {
	h := reportHarness(t)
	h.noAdminDSN = true
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 2, "error", report.ReasonUsage)
	wantNoBackupOrServer(t, r, false, false)
}

func TestReportNotImplemented(t *testing.T) {
	h := reportHarness(t)
	h.fr.restoreErr = restorer.ErrNotImplemented
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 3, "error", report.ReasonNotImplemented)
	wantBackup(t, r)
	wantNoBackupOrServer(t, r, true, true)
}

func TestReportRestoreFailedHasNoReasonWithoutOne(t *testing.T) {
	h := reportHarness(t)
	h.fr.restoreErr = fmt.Errorf("pg_restore exited with status 1: %w", restorer.ErrRestoreFailed)
	code, _, _ := h.run(context.Background(), t)
	wantReport(t, h, code, 5, "restore_failed", "")
}

func TestReportPreflightReasonIsKeptForABadBackup(t *testing.T) {
	h := reportHarness(t)
	h.fr.restoreErr = &restorer.PreflightError{Reason: restorer.ReasonUnreadableArchive, Detail: "d", BadBackup: true}
	code, _, _ := h.run(context.Background(), t)
	wantReport(t, h, code, 5, "restore_failed", report.ReasonUnreadableArchive)
}

func TestReportPreflightReasonIsKeptForAnEnvironmentProblem(t *testing.T) {
	h := reportHarness(t)
	h.fr.restoreErr = &restorer.PreflightError{Reason: restorer.ReasonExtensionUnavailable, Detail: "d"}
	code, _, _ := h.run(context.Background(), t)
	wantReport(t, h, code, 1, "error", report.ReasonExtensionUnavailable)
}

func TestReportTimeout(t *testing.T) {
	h := reportHarness(t)
	h.cfg = strings.Replace(wiringConfig, "target:", "limits:\n  restore_timeout: 50ms\ntarget:", 1)
	h.fr.restoreFn = func(c context.Context) error { <-c.Done(); return c.Err() }
	parent, cancel := context.WithTimeout(context.Background(), 2*time.Second) // safety net only
	defer cancel()
	code, _, _ := h.run(parent, t)
	wantReport(t, h, code, 1, "error", report.ReasonTimeout)
}

func TestReportInterrupted(t *testing.T) {
	h := reportHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// SIGTERM arrives as a cancelled context in the middle of the restore.
	h.fr.restoreFn = func(c context.Context) error { cancel(); <-c.Done(); return c.Err() }
	code, _, _ := h.run(ctx, t)
	r := wantReport(t, h, code, 1, "error", report.ReasonInterrupted)
	wantBackup(t, r)
}

func TestReportInterruptedWhileFetching(t *testing.T) {
	h := reportHarness(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancel()
	h.fr.fetchErr = context.Canceled
	code, _, _ := h.run(ctx, t)
	wantReport(t, h, code, 1, "error", report.ReasonInterrupted)
}

func TestReportAStoreClockAheadOfOursGivesAgeZero(t *testing.T) {
	h := reportHarness(t)
	h.fr.modified = reportT0.Add(time.Hour)
	code, _, _ := h.run(context.Background(), t)
	r := wantReport(t, h, code, 0, "verified", "")
	if r.Backup.AgeSeconds != 0 {
		t.Errorf("age = %d, want 0, never negative", r.Backup.AgeSeconds)
	}
}

func TestReportFinishedAtIsReadAfterTheWork(t *testing.T) {
	h := reportHarness(t)
	tick := reportT0
	h.now = func() time.Time { tick = tick.Add(time.Second); return tick }
	code, _, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if !time.Time(h.rep.FinishedAt).After(time.Time(h.rep.StartedAt)) {
		t.Errorf("finished_at %v is not after started_at %v", time.Time(h.rep.FinishedAt), time.Time(h.rep.StartedAt))
	}
}

// A config that cannot be loaded is a run that ends in error, unless the person only asked to
// validate: then the answer is about the file, not about a backup.
func TestReportConfigErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := testDeps(nil)
	d.now = func() time.Time { return reportT0 }

	var out, errOut bytes.Buffer
	code, rep := runReport(context.Background(), []string{"--config", path}, &out, &errOut, d)
	if code != 1 || rep == nil || rep.State != "error" || rep.Reason != "" || rep.ExitCode != 1 {
		t.Errorf("run with a bad config: code %d, report %+v; want exit 1 and state error", code, rep)
	}

	code, rep = runReport(context.Background(), []string{"--validate", "--config", path}, &out, &errOut, d)
	if code != 1 || rep != nil {
		t.Errorf("--validate with a bad config: code %d, report %+v; want exit 1 and no report", code, rep)
	}
}

func TestNoReportForVersionValidateAndBadFlags(t *testing.T) {
	good := writeWiringConfig(t)
	d := testDeps(nil)
	d.now = func() time.Time { return reportT0 }
	for name, args := range map[string][]string{
		"--version":       {"--version"},
		"--validate":      {"--validate", "--config", good},
		"an unknown flag": {"--nope"},
	} {
		var out, errOut bytes.Buffer
		if _, rep := runReport(context.Background(), args, &out, &errOut, d); rep != nil {
			t.Errorf("%s: got a report %+v, want none", name, rep)
		}
	}
}

// The preflight keeps its own reason names; the report's must stay equal to them.
func TestReportReasonsMatchThePreflightReasons(t *testing.T) {
	for _, c := range []struct{ preflight, report string }{
		{restorer.ReasonDumpNewerThanServer, report.ReasonDumpNewerThanServer},
		{restorer.ReasonUnreadableArchive, report.ReasonUnreadableArchive},
		{restorer.ReasonExtensionUnavailable, report.ReasonExtensionUnavailable},
		{restorer.ReasonExtensionNeedsSuperuser, report.ReasonExtensionNeedsSuperuser},
	} {
		if c.preflight != c.report {
			t.Errorf("preflight reason %q differs from report reason %q", c.preflight, c.report)
		}
	}
}
