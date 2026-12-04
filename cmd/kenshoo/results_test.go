package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Kenshoo-ops/kenshoo/internal/report"
	"github.com/Kenshoo-ops/kenshoo/internal/restorer"
	"github.com/Kenshoo-ops/kenshoo/internal/storage"
)

const (
	testResultsKeyID  = "RESULTSKEYID"
	testResultsSecret = "results-secret-xyz"
)

// withResults turns the results store on: a results block in the config, and its credentials in
// the environment. The backups are under my-app/ in bucket backups; the reports go to bucket
// kenshoo-results under runs/.
func (h *harness) withResults(t *testing.T) {
	t.Helper()
	i := strings.Index(h.cfg, "target:")
	if i < 0 {
		t.Fatal("no target section in the test config")
	}
	h.cfg = h.cfg[:i] + "results:\n  storage:\n    type: s3\n    bucket: kenshoo-results\n    region: af-casablanca-1\n    prefix: runs/\n" + h.cfg[i:]
	h.env = map[string]string{resultsKeyEnv: testResultsKeyID, resultsSecretEnv: testResultsSecret}
}

func (h *harness) onlyResultKey(t *testing.T) string {
	t.Helper()
	keys := h.res.Keys()
	if len(keys) != 1 {
		t.Fatalf("results store holds %v, want exactly one report", keys)
	}
	return keys[0]
}

func TestNothingIsWrittenWhenNoResultsStoreIsConfigured(t *testing.T) {
	h := newHarness(t)
	code, out, _ := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if len(h.res.Keys()) != 0 || len(h.resCreds) != 0 {
		t.Errorf("keys = %v, stores built = %d: nothing may happen without a results block", h.res.Keys(), len(h.resCreds))
	}
	if strings.Contains(out, "results store") {
		t.Errorf("stdout mentions the results store:\n%s", out)
	}
}

func TestTheReportIsWrittenToTheResultsStoreUnderTheStartTime(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	code, out, errOut := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit %d (stderr: %s)", code, errOut)
	}
	key := h.onlyResultKey(t)
	if want := "runs/2026-12-03T10:00:00.000Z-id0001.json"; key != want {
		t.Errorf("key = %q, want %q", key, want)
	}
	got, _ := h.res.Data(key)
	want, err := h.rep.JSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the stored report differs from the run's report:\n%s\nvs\n%s", got, want)
	}
	contains(t, "stdout", out, "report written to the results store as "+key)
}

// Reports never go next to the backups: not in their bucket, not under their prefix.
func TestReportsAreNeverWrittenNextToTheBackups(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	before := len(h.mem.Keys())
	h.run(context.Background(), t)
	if after := len(h.mem.Keys()); after != before {
		t.Errorf("the backup store went from %d to %d objects: it must not be written to", before, after)
	}
	if key := h.onlyResultKey(t); strings.HasPrefix(key, "my-app/") || !strings.HasPrefix(key, "runs/") {
		t.Errorf("key = %q, want it under the results prefix runs/ and not under the backup prefix", key)
	}
}

// Every kind of run leaves a report, failures included: a verifier that stopped working should
// show in the history, not just a run that went well.
func TestEveryKindOfRunWritesItsReport(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(h *harness)
		wantCode  int
		wantState string
	}{
		{"verified", func(h *harness) {}, 0, "verified"},
		{"restore failed", func(h *harness) { h.fr.restoreErr = restorer.ErrRestoreFailed }, 5, "restore_failed"},
		{"check failed", func(h *harness) { h.db.scalar = "0" }, 6, "check_failed"},
		{"no backup", func(h *harness) { h.mem = storage.NewMemStore(); h.store = h.mem }, 4, "no_backup"},
		{"kenshoo could not judge", func(h *harness) { h.provisionErr = context.DeadlineExceeded }, 1, "error"},
		{"no admin dsn", func(h *harness) { h.noAdminDSN = true }, 2, "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.withResults(t)
			tt.setup(h)
			code, _, _ := h.run(context.Background(), t)
			if code != tt.wantCode {
				t.Fatalf("exit %d, want %d", code, tt.wantCode)
			}
			var rep report.Report
			got, _ := h.res.Data(h.onlyResultKey(t))
			if err := json.Unmarshal(got, &rep); err != nil {
				t.Fatalf("the stored report does not parse: %v\n%s", err, got)
			}
			if rep.State != tt.wantState || rep.ExitCode != tt.wantCode {
				t.Errorf("stored state/exit = %q/%d, want %q/%d", rep.State, rep.ExitCode, tt.wantState, tt.wantCode)
			}
		})
	}
}

