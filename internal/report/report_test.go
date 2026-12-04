package report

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
	t0       = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	modified = t0.Add(-26 * time.Hour)
)

func baseReport() Report {
	return Report{
		SchemaVersion:  SchemaVersion,
		KenshooVersion: "v0.2.0",
		StartedAt:      Time(t0),
		FinishedAt:     Time(t0.Add(1500 * time.Millisecond)),
	}
}

func goldenReports() map[string]Report {
	backup := &Backup{Name: "app-2026-12-02.dump", SizeBytes: 4096, LastModified: Time(modified), AgeSeconds: 93600}
	server := &Server{Major: 16}
	passed := []Check{{Name: "users-not-empty", Status: "pass", Value: "123456789", Expect: "> 0", DurationMS: 40}}
	allSteps := []Step{
		{Name: StepFetch, DurationMS: 1500},
		{Name: StepProvision, DurationMS: 300},
		{Name: StepPreflight, DurationMS: 200},
		{Name: StepRestore, DurationMS: 252000},
		{Name: StepChecks, DurationMS: 40},
	}

	verified := baseReport()
	verified.State, verified.ExitCode = "verified", 0
	verified.Backup, verified.Server, verified.Checks = backup, server, passed
	verified.Steps = allSteps

	noBackup := baseReport()
	noBackup.State, noBackup.ExitCode = "no_backup", 4
	noBackup.Steps = []Step{{Name: StepFetch, DurationMS: 120}}

	restoreFailed := baseReport()
	restoreFailed.State, restoreFailed.ExitCode, restoreFailed.Reason = "restore_failed", 5, ReasonUnreadableArchive
	restoreFailed.Backup, restoreFailed.Server = backup, server
	restoreFailed.Steps = allSteps[:3] // cut off in the preflight: no restore step

	checkFailed := baseReport()
	checkFailed.State, checkFailed.ExitCode = "check_failed", 6
	checkFailed.Backup, checkFailed.Server = backup, server
	checkFailed.Checks = []Check{{Name: "users-not-empty", Status: "fail", Value: "0", Expect: "> 0", DurationMS: 25}}
	checkFailed.Steps = allSteps

	cannotJudge := baseReport()
	cannotJudge.State, cannotJudge.ExitCode, cannotJudge.Reason = "error", 1, ReasonExtensionUnavailable
	cannotJudge.Backup, cannotJudge.Server = backup, server
	cannotJudge.Steps = allSteps[:3]

	return map[string]Report{
		"verified":       verified,
		"no_backup":      noBackup,
		"restore_failed": restoreFailed,
		"check_failed":   checkFailed,
		"cannot_judge":   cannotJudge,
	}
}

func TestGoldenReports(t *testing.T) {
	for name, rep := range goldenReports() {
		t.Run(name, func(t *testing.T) {
			got, err := rep.JSON()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", name+".json")
			if *update {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden file (run the test with -update to create it): %v", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("report differs from %s:\n--- got\n%s--- want\n%s", path, got, want)
			}
		})
	}
}

// A reader that rejects unknown fields proves the report has no field this test does not know.
func TestReportHasNoUnexpectedFields(t *testing.T) {
	for name, rep := range goldenReports() {
		t.Run(name, func(t *testing.T) {
			b, err := rep.JSON()
			if err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			var back Report
			if err := dec.Decode(&back); err != nil {
				t.Fatalf("strict decode: %v", err)
			}
			again, err := back.JSON()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(again, b) {
				t.Errorf("a report does not survive a round trip:\n%s\n%s", b, again)
			}
		})
	}
}

func TestSchemaVersionIsWritten(t *testing.T) {
	b, err := goldenReports()["verified"].JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"schema_version": 1`) {
		t.Errorf("schema_version 1 is missing:\n%s", b)
	}
}

func TestTimesAreUTCWithMilliseconds(t *testing.T) {
	rep := baseReport()
	zone := time.FixedZone("UTC+1", 3600)
	rep.StartedAt = Time(time.Date(2026, 12, 3, 11, 0, 0, 5_000_000, zone)) // 10:00:00.005 UTC
	rep.FinishedAt = Time(time.Date(2026, 12, 3, 10, 0, 1, 0, time.UTC))    // exactly on a second
	b, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"started_at": "2026-12-03T10:00:00.005Z"`, `"finished_at": "2026-12-03T10:00:01.000Z"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in:\n%s", want, b)
		}
	}
}

func TestPresenceRules(t *testing.T) {
	rep := baseReport()
	rep.State, rep.ExitCode = "no_backup", 4
	b, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	for _, absent := range []string{`"reason"`, `"backup"`, `"server"`} {
		if strings.Contains(got, absent) {
			t.Errorf("%s must be left out when unknown:\n%s", absent, got)
		}
	}
	if !strings.Contains(got, `"checks": []`) {
		t.Errorf("checks must be an empty list, not null or missing:\n%s", got)
	}
	if !strings.Contains(got, `"steps": []`) {
		t.Errorf("steps must be an empty list, not null or missing:\n%s", got)
	}

	// A check that got no number has no value either.
	rep.Checks = []Check{{Name: "c", Status: "error", Expect: "> 0"}}
	b, err = rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"value"`) {
		t.Errorf("value must be left out when the check got no number:\n%s", b)
	}
}

func TestValueKeepsEveryDigit(t *testing.T) {
	rep := baseReport()
	rep.Checks = []Check{{Name: "c", Status: "pass", Value: "9007199254740993", Expect: "> 0"}}
	b, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"value": 9007199254740993`) {
		t.Errorf("a big integer was rounded or quoted:\n%s", b)
	}
}

func TestAValueThatIsNotANumberCannotBeWritten(t *testing.T) {
	rep := baseReport()
	rep.Checks = []Check{{Name: "c", Status: "pass", Value: `1, "leak": "row data"`, Expect: "> 0"}}
	if b, err := rep.JSON(); err == nil {
		t.Errorf("a non-number value was written: %s", b)
	}
}

func TestExpectationsStayReadable(t *testing.T) {
	b, err := goldenReports()["verified"].JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"expect": "> 0"`) {
		t.Errorf("an expectation was escaped (want \"> 0\" as written):\n%s", b)
	}
}

func TestStepsAndDurationsAreWrittenInMilliseconds(t *testing.T) {
	b, err := goldenReports()["verified"].JSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"name": "restore"`, `"duration_ms": 252000`, `"duration_ms": 40`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in:\n%s", want, b)
		}
	}
}

// A check that could not run still took time, so its duration is never left out.
func TestACheckDurationIsWrittenEvenWhenZero(t *testing.T) {
	rep := baseReport()
	rep.Checks = []Check{{Name: "c", Status: "error", Expect: "> 0"}}
	b, err := rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"duration_ms": 0`) {
		t.Errorf("duration_ms must be written for a check even when 0:\n%s", b)
	}
}
