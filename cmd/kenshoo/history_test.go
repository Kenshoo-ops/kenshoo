package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

// history runs `kenshoo history` with the harness's fakes.
func (h *harness) history(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kenshoo.yaml")
	if err := os.WriteFile(path, []byte(h.cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	code = runWith(context.Background(), append([]string{"history", "--config", path}, args...), &out, &errOut, h.deps())
	if all := out.String() + errOut.String(); strings.Contains(all, testResultsSecret) || strings.Contains(all, "hunter2") {
		t.Errorf("output leaks a secret:\n%s", all)
	}
	return code, out.String(), errOut.String()
}

// stored puts a report into the results bucket, uploaded at the given time.
func (h *harness) stored(name string, uploaded time.Time, body string) {
	h.res.Put("runs/"+name+".json", []byte(body), uploaded)
}

func reportJSON(started time.Time, state string, exit int, ageSeconds int64, restoreMS int64) string {
	r := report.Report{
		SchemaVersion: 1, KenshooVersion: "v0.2.0", State: state, ExitCode: exit,
		StartedAt: report.Time(started), FinishedAt: report.Time(started.Add(time.Minute)),
		Backup: &report.Backup{Name: "b.dump", SizeBytes: 1, LastModified: report.Time(started), AgeSeconds: ageSeconds},
		Steps:  []report.Step{{Name: "restore", DurationMS: restoreMS}},
		Checks: []report.Check{},
	}
	b, err := r.JSON()
	if err != nil {
		panic(err)
	}
	return string(b)
}

// threeRuns stores three reports uploaded on three days, listed here oldest first.
func threeRuns(h *harness) (oldest, middle, newest time.Time) {
	oldest = time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	middle = oldest.Add(24 * time.Hour)
	newest = oldest.Add(48 * time.Hour)
	h.stored("a", oldest, reportJSON(oldest, "verified", 0, 3600, 252000))
	h.stored("b", middle, reportJSON(middle, "check_failed", 6, 7200, 61000))
	h.stored("c", newest, reportJSON(newest, "restore_failed", 5, 93600, 0))
	return
}

func TestHistoryShowsTheMostRecentReportsNewestFirst(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	threeRuns(h)
	code, out, errOut := h.history(t)
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 { // the header and three runs
		t.Fatalf("output has %d lines, want 4:\n%s", len(lines), out)
	}
	for i, want := range []string{"2026-12-03T03:00:00Z", "2026-12-02T03:00:00Z", "2026-12-01T03:00:00Z"} {
		if !strings.HasPrefix(lines[i+1], want) {
			t.Errorf("line %d = %q, want it to start with %s: newest first", i+1, lines[i+1], want)
		}
	}
	if !strings.Contains(lines[1], "restore_failed") || !strings.Contains(lines[1], "26h") {
		t.Errorf("newest line = %q, want its state and the backup age", lines[1])
	}
	if !strings.Contains(lines[3], "verified") || !strings.Contains(lines[3], "4m12s") || !strings.Contains(lines[3], "1h") {
		t.Errorf("oldest line = %q, want state, restore time and age", lines[3])
	}
}

func TestHistoryLastLimitsToTheNewest(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	threeRuns(h)
	code, out, _ := h.history(t, "--last", "2")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(out, "2026-12-01") || !strings.Contains(out, "2026-12-03") || !strings.Contains(out, "2026-12-02") {
		t.Errorf("--last 2 must show the two newest runs and not the oldest:\n%s", out)
	}
}

func TestHistoryJSONIsADocumentOfTheStoredReportsNewestFirst(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	threeRuns(h)
	code, out, errOut := h.history(t, "--format", "json", "--last", "2")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q", code, errOut)
	}
	var doc struct {
		Kind          string          `json:"kind"`
		SchemaVersion int             `json:"schema_version"`
		Reports       []report.Report `json:"reports"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if doc.Kind != "history" || doc.SchemaVersion != 1 {
		t.Errorf("kind/schema = %q/%d, want history/1", doc.Kind, doc.SchemaVersion)
	}
	if len(doc.Reports) != 2 || doc.Reports[0].State != "restore_failed" || doc.Reports[1].State != "check_failed" {
		t.Errorf("reports = %+v, want the two newest, newest first", doc.Reports)
	}
}

func TestHistoryWithNoReportsYetIsNotAnError(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	code, out, _ := h.history(t)
	if code != 0 || !strings.Contains(out, `no reports yet under prefix "runs/"`) {
		t.Errorf("exit %d, stdout %q", code, out)
	}
	code, out, _ = h.history(t, "--format", "json")
	var doc map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &doc) != nil || string(mustJSON(doc["reports"])) != "[]" {
		t.Errorf("exit %d, stdout %q: want a document with an empty list, never null", code, out)
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// Objects that are not reports are skipped with a warning, not a failure: a stray file in the
// bucket must not make the history unreadable.
func TestHistorySkipsObjectsThatAreNotReports(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	_, _, newest := threeRuns(h)
	h.stored("junk", newest.Add(time.Hour), "this is not json")
	h.stored("other", newest.Add(2*time.Hour), `{"hello":"world"}`)
	h.stored("huge", newest.Add(3*time.Hour), strings.Repeat("x", maxReportBytes+1))
	code, out, errOut := h.history(t)
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	contains(t, "stderr", errOut, "skipped 3 object(s)")
	for _, want := range []string{"restore_failed", "check_failed", "verified"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}

// A state from a bucket is shown only if kenshoo knows it: the bucket is not trusted to print.
func TestHistoryNeverPrintsTextFromAReport(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	at := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	h.stored("evil", at, strings.Replace(reportJSON(at, "verified", 0, 5, 1), `"state": "verified"`, `"state": "\u001b[2J\u001b]0;pwned\u0007"`, 1))
	code, out, _ := h.history(t)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if strings.ContainsAny(out, "\x1b\x07") || strings.Contains(out, "pwned") {
		t.Errorf("control characters or report text reached the terminal: %q", out)
	}
	if !strings.Contains(out, "unknown") {
		t.Errorf("output = %q, want the unknown state shown as unknown", out)
	}
}

func TestHistoryUsageErrors(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(h *harness)
		args     []string
		wantCode int
		want     string
	}{
		{"no results block", func(h *harness) {}, nil, 2, "no results store is configured"},
		{"missing credentials", func(h *harness) { h.env = nil }, nil, 2, resultsKeyEnv},
		{"last is zero", func(h *harness) {}, []string{"--last", "0"}, 2, "--last must be between 1 and 100"},
		{"last is too big", func(h *harness) {}, []string{"--last", "101"}, 2, "--last must be between 1 and 100"},
		{"last is negative", func(h *harness) {}, []string{"--last", "-3"}, 2, "--last must be between 1 and 100"},
		{"bad format", func(h *harness) {}, []string{"--format", "xml"}, 2, "--format must be"},
		{"stray word", func(h *harness) {}, []string{"extra"}, 2, "unexpected argument"},
		{"results store cannot be built", func(h *harness) { h.resErr = context.Canceled }, nil, 1, "connect to the results store"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			if tt.name != "no results block" {
				h.withResults(t)
			}
			tt.setup(h)
			code, _, errOut := h.history(t, tt.args...)
			if code != tt.wantCode || !strings.Contains(errOut, tt.want) {
				t.Errorf("exit %d, stderr %q, want exit %d mentioning %q", code, errOut, tt.wantCode, tt.want)
			}
		})
	}
}

// history reads with the results credentials, like a run writes with them.
func TestHistoryUsesTheResultsCredentials(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.env["AWS_ACCESS_KEY_ID"] = "BACKUPKEY"
	h.history(t)
	if len(h.resCreds) != 1 || h.resCreds[0] != [2]string{testResultsKeyID, testResultsSecret} {
		t.Errorf("credentials = %v, want the KENSHOO_RESULTS_* pair", h.resCreds)
	}
}

// history only reads: it never writes to the results store or touches the backups.
func TestHistoryChangesNothing(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	threeRuns(h)
	beforeRes, beforeBackups := len(h.res.Keys()), len(h.mem.Keys())
	h.history(t)
	if len(h.res.Keys()) != beforeRes || len(h.mem.Keys()) != beforeBackups {
		t.Errorf("object counts changed: results %d->%d, backups %d->%d", beforeRes, len(h.res.Keys()), beforeBackups, len(h.mem.Keys()))
	}
	if h.fr.fetches != 0 || h.provisions != 0 {
		t.Errorf("fetches/provisions = %d/%d: history must not run a verification", h.fr.fetches, h.provisions)
	}
}

func TestShortAge(t *testing.T) {
	for in, want := range map[int64]string{-1: "-", 0: "0s", 59: "59s", 60: "1m", 3599: "59m", 3600: "1h", 93600: "26h", 172799: "47h", 172800: "2d", 86400 * 3: "3d"} {
		if got := shortAge(in); got != want {
			t.Errorf("shortAge(%d) = %q, want %q", in, got, want)
		}
	}
}

// Only .json objects are read: a note or a checksum next to the reports is not even listed.
func TestHistoryOnlyReadsJSONObjects(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	_, _, newest := threeRuns(h)
	h.res.Put("runs/README.txt", []byte("not a report"), newest.Add(time.Hour))
	code, out, errOut := h.history(t, "--last", "3")
	if code != 0 || errOut != "" {
		t.Fatalf("exit %d, stderr %q: the text file must be left out silently", code, errOut)
	}
	if strings.Count(out, "\n") != 4 {
		t.Errorf("output = %q, want the three reports (and the header) although the text file is newest", out)
	}
}

// downloadSpy records which objects history asked to read.
type downloadSpy struct {
	storage.ResultsStore
	keys []string
}

func (d *downloadSpy) Download(ctx context.Context, key string, dst io.Writer) error {
	d.keys = append(d.keys, key)
	return d.ResultsStore.Download(ctx, key, dst)
}

// An object far larger than a report is not downloaded at all: the bucket is not trusted with memory.
func TestHistoryDoesNotDownloadAnObjectThatIsTooLargeToBeAReport(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	_, _, newest := threeRuns(h)
	h.stored("huge", newest.Add(time.Hour), strings.Repeat("x", maxReportBytes+1))
	spy := &downloadSpy{ResultsStore: h.res}
	h.resStore = spy
	h.history(t, "--last", "4")
	for _, k := range spy.keys {
		if strings.HasSuffix(k, "huge.json") {
			t.Errorf("downloaded %s, which is bigger than any report", k)
		}
	}
	if len(spy.keys) != 3 {
		t.Errorf("downloaded %v, want the three real reports", spy.keys)
	}
}