// A report that cannot be kept is a warning. It never changes the verdict or the exit code.
func TestAWriteFailureIsOnlyAWarning(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(h *harness)
		wantCode int
	}{
		{"verified", func(h *harness) {}, 0},
		{"restore failed", func(h *harness) { h.fr.restoreErr = restorer.ErrRestoreFailed }, 5},
		{"check failed", func(h *harness) { h.db.scalar = "0" }, 6},
		{"no backup", func(h *harness) { h.mem = storage.NewMemStore(); h.store = h.mem }, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.withResults(t)
			h.res.PutErr = context.Canceled
			tt.setup(h)
			code, _, errOut := h.run(context.Background(), t)
			if code != tt.wantCode {
				t.Errorf("exit %d, want %d: a failed write must not change it", code, tt.wantCode)
			}
			contains(t, "stderr", errOut, "warning: could not write the report to the results store")
			if h.rep == nil || h.rep.ExitCode != tt.wantCode {
				t.Errorf("report = %+v, want its exit code to stay %d", h.rep, tt.wantCode)
			}
		})
	}
}

func TestAWriteFailureKeepsJSONOutputClean(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.res.PutErr = context.Canceled
	h.args = []string{"--format", "json"}
	code, out, errOut := h.run(context.Background(), t)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var rep report.Report
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("stdout is not just the report: %v\n%s", err, out)
	}
	contains(t, "stderr", errOut, "warning: could not write the report")
}

// With --format json stdout carries the report alone, so the "written" note goes to stderr.
func TestWrittenNoteGoesToStderrInJSONMode(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.args = []string{"--format", "json"}
	_, out, errOut := h.run(context.Background(), t)
	if strings.Contains(out, "results store") {
		t.Errorf("stdout has the note, so it is no longer only the report:\n%s", out)
	}
	contains(t, "stderr", errOut, "report written to the results store")
}

func TestAResultsStoreThatCannotBeBuiltIsAWarningAndTheRunGoesOn(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.resErr = context.Canceled
	code, _, errOut := h.run(context.Background(), t)
	if code != 0 {
		t.Errorf("exit %d, want 0", code)
	}
	contains(t, "stderr", errOut, "warning: could not set up the results store")
	if len(h.res.Keys()) != 0 {
		t.Errorf("keys = %v, want none", h.res.Keys())
	}
}

func TestMissingResultsCredentialsStopTheRunBeforeAnyWork(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		wantNamed []string
		notNamed  string
	}{
		{"none", map[string]string{}, []string{resultsKeyEnv, resultsSecretEnv}, ""},
		{"only the key", map[string]string{resultsKeyEnv: "k"}, []string{resultsSecretEnv}, resultsKeyEnv},
		{"only the secret", map[string]string{resultsSecretEnv: "s"}, []string{resultsKeyEnv}, resultsSecretEnv},
		{"the AWS variables are not the results credentials", map[string]string{"AWS_ACCESS_KEY_ID": "backup", "AWS_SECRET_ACCESS_KEY": "backup"}, []string{resultsKeyEnv, resultsSecretEnv}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.withResults(t)
			h.env = tt.env
			code, _, errOut := h.run(context.Background(), t)
			wantReport(t, h, code, 2, "error", report.ReasonUsage)
			contains(t, "stderr", errOut, tt.wantNamed...)
			if tt.notNamed != "" && strings.Contains(errOut, tt.notNamed) {
				t.Errorf("stderr names %s, which is set:\n%s", tt.notNamed, errOut)
			}
			if h.fr.fetches != 0 || h.provisions != 0 || len(h.resCreds) != 0 {
				t.Errorf("fetches/provisions/stores = %d/%d/%d, want no work at all", h.fr.fetches, h.provisions, len(h.resCreds))
			}
		})
	}
}

// The results store is built with the results credentials, and with nothing else.
func TestTheResultsStoreGetsTheResultsCredentialsNotTheAWSOnes(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.env["AWS_ACCESS_KEY_ID"] = "BACKUPKEY"
	h.env["AWS_SECRET_ACCESS_KEY"] = "backup-secret"
	_, out, errOut := h.run(context.Background(), t)
	if len(h.resCreds) != 1 || h.resCreds[0] != [2]string{testResultsKeyID, testResultsSecret} {
		t.Errorf("credentials = %v, want the KENSHOO_RESULTS_* pair", h.resCreds)
	}
	stored, _ := h.res.Data(h.onlyResultKey(t))
	for _, secret := range []string{testResultsSecret, "backup-secret"} {
		for name, text := range map[string]string{"stdout": out, "stderr": errOut, "the stored report": string(stored)} {
			if strings.Contains(text, secret) {
				t.Errorf("%s contains a secret key", name)
			}
		}
	}
}

