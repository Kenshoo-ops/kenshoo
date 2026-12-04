package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
)

var (
	reportT0       = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	reportUploaded = reportT0.Add(-26 * time.Hour)
)

func reportHarness(t *testing.T) *harness {
	return newHarness(t) // its backup is 4096 bytes, uploaded at reportUploaded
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

func TestReportAStoreClockAheadOfOursGivesAgeZero(t *testing.T) {
	h := reportHarness(t)
	h.backup(4096, reportT0.Add(time.Hour))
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
		"--help":          {"--help"},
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
