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

	"github.com/Kenshoo-ops/kenshoo/internal/report"
)

// decodeOne reads exactly one report from s and fails on anything else: a second document,
// trailing text, or a field the report does not define. In JSON mode stdout must be this and
// nothing more.
func decodeOne(t *testing.T, what, s string) report.Report {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	var r report.Report
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("%s is not one JSON report: %v\n%q", what, err, s)
	}
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		t.Fatalf("%s holds more than the report (err = %v):\n%q", what, err, s)
	}
	return r
}

func TestFormatJSONSendsProgressToStderr(t *testing.T) {
	h := reportHarness(t)
	h.args = []string{"--format", "json"}
	code, stdout, stderr := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	decodeOne(t, "stdout", stdout)
	contains(t, "stderr", stderr, "fetched backup backup.dump", "provisioned kenshoo_rec on PostgreSQL 16", "restored backup", "pass  users-not-empty", "verdict: verified")
}

func TestTextModeIsUnchanged(t *testing.T) {
	h := reportHarness(t)
	code, stdout, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	contains(t, "stdout", stdout, "fetched backup backup.dump", "verdict: verified")
	if strings.Contains(stdout, "schema_version") {
		t.Errorf("text mode printed the JSON report:\n%s", stdout)
	}
}

func TestAnUnknownFormatIsUsage(t *testing.T) {
	h := reportHarness(t)
	h.args = []string{"--format", "xml"}
	var out, errOut bytes.Buffer
	path := writeWiringConfig(t)
	code, rep := runReport(context.Background(), []string{"--config", path, "--format", "xml"}, &out, &errOut, testDeps(nil))
	if code != 2 || rep != nil {
		t.Errorf("code %d, report %+v; want exit 2 and no report", code, rep)
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want it empty", out.String())
	}
	contains(t, "stderr", errOut.String(), "--format must be text or json")
}

// Questions about kenshoo itself are answered in plain text, whatever the format.
func TestVersionAndValidateStayPlainInJSONMode(t *testing.T) {
	good := writeWiringConfig(t)
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("not: [valid"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := testDeps(nil)
	for name, tt := range map[string]struct {
		args       []string
		wantCode   int
		wantStdout string
	}{
		"version":         {[]string{"--format", "json", "--version"}, 0, version + "\n"},
		"validate":        {[]string{"--format", "json", "--validate", "--config", good}, 0, "configuration is valid\n"},
		"validate, error": {[]string{"--format", "json", "--validate", "--config", bad}, 1, ""},
	} {
		var out, errOut bytes.Buffer
		code, rep := runReport(context.Background(), tt.args, &out, &errOut, d)
		if code != tt.wantCode || rep != nil || out.String() != tt.wantStdout {
			t.Errorf("%s: code %d, report %+v, stdout %q; want %d, none, %q", name, code, rep, out.String(), tt.wantCode, tt.wantStdout)
		}
	}
}

func TestReportFileInTextMode(t *testing.T) {
	h := reportHarness(t)
	path := filepath.Join(t.TempDir(), "report.json")
	h.args = []string{"--report", path}
	code, stdout, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	contains(t, "stdout", stdout, "verdict: verified") // --report does not change the output
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if r := decodeOne(t, "the report file", string(b)); r.State != "verified" {
		t.Errorf("state in file = %q, want verified", r.State)
	}
}

func TestReportFileAndStdoutHoldTheSameBytes(t *testing.T) {
	h := reportHarness(t)
	path := filepath.Join(t.TempDir(), "report.json")
	h.args = []string{"--format", "json", "--report", path}
	_, stdout, _ := h.run(context.Background(), t)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != stdout {
		t.Errorf("file and stdout differ:\n--- file\n%s--- stdout\n%s", b, stdout)
	}
}

// A path that is reused (a CronJob writes to the same place every run) must not fail the second
// time, and nothing of the old, longer content may stay at the end.
func TestReportFileReplacesAnExistingFile(t *testing.T) {
	h := reportHarness(t)
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(strings.Repeat("old content ", 500)), 0o644); err != nil {
		t.Fatal(err)
	}
	h.args = []string{"--format", "json", "--report", path}
	_, stdout, stderr := h.run(context.Background(), t)
	if strings.Contains(stderr, "warning") {
		t.Errorf("stderr = %q, want no warning", stderr)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != stdout {
		t.Errorf("the file is not exactly the new report (stale bytes left?):\n%q", b)
	}
}

// Losing the report must never change what the run found.
func TestAReportThatCannotBeWrittenIsAWarningNotAVerdict(t *testing.T) {
	for name, tt := range map[string]struct {
		setup    func(h *harness)
		wantCode int
	}{
		"verified stays 0":     {func(h *harness) {}, 0},
		"check failed stays 6": {func(h *harness) { h.db.scalar = "0" }, 6},
	} {
		t.Run(name, func(t *testing.T) {
			h := reportHarness(t)
			tt.setup(h)
			path := filepath.Join(t.TempDir(), "missing-dir", "report.json")
			h.args = []string{"--format", "json", "--report", path}
			code, stdout, stderr := h.run(context.Background(), t)
			if code != tt.wantCode {
				t.Fatalf("exit code = %d, want %d", code, tt.wantCode)
			}
			contains(t, "stderr", stderr, "warning: could not write the report to "+path)
			decodeOne(t, "stdout", stdout) // stdout still carries the report
		})
	}
}

// The report cannot be built: nothing is written anywhere, and the text of the bad value (it
// could be backup data) is not in any message.
func TestEmitWritesNothingWhenTheReportCannotBeBuilt(t *testing.T) {
	rep := &report.Report{SchemaVersion: 1, State: "verified"}
	rep.Checks = []report.Check{{Name: "c", Status: "pass", Value: "secret row data", Expect: "> 0"}}
	path := filepath.Join(t.TempDir(), "report.json")

	var out, errOut bytes.Buffer
	if emit(rep, formatJSON, path, &out, &errOut) {
		t.Fatal("emit reported success for a report that cannot be built")
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want nothing, never half a document", out.String())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("the report file exists (err = %v), want none", err)
	}
	if strings.Contains(errOut.String(), "secret row data") {
		t.Errorf("stderr leaks the value: %q", errOut.String())
	}
	contains(t, "stderr", errOut.String(), "error: could not build the report")
}

func TestEmitDoesNothingWithoutAFormatOrAPath(t *testing.T) {
	rep := &report.Report{}
	rep.Checks = []report.Check{{Name: "c", Value: "not a number"}} // would fail to build
	var out, errOut bytes.Buffer
	if !emit(rep, formatText, "", &out, &errOut) || out.Len() != 0 || errOut.Len() != 0 {
		t.Errorf("text mode without --report must not touch the report (out %q, err %q)", out.String(), errOut.String())
	}
}
