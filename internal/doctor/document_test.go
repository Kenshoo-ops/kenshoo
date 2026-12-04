package doctor

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

var (
	started  = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	finished = started.Add(1250 * time.Millisecond)
)

func okResults() []Result {
	return []Result{
		{CheckConfig, OK, "configuration is valid", ""},
		{CheckAdminDB, OK, "connected; the role is a superuser", ""},
		{CheckServerVersion, OK, "PostgreSQL 16, as target.version says", ""},
		{CheckPgRestore, OK, "pg_restore 16 matches the server", ""},
		{CheckBucket, OK, `2 objects under prefix "app/"; newest is "app/new.dump", 1000 B, 3h 12m old`, ""},
		{CheckDisk, OK, `1.0 GiB free in "/tmp", needs 1.2 KiB; this covers the temp directory only, not the database volume the restore writes to`, ""},
		{CheckResults, Skip, "no results store is configured (optional: add results.storage to keep a report of every run)", ""},
	}
}

func failedResults() []Result {
	return []Result{
		{CheckConfig, OK, "configuration is valid", ""},
		{CheckAdminDB, Fail, "connected, but the role cannot create the throwaway database and role: it lacks CREATEROLE",
			"use a superuser, or grant what is missing, for example ALTER ROLE <your admin role> CREATEDB CREATEROLE"},
		{CheckServerVersion, OK, "PostgreSQL 16, as target.version says", ""},
		{CheckPgRestore, OK, "pg_restore 16 matches the server", ""},
		{CheckBucket, Warn, `the bucket is reachable but holds no backup under prefix "app/"`,
			"run your backup job once, or check source.storage.prefix and suffix; kenshoo exits 4 until a backup exists"},
		{CheckDisk, Skip, "skipped: there is no backup to size", ""},
		{CheckResults, Fail, "results.storage is configured but KENSHOO_RESULTS_SECRET_ACCESS_KEY is not set: a run would stop with exit 2",
			"set the results credentials; they are not the AWS_* ones used for the backups"},
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file; run with -update if the change is intended.\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

func TestDocumentGolden(t *testing.T) {
	for name, rs := range map[string][]Result{"doctor_ok.golden.json": okResults(), "doctor_fail.golden.json": failedResults()} {
		t.Run(name, func(t *testing.T) {
			b, err := NewDocument("v0.2.0", started, finished, rs).JSON()
			if err != nil {
				t.Fatal(err)
			}
			golden(t, name, b)
		})
	}
}

func TestTextGolden(t *testing.T) {
	for name, rs := range map[string][]Result{"doctor_ok.golden.txt": okResults(), "doctor_fail.golden.txt": failedResults()} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			WriteText(&buf, rs)
			golden(t, name, buf.Bytes())
		})
	}
}

func TestTextVerdictLines(t *testing.T) {
	tests := []struct {
		name string
		rs   []Result
		want string
	}{
		{"clean", []Result{{Status: OK}}, "result: ok\n"},
		{"warnings only", []Result{{Status: Warn}, {Status: Warn}}, "result: ok (2 warn)\n"},
		{"failure", []Result{{Status: Fail}, {Status: Warn}}, "result: fail (1 fail, 1 warn)\n"},
	}
	for _, tc := range tests {
		var buf bytes.Buffer
		WriteText(&buf, tc.rs)
		if !strings.HasSuffix(buf.String(), tc.want) {
			t.Errorf("%s: output %q should end with %q", tc.name, buf.String(), tc.want)
		}
	}
}

// strictDocument mirrors the contract. A field added to Document without a decision fails here.
type strictDocument struct {
	Kind           string `json:"kind"`
	SchemaVersion  int    `json:"schema_version"`
	KenshooVersion string `json:"kenshoo_version"`
	StartedAt      string `json:"started_at"`
	FinishedAt     string `json:"finished_at"`
	OK             bool   `json:"ok"`
	ExitCode       int    `json:"exit_code"`
	Checks         []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
		Detail string `json:"detail"`
		Fix    string `json:"fix"`
	} `json:"checks"`
}

func TestDocumentMatchesTheContract(t *testing.T) {
	b, err := NewDocument("v0.2.0", started, finished, failedResults()).JSON()
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var d strictDocument
	if err := dec.Decode(&d); err != nil {
		t.Fatalf("the document has a field the contract does not: %v", err)
	}
	if d.Kind != "doctor" || d.SchemaVersion != 1 {
		t.Errorf("kind %q schema_version %d, want doctor and 1", d.Kind, d.SchemaVersion)
	}
	if d.StartedAt != "2026-12-04T12:00:00.000Z" || d.FinishedAt != "2026-12-04T12:00:01.250Z" {
		t.Errorf("timestamps %q %q: UTC with three fractional digits, always", d.StartedAt, d.FinishedAt)
	}
	if d.OK || d.ExitCode != 1 {
		t.Errorf("ok=%v exit_code=%d, want false and 1 for a run with a fail", d.OK, d.ExitCode)
	}
	if !strings.Contains(string(b), "<your admin role>") {
		t.Error("angle brackets in a fix must not be written as \\u003c")
	}
	if len(d.Checks) != 7 {
		t.Errorf("got %d checks, want 7", len(d.Checks))
	}
}

func TestDocumentOKFollowsTheChecks(t *testing.T) {
	for name, tc := range map[string]struct {
		rs       []Result
		ok       bool
		exitCode int
	}{
		"clean":       {okResults(), true, 0},
		"warn only":   {[]Result{{Status: Warn}}, true, 0},
		"with a fail": {failedResults(), false, 1},
	} {
		d := NewDocument("v", started, finished, tc.rs)
		if d.OK != tc.ok || d.ExitCode != tc.exitCode {
			t.Errorf("%s: ok=%v exit=%d, want %v and %d", name, d.OK, d.ExitCode, tc.ok, tc.exitCode)
		}
	}
}

func TestDocumentAlwaysListsChecks(t *testing.T) {
	b, err := NewDocument("v", started, finished, nil).JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"checks": []`) {
		t.Errorf("checks must be a list even when empty, got:\n%s", b)
	}
}