// Two runs that start in the same instant must both be kept. The clock here never moves.
func TestTwoRunsStartingTogetherDoNotOverwriteEachOther(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.run(context.Background(), t)
	h.run(context.Background(), t)
	keys := h.res.Keys()
	if len(keys) != 2 {
		t.Fatalf("results store holds %v, want two reports", keys)
	}
	if keys[0] == keys[1] {
		t.Errorf("both reports have the key %q", keys[0])
	}
}

func TestRandomIDsAreShortHexAndDifferent(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		id := randomID()
		if len(id) != 8 || strings.Trim(id, "0123456789abcdef") != "" {
			t.Fatalf("id = %q, want 8 lowercase hex characters", id)
		}
		seen[id] = true
	}
	if len(seen) < 199 {
		t.Errorf("only %d distinct ids in 200 draws", len(seen))
	}
}

func TestResultsKeysSortInTheOrderTheRunsStarted(t *testing.T) {
	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	a := resultsKey("runs/", t0, "ffffffff")
	b := resultsKey("runs/", t0.Add(time.Millisecond), "00000000")
	c := resultsKey("runs/", t0.Add(24*time.Hour), "00000000")
	if !(a < b && b < c) {
		t.Errorf("keys do not sort by start time: %q %q %q", a, b, c)
	}
	if got := resultsKey("", time.Date(2026, 1, 2, 3, 4, 5, 6_000_000, time.FixedZone("x", 3600)), "abcd1234"); got != "2026-01-02T02:04:05.006Z-abcd1234.json" {
		t.Errorf("key = %q: times are written in UTC with three fractional digits", got)
	}
}

// ctxAwareResults refuses to write once the context it is given has ended, like a real client.
type ctxAwareResults struct{ *storage.MemStore }

func (c ctxAwareResults) PutObject(ctx context.Context, key string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.MemStore.PutObject(ctx, key, data)
}

// A run that timed out, or was cancelled, is the one most worth recording, so its report is
// written with a context that outlives the run's.
func TestARunThatTimedOutStillWritesItsReport(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	h.resStore = ctxAwareResults{h.res}
	h.cfg = strings.Replace(h.cfg, "target:", "limits:\n  restore_timeout: 50ms\ntarget:", 1)
	h.fr.restoreFn = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	code, _, errOut := h.run(parent, t)
	if code != 1 {
		t.Fatalf("exit %d, want 1 (stderr: %s)", code, errOut)
	}
	var rep report.Report
	got, _ := h.res.Data(h.onlyResultKey(t))
	if err := json.Unmarshal(got, &rep); err != nil || rep.Reason != report.ReasonTimeout {
		t.Errorf("stored report reason = %q (err %v), want %q", rep.Reason, err, report.ReasonTimeout)
	}
}

// blockingResults never answers until its context ends.
type blockingResults struct{ *storage.MemStore }

func (blockingResults) PutObject(ctx context.Context, _ string, _ []byte) error {
	<-ctx.Done()
	return ctx.Err()
}

// A results store that hangs must not hang the run: the write has its own time limit.
func TestAHungResultsStoreCannotHangTheRun(t *testing.T) {
	old := resultsWriteTimeout
	resultsWriteTimeout = 50 * time.Millisecond
	t.Cleanup(func() { resultsWriteTimeout = old })

	h := newHarness(t)
	h.withResults(t)
	h.resStore = blockingResults{h.res}
	type result struct {
		code   int
		errOut string
	}
	done := make(chan result, 1)
	go func() {
		code, _, errOut := h.run(context.Background(), t)
		done <- result{code, errOut}
	}()
	select {
	case r := <-done:
		if r.code != 0 {
			t.Errorf("exit %d, want 0: a hung write must not change the verdict", r.code)
		}
		contains(t, "stderr", r.errOut, "warning: could not write the report")
	case <-time.After(5 * time.Second):
		t.Fatal("the run is still waiting for the results store")
	}
}

// The name of a report says when the run started, not when it finished. With a clock that moves
// on every reading the two differ.
func TestTheReportKeyIsTheStartTimeNotTheFinishTime(t *testing.T) {
	h := newHarness(t)
	h.withResults(t)
	tick := 0
	h.now = func() time.Time {
		tick++
		return reportT0.Add(time.Duration(tick) * 7 * time.Second)
	}
	if code, _, _ := h.run(context.Background(), t); code != 0 {
		t.Fatalf("exit %d", code)
	}
	started, finished := time.Time(h.rep.StartedAt), time.Time(h.rep.FinishedAt)
	if started.Equal(finished) {
		t.Fatal("the test clock did not move")
	}
	key := h.onlyResultKey(t)
	if !strings.HasPrefix(key, "runs/"+started.UTC().Format(reportTimeLayout)+"-") {
		t.Errorf("key = %q, want it to start with the start time %s", key, started.UTC().Format(reportTimeLayout))
	}
}
